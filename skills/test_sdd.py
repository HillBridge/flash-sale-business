"""End-to-end SDD checks. Every command runs in a separate process in a temporary project."""
import json
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile
import unittest


HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "engineering-workflow/scripts/sdd.py"
decide = runpy.run_path(str(SCRIPT.with_name("next_step.py")))["decide"]


class Routing(unittest.TestCase):
    def test_four_modes(self):
        for size, high, expected in (("local", False, "direct-edit"), ("standard", False, "feature-development"),
                                     ("complex", False, "spec-writing"), ("local", True, "spec-writing")):
            decision = decide({"mode": "auto", "size": size, "high_risk": high})
            self.assertEqual(decision["next"], expected)
            if high:
                self.assertEqual(decision["mode"], "high-risk")
        self.assertEqual(decide({"mode": "full", "has_spec": True})["next"], "project-resume")
        self.assertEqual(decide({"mode": "resume"})["scope"], "read-only")

    def test_spec_identifier_cannot_reuse_old_results(self):
        review = {"revision": "same", "status": "clean"}
        run = {"revision": "same", "id": "unit", "status": "passed", "evidence": "ok"}
        state = {"mode": "develop", "revision": "same", "review": review, "required": ["unit"], "runs": [run]}
        self.assertEqual(decide(state)["next"], "report")
        state["spec_version"] = "v2"
        self.assertEqual(decide(state)["next"], "code-review")
        review["spec_version"] = "v2"
        self.assertEqual(decide(state)["next"], "test-verification")
        run["spec_version"] = "v2"
        self.assertEqual(decide(state)["next"], "report")


class ProjectFixture:
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name) / "checkout A"
        self.root.mkdir()
        self.execute("init", "retry")
        self.folder = self.root / "specs/retry"
        self.log = self.folder / "verification.md"
        self.spec = self.folder / "spec.md"
        self.plan = self.folder / "plan.md"
        self.tasks = self.folder / "tasks.md"
        self.spec.write_text("# Order\nSame user.\n## REQ-001 Retry\nOne order.\n"
                             "## REQ-002 Display\nShow the existing order.\n## REQ-003 Theme\nUse blue.\n")
        self.plan.write_text("# Plan\nOffline fixture.\n## 回退\nRestore the original version.\n")
        self.items = [
            dict(id=f"TASK-00{i}", title=name, depends=["TASK-001"] if i == 2 else [],
                 reqs=[f"REQ-00{i}"], files=[name], checks={"unit": "exercise " + name})
            for i, name in enumerate(("retry.py", "display.py", "theme.css"), 1)]
        for entry in self.items:
            (self.root / entry["files"][0]).write_text("v1")
        self.save_tasks()

    def save_tasks(self, mode="full", **fields):
        data = dict(mode=mode, tasks=self.items, **fields)
        self.tasks.write_text("# Tasks\n```json\n" + json.dumps(data) + "\n```\n")

    def execute(self, *args, data=None, ok=True, root=None):
        p = subprocess.run([sys.executable, "-B", str(SCRIPT), *args], cwd=root or self.root,
                           text=True, capture_output=True, input=json.dumps(data), timeout=10)
        self.assertEqual(p.returncode == 0, ok, p.stderr or p.stdout)
        if not ok:
            self.assertNotIn("Traceback", p.stderr)
            return p.stderr
        return json.loads(p.stdout)

    def states(self):
        return {task["id"]: task for task in self.execute("resume")["tasks"]}

    def event(self, kind, key="TASK-001", ok=True, **fields):
        rev = self.states()[key]["revision"]
        data = {"revision": rev, "kind": kind, "evidence": "fixture", **fields}
        return self.execute("record", "retry", key, data=data, ok=ok)

    def verify(self, key="TASK-001"):
        self.event("implemented", key)
        self.event("review", key, status="clean")
        return self.event("check", key, id="unit", status="passed", exit_code=0)


