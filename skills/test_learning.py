"""Black-box tests in independent, temporary workspaces."""
import json
import os
from pathlib import Path
import subprocess
import sys
import unittest

if __package__:
    from . import test_sdd, test_reviews
else:
    import test_sdd, test_reviews


HERE = Path(__file__).resolve().parent
KNOWLEDGE = HERE / "knowledge-capture/scripts/knowledge.py"
EVALUATE = HERE / "skill-evaluation/scripts/evaluate.py"


class Learning(test_sdd.ProjectFixture, unittest.TestCase):
    def cli(self, script, *args, data=None, ok=True, cwd=None):
        result = subprocess.run([sys.executable, "-B", str(script), *args], cwd=cwd or self.root,
                                input=json.dumps(data), text=True, capture_output=True, timeout=12)
        self.assertEqual(result.returncode == 0, ok, result.stderr or result.stdout)
        if ok:
            return json.loads(result.stdout)
        self.assertNotIn("Traceback", result.stderr)
        self.assertIn("项目经验检查未通过" if script == KNOWLEDGE else "评估未完成", result.stderr)

    def evidence(self):
        return {"id": "retry-on-timeout", "revision": self.states()["TASK-001"]["revision"],
                "check": "unit", "scope": "local fixture only", "decision": "reuse the order",
                "reason": "the first reply can be lost", "limit": "requires a known order ID"}

    def save(self, item, ok=True):
        return self.cli(KNOWLEDGE, "record", "retry", "TASK-001", data=item, ok=ok)

    def test_only_verified_current_evidence_and_no_secrets(self):
        item = self.evidence()
        self.save(item, False)
        self.verify()
        for invalid in (dict(reason="  "), dict(check="unknown"), dict(revision="v0"),
                        dict(reason="Authorization: Bearer example"), dict(limit="cpf=11122233344"),
                        dict(scope="token: mock-value"), dict(extra="ignored"), dict(id="../other")):
            self.save(dict(item, **invalid), False)
        self.assertFalse((self.folder / "knowledge.jsonl").exists())

    def test_read_only_list_drift_and_supersession(self):
        self.verify()
        item = self.evidence()
        self.save(item)
        book = self.folder / "knowledge.jsonl"
        before = book.read_bytes()
        self.save(dict(item, reason="overwrite"), False)
        self.assertEqual(self.cli(KNOWLEDGE, "list")[0]["status"], "current")
        self.assertEqual(book.read_bytes(), before)
        (self.root / "retry.py").write_text("fix")
        self.assertEqual(self.cli(KNOWLEDGE, "list", "retry")[0]["status"], "stale")
        self.save(dict(item, id="next"), False)
        self.verify()
        self.save(dict(self.evidence(), id="new", supersedes=item["id"]))
        self.save(dict(self.evidence(), id="duplicate", supersedes=item["id"]), False)
        self.assertEqual([r["status"] for r in self.cli(KNOWLEDGE, "list")], ["superseded", "current"])
        self.assertTrue(book.read_bytes().startswith(before))
        self.event("check", id="unit", status="failed", exit_code=1)
        self.assertEqual(self.cli(KNOWLEDGE, "list")[-1]["status"], "stale")

    def test_project_isolation_and_tampered_history(self):
        self.verify()
        self.save(self.evidence())
        other = self.root.parent / "Other"
        other.mkdir()
        self.assertEqual([], self.cli(KNOWLEDGE, "list", cwd=other))
        self.assertEqual([], self.cli(EVALUATE, "report", cwd=other)["features"])
        self.assertFalse(list(other.iterdir()))
        self.cli(KNOWLEDGE, "list", "../retry", ok=False)
        book = self.folder / "knowledge.jsonl"
        book.write_text("invalid data")
        self.cli(KNOWLEDGE, "list", ok=False)
        self.save(dict(self.evidence(), id="next"), False)
        self.assertEqual(book.read_text(), "invalid data")

    def test_symlinks_never_followed(self):
        self.verify()
        external = self.root.parent / "private"
        external.write_text("")
        (self.folder / "knowledge.jsonl").symlink_to(external)
        self.cli(KNOWLEDGE, "list", ok=False)
        self.save(self.evidence(), False)
        self.assertEqual(external.read_text(), "")

    def report(self):
        previous = self.log.read_bytes()
        report = self.cli(EVALUATE, "report", "retry")["features"][0]
        self.assertEqual(self.log.read_bytes(), previous)
        self.assertNotIn("fixture", json.dumps(report))
        return report

    def test_metrics_use_denominators_and_separate_history_from_current_state(self):
        initial = self.report()
        self.assertIsNone(initial["first_review_clean"]["rate"])
        self.assertIsNone(initial["rework"]["rate"])
        self.assertEqual(initial["verified_tasks"]["rate"], 0)
        self.event("implemented")
        self.event("review", status="changes")
        self.verify()
        self.verify("TASK-002")
        result = self.report()
        self.assertEqual(result["verified_requirements"]["count"], 2)
        self.assertEqual(result["verified_tasks"]["total"], 3)
        self.assertEqual(result["first_review_clean"], {"count": 1, "total": 2, "rate": 0.5})
        self.assertEqual(result["rework"]["rate"], 0.5)
        self.event("check", "TASK-002", id="unit", status="partial")
        self.assertEqual(self.report()["verified_requirements"]["count"], 1)
        (self.root / "retry.py").write_text("changed")
        result = self.report()
        self.assertEqual(result["states"], {"stale": 1, "waiting": 1, "pending": 1})
        self.assertEqual(result["verified_tasks"]["count"], 0)
        self.assertEqual(result["first_review_clean"]["rate"], 0.5)

    def test_gate_failures_and_blockers_are_distinct(self):
        self.items[0]["reviews"] = ["architecture"]
        self.save_tasks()
        self.verify()
        entries = {name: {"status": "passed", "evidence": "isolated fixture"}
                   for name in ["boundaries", "compatibility", "isolation", "recovery"]}
        entries["recovery"]["status"] = "blocked"
        self.event("gate", id="architecture", items=entries)
        self.assertEqual(self.report()["gates"]["architecture"], {"blocked": 1})
        self.assertEqual(self.report()["rework"]["count"], 0)
        entries["recovery"]["status"] = "failed"
        self.event("gate", id="architecture", items=entries)
        self.assertEqual(self.report()["gates"]["architecture"], {"failed": 1})
        self.assertEqual(self.report()["rework"]["count"], 1)
        self.assertEqual(self.report()["verified_tasks"]["count"], 0)

    def test_compare_matched_measurements_only(self):
        rows = [{"case": "billing", "baseline": {"minutes": 7, "tokens": 200, "regressions": 0},
                 "candidate": {"minutes": 4, "tokens": 155, "regressions": 1}},
                {"case": "tags", "baseline": {"minutes": 3, "tokens": 50},
                 "candidate": {"minutes": 2}}]
        result = self.cli(EVALUATE, "compare", data=rows)
        self.assertEqual(result["minutes"], {"pairs": 2, "baseline": 5, "candidate": 3, "delta": -2})
        self.assertEqual(result["tokens"]["pairs"], 1)
        self.assertEqual(result["regressions"]["delta"], 1)
        self.assertIsNone(result["interventions"]["delta"])
        for bad in (rows * 2, [], [dict(rows[0], candidate={"tokens": False})],
                    [dict(rows[0], candidate={"minutes": -1})], [dict(rows[0], candidate={"minutes": None})]):
            self.cli(EVALUATE, "compare", data=bad, ok=False)

    def test_installed_workflow_through_review_capture_and_evaluation(self):
        # One disposable installation, a separate project, and explicit synthetic evidence.
        home = self.root.parent / "isolated profile"
        home.mkdir()
        env = dict(os.environ, HOME=str(home), CODEX_HOME=str(home / ".codex"))
        env.pop("PYTHONPATH", None)
        root = home / ".agents/skills"
        scripts = root / "engineering-workflow/scripts"
        runner = scripts / "sdd.py"
        book = root / "knowledge-capture/scripts/knowledge.py"
        evaluation = root / "skill-evaluation/scripts/evaluate.py"

        def setup(action):
            proc = subprocess.run([sys.executable, "-B", str(HERE / "setup.py"), action],
                                  cwd=home, env=env, text=True, capture_output=True, timeout=30)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)

        setup("install")
        path = self.cli(scripts / "next_step.py", data={"mode": "auto", "reviews": list(test_reviews.FIELDS)})
        self.assertEqual(path["mode"], "high-risk")
        self.items = self.items[:1]
        self.items[0].update(reviews=path["reviews"], reqs=["REQ-001", "REQ-002", "REQ-003"])
        self.items[0]["checks"]["failure"] = "synthetic timeout"
        self.save_tasks(path["mode"])
        rev = self.cli(runner, "resume", "retry")["tasks"][0]["revision"]

        def record(**kw):
            return self.cli(runner, "record", "retry", "TASK-001",
                            data=dict(kw, revision=rev, evidence="synthetic offline fixture"))

        record(kind="implemented")
        record(kind="review", status="clean")
        record(id="unit", status="passed", exit_code=0)
        current = record(id="failure", status="passed", exit_code=0)
        for domain in path["reviews"]:
            self.assertEqual(current["next"], domain + "-review")
            if domain == "release":
                current = record(kind="gate", id=domain, items=test_reviews.items(domain, {"status": "blocked"}))
                self.assertEqual(current["next"], "resolve-gaps")
                self.assertEqual(self.cli(evaluation, "report")["features"][0]["verified_tasks"]["count"], 0)
            current = record(kind="gate", id=domain, items=test_reviews.items(domain))
        self.assertEqual(current["next"], "report")
        self.cli(book, "record", "retry", "TASK-001", data=self.evidence())
        self.assertEqual(self.cli(book, "list")[0]["status"], "current")
        summary = self.cli(evaluation, "report")["features"][0]
        self.assertEqual(summary["verified_requirements"]["count"], 3)
        self.assertEqual(summary["gates"], {d: {"passed": 1} for d in path["reviews"]})
        (self.root / "retry.py").write_text("updated")
        self.assertEqual(self.cli(evaluation, "report")["features"][0]["states"], {"stale": 1})
        self.assertEqual(self.cli(book, "list")[0]["status"], "stale")
        setup("uninstall")
        self.assertTrue((self.folder / "knowledge.jsonl").exists())

    def test_bad_spec_cannot_be_silently_counted_as_success(self):
        self.verify()
        self.execute("init", "draft")
        result = self.cli(EVALUATE, "report")
        self.assertEqual(len(result["features"]), 1)
        self.assertIn("draft", result["unavailable"])
        self.cli(EVALUATE, "report", "draft", ok=False)


if __name__ == "__main__":
    unittest.main()
