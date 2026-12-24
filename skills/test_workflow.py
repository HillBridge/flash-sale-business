"""Run from anywhere with python3 skills/test_workflow.py. Uses temporary profiles only."""
import io
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile
import unittest


HERE = Path(__file__).resolve().parent
decide = runpy.run_path(str(HERE / "engineering-workflow/scripts/next_step.py"))["decide"]
summarize = runpy.run_path(str(HERE / "test-verification/scripts/summarize.py"))["summarize"]


class Handoff(unittest.TestCase):
    def setUp(self):
        self.state = {"mode": "develop", "revision": "v1", "required": ["retry"],
                      "review": {"status": "clean", "revision": "v1"}}
        self.result = {"id": "retry", "revision": "v1", "evidence": "1 assertion passed",
                       "status": "passed"}

    def test_single_scope_does_not_escalate(self):
        for mode, action in (("analysis", "answer"), ("design", "design-review"),
                             ("plan", "plan"), ("review", "code-review"), ("verify", "test-verification")):
            with self.subTest(mode=mode):
                decision = decide(dict(self.state, mode=mode, runs=[dict(self.result, status="failed")]))
                self.assertEqual(decision, {"next": action, "scope": "single"})

    def test_quick_path_and_high_impact_exception(self):
        self.assertEqual(decide({"mode": "quick"})["next"], "direct-edit")
        self.assertEqual(decide({"mode": "quick", "revision": "ui"})["next"], "direct-check")
        self.assertEqual(decide({"mode": "quick", "revision": "pay", "high_risk": True})["mode"],
                         "high-risk")

    def test_design_plan_and_development(self):
        task = {"mode": "develop", "needs_design": True, "needs_plan": True}
        self.assertEqual(decide(task)["next"], "design-review")
        del task["needs_design"]
        self.assertEqual(decide(task)["next"], "plan")
        del task["needs_plan"]
        self.assertEqual(decide(task)["next"], "feature-development")

    def test_review_changes_or_blocker(self):
        self.state["runs"] = [self.result]
        self.state["review"]["status"] = "changes"
        self.assertEqual(decide(self.state)["next"], "feature-development")
        self.state["review"]["status"] = "blocked"
        self.assertEqual(decide(self.state)["next"], "resolve-gaps")

    def test_new_revision_requires_review_and_fresh_evidence(self):
        self.state.update(revision="v2", runs=[self.result])
        self.assertEqual(decide(self.state)["next"], "code-review")
        self.state["review"]["revision"] = "v2"
        self.assertEqual(decide(self.state)["missing"], ["retry"])
        self.result["revision"] = "v2"
        self.assertEqual(decide(self.state)["verified"], ["retry"])

    def test_required_checks_cannot_be_omitted(self):
        self.state.update(required=["retry", "timeout"], runs=[self.result])
        self.assertEqual(decide(self.state)["missing"], ["timeout"])
        self.assertEqual(decide(dict(self.state, required=[]))["next"], "test-verification")

    def test_failed_and_partial_reports(self):
        for change in ({"status": "partial"}, {"status": "blocked"}, {"evidence": ""},
                       {"exit_code": 1}, {"status": "unknown"}):
            self.assertEqual(decide(dict(self.state, runs=[dict(self.result, **change)]))["next"],
                             "resolve-gaps")
        self.assertEqual(decide(dict(self.state, runs=[dict(self.result, status="failed")]))["failed"],
                         ["retry"])

    def test_ambiguous_handoff_rejected(self):
        with self.assertRaises(ValueError):
            decide(dict(self.state, runs=[self.result, self.result]))
        with self.assertRaises(ValueError):
            decide({"mode": "not-a-mode"})

    def test_empty_incomplete_or_skipped_cannot_pass(self):
        for fmt, data in (("node-tap", ""), ("node-tap", "# pass 1\n"),
                          ("go-json", "bad"), ("go-json", '{"Action":"start","Package":"x"}')):
            self.assertEqual(summarize(fmt, io.StringIO(data), 0, "retry", "v1")["status"], "partial")
        lines = ["start", "run", "skip", "pass"]
        records = [json.dumps(dict(Action=a, Package="p", Test="Test" if a in ("run", "skip") else ""))
                   for a in lines]
        self.assertEqual(summarize("go-json", records, 0, "retry", "v1")["status"], "partial")