class Project(ProjectFixture, unittest.TestCase):
    def test_only_affected_tasks_and_dependencies_expire(self):
        for key in ("TASK-001", "TASK-002", "TASK-003"):
            result = self.verify(key)
        self.assertEqual(result["next"], "report")
        self.spec.write_text(self.spec.read_text().replace("One order.", "Preserve the order ID."))
        states = self.states()
        self.assertEqual(states["TASK-001"]["changed"], ["REQ-001"])
        self.assertEqual(states["TASK-002"]["state"], "waiting")
        self.assertEqual(states["TASK-003"]["state"], "verified")
        self.verify()
        self.assertEqual(self.states()["TASK-002"]["changed"], ["TASK-001"])

    def test_inflight_result_rejected_on_code_drift(self):
        self.verify()
        rev = self.states()["TASK-001"]["revision"]
        old = self.log.read_bytes()
        (self.root / "retry.py").write_text("new uncommitted content")
        self.event("check", revision=rev, id="unit", status="passed", exit_code=0, ok=False)
        self.assertEqual(self.log.read_bytes(), old)
        self.assertEqual(self.states()["TASK-001"]["changed"], ["file:retry.py"])

    def test_missing_file_cannot_be_marked_implemented(self):
        self.verify()
        (self.root / "retry.py").unlink()
        self.assertEqual(self.states()["TASK-001"]["state"], "stale")
        self.event("implemented", ok=False)

    def test_read_only_resume_and_blocked_parallel_work(self):
        self.event("working", evidence="retry now reuses the original key")
        old = self.log.stat().st_mtime_ns
        self.assertEqual(self.states()["TASK-001"]["state"], "working")
        self.assertEqual(self.log.stat().st_mtime_ns, old)
        self.assertEqual(self.event("blocked", evidence="offline")["next_task"], "TASK-003")
        self.event("implemented", key="TASK-002", ok=False)

    def test_no_mixing_evidence_across_workspaces(self):
        self.verify()
        second = self.root.parent / "checkout B"
        shutil.copytree(self.root, second)
        result = self.execute("resume", root=second)
        self.assertEqual(result["tasks"][0]["changed"], ["workspace"])

    def test_incomplete_checks_or_stale_approval_never_pass(self):
        self.event("implemented")
        self.event("check", id="unit", status="passed", exit_code=0, ok=False)
        self.event("review", status="changes")
        self.assertEqual(self.states()["TASK-001"]["state"], "rework")
        self.event("implemented")
        self.event("review", status="clean")
        for bad in ({"id": "unlisted"}, {"evidence": " "}, {"exit_code": 1}, {"exit_code": False}):
            self.event("check", ok=False, **{"id": "unit", "status": "passed", "exit_code": 0, **bad})
        self.event("check", id="unit", status="partial")
        self.assertEqual(self.states()["TASK-001"]["state"], "incomplete")
        self.event("check", id="unit", status="failed", exit_code=1, evidence="assertion failed")
        self.assertEqual(self.states()["TASK-001"]["state"], "rework")
        self.verify()
        self.assertIn("assertion failed", self.log.read_text())

    def test_changed_plan_and_added_check_invalidate_history(self):
        self.verify()
        self.plan.write_text(self.plan.read_text() + "Updated fallback.\n")
        self.assertEqual(self.states()["TASK-001"]["changed"], ["plan"])
        self.verify()
        self.items[0]["checks"]["integration"] = "same order"
        self.save_tasks()
        self.assertEqual(self.states()["TASK-001"]["changed"], ["task"])
        self.verify()
        self.assertEqual(self.states()["TASK-001"]["missing"], ["integration"])

    def test_high_risk_requires_exception_scenario(self):
        self.save_tasks("high-risk")
        self.execute("resume", ok=False)
        for item in self.items:
            item["checks"]["failure"] = "simulate timeout"
        self.save_tasks("high-risk")
        self.verify()
        self.assertEqual(self.states()["TASK-001"]["missing"], ["failure"])
        self.event("check", id="failure", status="passed", exit_code=0)
        self.assertEqual(self.states()["TASK-001"]["state"], "verified")

    def test_orphans_cycles_and_unknown_dependencies(self):
        self.items[0]["depends"] = ["TASK-002"]
        self.save_tasks()
        self.execute("resume", ok=False)
        self.items[0]["depends"] = ["TASK-999"]
        self.save_tasks()
        self.execute("resume", ok=False)
        self.items[0]["depends"] = []
        self.items.pop()
        self.save_tasks()
        self.execute("resume", ok=False)

    def test_old_task_cannot_silently_disappear(self):
        self.verify("TASK-003")
        self.items.pop()
        self.spec.write_text(self.spec.read_text().split("## REQ-003")[0])
        self.save_tasks()
        self.execute("resume", ok=False)
        self.save_tasks(retired={"TASK-003": "approved removal", "REQ-003": "feature dropped"})
        self.assertEqual(self.execute("resume")["historical_only"], ["TASK-003"])

    def test_no_overwrite_and_no_path_escape(self):
        self.execute("init", "retry", ok=False)
        self.execute("init", "../outside", ok=False)
        (self.root / "link").symlink_to(self.spec)
        for path in ("../outside", "/etc/hosts", "link", "specs/retry/verification.md"):
            self.items[0]["files"] = [path]
            self.save_tasks()
            self.execute("resume", ok=False)

    def test_multiple_specs_drafts_and_legacy(self):
        self.execute("init", "other", "--mode", "high-risk")
        self.assertEqual(self.execute("resume")["next"], "select-feature")
        self.execute("resume", "other", ok=False)
        empty = self.root.parent / "empty"
        empty.mkdir()
        self.assertEqual(self.execute("resume", root=empty)["next"], "inspect-existing-plan")
        self.assertFalse(list(empty.iterdir()))


if __name__ == "__main__":
    unittest.main(verbosity=2)