class Installation(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="workflow test ")
        self.addCleanup(temp.cleanup)
        self.home = Path(temp.name).resolve()
        self.codex = self.home / ".codex"
        self.codex.mkdir()
        self.guide = self.codex / "AGENTS.md"
        self.root = self.home / ".agents/skills"
        self.env = dict(os.environ, HOME=str(self.home), CODEX_HOME=str(self.codex))
        self.env.pop("PYTHONPATH", None)

    def setup_action(self, action, success=True):
        result = subprocess.run([sys.executable, "-B", str(HERE / "setup.py"), action],
                                env=self.env, cwd=self.home, capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode == 0, success, result.stdout + result.stderr)

    def test_reuse_and_restore(self):
        initial = "# 已有设置\n保留这行".encode()
        self.guide.write_bytes(initial)
        shutil.copytree(HERE / "design-review", self.root / "design-review")
        self.setup_action("install")
        installed = self.guide.read_bytes()
        self.setup_action("install")
        self.assertEqual(self.guide.read_bytes(), installed)
        self.assertEqual(len(list(self.root.glob("*/SKILL.md"))), 13)
        self.guide.write_bytes(installed + b"\n# later\n")
        self.setup_action("uninstall")
        self.assertEqual(self.guide.read_bytes(), initial + b"\n# later\n")
        self.assertEqual([p.name for p in self.root.iterdir()], ["design-review"])

    def test_upgrade_keeps_user_owned_skills_and_detects_edits(self):
        shutil.copytree(HERE / "design-review", self.root / "design-review")
        self.setup_action("install")
        state = self.codex / "engineering-workflow-install.json"
        snapshot = state.read_bytes()
        self.setup_action("upgrade")
        self.assertEqual(state.read_bytes(), snapshot)
        skill = self.root / "feature-development/SKILL.md"
        skill.write_text("private changes")
        self.setup_action("upgrade", success=False)
        self.assertEqual(skill.read_text(), "private changes")
        self.assertEqual(state.read_bytes(), snapshot)

    def test_upgrade_can_add_absent_skills_and_uninstall(self):
        self.setup_action("install")
        state = self.codex / "engineering-workflow-install.json"
        record = json.loads(state.read_text())
        missing = ["project-resume", "spec-writing", "architecture-review", "financial-review",
                   "release-review", "knowledge-capture", "skill-evaluation", "multi-agent-review"]
        for name in missing:
            shutil.rmtree(self.root / name)
            record["created"].remove(name)
            del record["hashes"][name]
        state.write_text(json.dumps(record))
        self.setup_action("upgrade")
        self.assertTrue((self.root / "spec-writing/assets/tasks.md").is_file())
        for name in missing:
            self.assertTrue((self.root / name / "SKILL.md").is_file())
        self.assertTrue((self.root / "knowledge-capture/scripts/knowledge.py").is_file())
        self.assertTrue((self.root / "skill-evaluation/scripts/evaluate.py").is_file())
        self.setup_action("uninstall")
        self.assertEqual(list(self.root.iterdir()), [])

    def test_seven_skill_guide_and_managed_upgrade(self):
        self.guide.write_text("personal settings")
        shutil.copytree(HERE / "design-review", self.root / "design-review")
        self.setup_action("install")
        state = self.codex / "engineering-workflow-install.json"
        record = json.loads(state.read_text())
        original = record["added"]
        old = "".join(line for line in original.splitlines(keepends=True)
                      if not line.startswith(("- 跨模块或迁移", "- 历史经验用", "- 明确要求多 Agent")))
        self.guide.write_text("personal settings" + old)
        record["added"] = old
        for name in ("architecture-review", "financial-review", "release-review",
                     "knowledge-capture", "skill-evaluation", "multi-agent-review"):
            shutil.rmtree(self.root / name)
            record["created"].remove(name)
            del record["hashes"][name]
        workflow = self.root / "engineering-workflow"
        (workflow / "scripts/gates.py").unlink()
        (workflow / "scripts/collaboration.py").unlink()
        setup = runpy.run_path(str(HERE / "setup.py"))
        record["hashes"]["engineering-workflow"] = setup["fingerprint"](workflow)
        state.write_text(json.dumps(record))
        self.guide.write_text("personal settings" + old.replace("优先", "custom"))
        self.setup_action("upgrade", success=False)
        self.assertFalse((self.root / "release-review").exists())
        self.guide.write_text("personal settings" + old)
        self.setup_action("upgrade")
        self.assertEqual(self.guide.read_text(), "personal settings" + original)
        self.assertEqual(len(list(self.root.glob("*/SKILL.md"))), 13)
        self.assertTrue((workflow / "scripts/gates.py").is_file())
        self.setup_action("uninstall")
        self.assertEqual(self.guide.read_text(), "personal settings")
        self.assertEqual([p.name for p in self.root.iterdir()], ["design-review"])

    def test_twelve_to_thirteen_preserves_personal_guide_and_executes_installed_cli(self):
        self.guide.write_text("Personal settings")
        self.setup_action("install")
        state = self.codex / "engineering-workflow-install.json"
        record = json.loads(state.read_text())
        old = "".join(line for line in record["added"].splitlines(keepends=True)
                      if not line.startswith("- 明确要求多 Agent"))
        record["added"] = old
        self.guide.write_text("Personal settings" + old)
        record["created"].remove("multi-agent-review")
        del record["hashes"]["multi-agent-review"]
        shutil.rmtree(self.root / "multi-agent-review")
        workflow = self.root / "engineering-workflow"
        (workflow / "scripts/collaboration.py").unlink()
        setup = runpy.run_path(str(HERE / "setup.py"))
        record["hashes"]["engineering-workflow"] = setup["fingerprint"](workflow)
        state.write_text(json.dumps(record))
        self.setup_action("upgrade")
        upgraded = state.read_bytes()
        self.setup_action("upgrade")
        self.assertEqual(state.read_bytes(), upgraded)
        self.assertTrue((self.root / "multi-agent-review/references/protocol.md").is_file())
        context = dict(task="offline", revision="v1", round="1")
        rows = [dict(context, reviewer=name, role=role, status="clean", evidence="test fixture")
                for name, role in (("r1", "behavior"), ("r2", "risk"))]
        result = subprocess.check_output(
            [sys.executable, "-B", str(workflow / "scripts/sdd.py"), "cross-check"],
            input=json.dumps(dict(context, authors=["writer"], reviews=rows)), text=True,
            env=self.env, cwd=self.home)
        self.assertEqual(json.loads(result)["status"], "clean")
        self.setup_action("uninstall")
        self.assertEqual(self.guide.read_text(), "Personal settings")

    def test_clean_profile(self):
        self.setup_action("install")
        self.setup_action("check")
        self.setup_action("uninstall")
        self.assertFalse(self.guide.exists())
        self.assertEqual(list(self.root.iterdir()), [])

    def test_name_collision_preserves_existing_files(self):
        existing = self.root / "code-review/SKILL.md"
        existing.parent.mkdir(parents=True)
        existing.write_text("custom")
        self.setup_action("install", success=False)
        self.assertFalse(self.guide.exists())
        self.assertEqual(existing.read_text(), "custom")
        self.assertEqual(list(self.root.iterdir()), [existing.parent])

    def test_override_blocks_inactive_global_rules(self):
        (self.codex / "AGENTS.override.md").write_text("current override")
        self.setup_action("install", success=False)
        self.assertFalse(self.guide.exists())

    def test_rollback_protects_user_changes(self):
        self.setup_action("install")
        extra = self.root / "test-verification/custom.md"
        extra.write_text("personal")
        self.setup_action("uninstall", success=False)
        self.assertEqual(extra.read_text(), "personal")
        self.assertEqual(len(list(self.root.glob("*/SKILL.md"))), 13)

    @unittest.skipUnless(shutil.which("node"), "requires Node.js with node:test")
    def test_live_failure_repair_and_recheck(self):
        self.setup_action("install")
        route = self.root / "engineering-workflow/scripts/next_step.py"
        summary = self.root / "test-verification/scripts/summarize.py"
        task = {"mode": "develop", "revision": "bad", "required": ["retry"],
                "review": {"revision": "bad", "status": "clean"}}

        def decision():
            out = subprocess.check_output([sys.executable, str(route)], text=True, env=self.env,
                                          cwd=self.home, input=json.dumps(task))
            return json.loads(out)["next"]

        def run_test(expected):
            r = subprocess.run(["node", "--test", "--test-reporter=tap", "retry.cjs"],
                               capture_output=True, text=True, cwd=self.home, env=self.env)
            parsed = subprocess.run([sys.executable, str(summary), "node-tap", "--id", "retry",
                                     "--revision", task["revision"], "--exit-code", str(r.returncode)],
                                    input=r.stdout, capture_output=True, text=True, env=self.env, cwd=self.home)
            self.assertEqual(parsed.returncode, expected, parsed.stderr)
            task["runs"] = [json.loads(parsed.stdout)]

        case = self.home / "retry.cjs"
        case.write_text("require('node:test')('retry', () => "
                        "require('node:assert/strict').equal(require('./key.cjs')('old'),'old'))")
        feature = self.home / "key.cjs"
        feature.write_text("module.exports = key => 'new'")
        self.assertEqual(decision(), "test-verification")
        run_test(1)
        self.assertEqual(decision(), "feature-development")
        feature.write_text("module.exports = key => key || 'new'")
        task["revision"] = "fixed"
        self.assertEqual(decision(), "code-review")
        task["review"]["revision"] = "fixed"
        self.assertEqual(decision(), "test-verification")
        run_test(0)
        self.assertEqual(decision(), "report")
        case.write_text("require('node:test').skip('retry', () => {})")
        run_test(2)
        self.assertEqual(decision(), "resolve-gaps")


if __name__ == "__main__":
    unittest.main(verbosity=2)
