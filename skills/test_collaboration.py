"""Isolated CLI tests of the protocol. Participants below are synthetic data, never agents."""
import json
import os
import subprocess
import sys
import unittest

if __package__:
    from . import test_reviews, test_sdd
else:
    import test_reviews, test_sdd


class Collaboration(test_sdd.ProjectFixture, unittest.TestCase):
    key = "TASK-001"

    def setUp(self):
        super().setUp()
        for task in self.items:
            task["cross_review"] = True
        self.save_tasks()

    def implemented(self):
        self.event("implemented", authors=["builder", "integrator"])
        return self.states()[self.key]

    def peer(self, role="behavior", reviewer="reader-a", status="clean", ok=True, **extra):
        state = self.states()[self.key]
        payload = dict(kind="peer", task=self.key, role=role, reviewer=reviewer,
                       status=status, evidence="fixture: counterexample tested",
                       revision=state["revision"], round=state["round"])
        payload.update(extra)
        prior = self.log.read_bytes()
        result = self.execute("record", "retry", self.key, data=payload, ok=ok)
        if not ok:
            self.assertEqual(self.log.read_bytes(), prior)
        return result

    def test_explicit_routing_preserves_read_only_and_existing_quick_path(self):
        decide = test_sdd.decide
        self.assertEqual(decide(dict(mode="cross-review", high_risk=True)),
                         {"next": "multi-agent-review", "scope": "read-only"})
        self.assertEqual(decide(dict(mode="auto", size="local"))["next"], "direct-edit")
        self.assertEqual(decide(dict(mode="analysis", cross_review=True))["next"], "answer")
        self.assertEqual(decide(dict(mode="review", cross_review=True))["scope"], "read-only")
        route = decide(dict(mode="auto", cross_review=True, reviews=["financial"]))
        self.assertEqual(route["mode"], "high-risk")
        self.assertTrue(route["cross_review"])

    def test_dispatch_scopes_capacity_and_dependencies(self):
        before = self.log.read_bytes()
        self.assertEqual(self.execute("dispatch", "retry")["jobs"], [])
        jobs = self.execute("dispatch", "retry", "--include-work")["jobs"]
        self.assertEqual([job["task"] for job in jobs], [self.key, "TASK-003"])
        self.assertEqual(jobs[0]["write_files"], ["retry.py"])
        self.assertEqual(len(self.execute("dispatch", "retry", "--include-work", "--limit", "1")["jobs"]), 1)
        self.execute("dispatch", "retry", "--limit", "0", ok=False)
        self.assertEqual(self.log.read_bytes(), before)
        self.event("working")
        result = self.execute("dispatch", "retry", "--include-work")
        self.assertEqual([job["task"] for job in result["jobs"]], ["TASK-003"])

    def test_overlap_alias_and_active_work_never_parallel(self):
        os.link(self.root / "retry.py", self.root / "alias.py")
        for path in ("retry.py", "RETRY.py", "alias.py"):
            self.items[2]["files"] = [path]
            self.save_tasks()
            jobs = self.execute("dispatch", "retry", "--include-work")["jobs"]
            self.assertEqual([job["task"] for job in jobs], [self.key])
        self.event("working")
        self.assertEqual(self.execute("dispatch", "retry", "--include-work")["jobs"], [])
        (self.root / "retry.py").write_text("work in progress")
        self.assertEqual(self.execute("dispatch", "retry", "--include-work")["jobs"], [])

    def test_frozen_revision_and_independent_read_only_briefs(self):
        state = self.implemented()
        jobs = self.execute("dispatch", "retry")["jobs"]
        self.assertEqual({j["role"] for j in jobs}, {"behavior", "risk"})
        for job in jobs:
            self.assertEqual(job["write_files"], [])
            self.assertEqual(job["revision"], state["revision"])
            self.assertEqual(job["round"], state["round"])
            self.assertNotIn("fixture", json.dumps(job))
        self.peer(evidence="private conclusion")
        remaining = self.execute("dispatch", "retry")["jobs"]
        self.assertEqual([j["role"] for j in remaining], ["risk"])
        self.assertNotIn("private conclusion", json.dumps(remaining))

    def test_rejects_self_duplicate_invalid_and_bypass(self):
        self.event("implemented", ok=False)
        self.event("implemented", authors=["same", "Same"], ok=False)
        self.implemented()
        self.event("review", status="clean", ok=False)
        self.event("check", id="unit", status="passed", exit_code=0, ok=False)
        for kwargs in [dict(reviewer="BUILDER"), dict(reviewer="integrator"), dict(role="unknown"),
                       dict(reviewer=""), dict(evidence=" "), dict(task="TASK-003"), dict(status="skip")]:
            self.peer(ok=False, **kwargs)
        self.peer()
        self.peer(role="risk", reviewer="READER-A", ok=False)
        self.peer(reviewer="reader-b", ok=False)
        self.event("review", status="clean", ok=False)
        self.assertEqual(self.states()[self.key]["state"], "awaiting-peer")

    def test_changes_win_in_both_orders_and_old_round_is_rejected(self):
        old = self.implemented()
        self.peer(status="changes")
        held = self.execute("dispatch", "retry", "--include-work")["deferred"]
        self.assertIn(dict(task=self.key, role="implement", reason="check-outstanding-review"), held)
        self.peer("risk", "reader-b")
        self.assertEqual(self.states()[self.key]["state"], "rework")
        self.peer(reviewer="reader-c", ok=False)
        self.event("check", id="unit", status="passed", exit_code=0, ok=False)
        new = self.implemented()
        self.assertEqual(old["revision"], new["revision"])
        self.assertNotEqual(old["round"], new["round"])
        self.peer(round=old["round"], ok=False)
        self.peer()
        self.peer("risk", "reader-b", "changes")
        self.assertEqual(self.states()[self.key]["state"], "rework")

    def test_blocked_peer_can_supply_missing_evidence_then_existing_gates_apply(self):
        self.items[0]["reviews"] = ["architecture"]
        self.save_tasks()
        self.implemented()
        self.peer(status="blocked")
        self.peer("risk", "reader-b")
        self.assertEqual(self.states()[self.key]["state"], "incomplete")
        self.event("review", status="clean", ok=False)
        self.peer(evidence="new fixture evidence")
        self.assertEqual(self.states()[self.key]["next"], "test-verification")
        self.event("check", id="unit", status="passed", exit_code=0)
        self.assertEqual(self.states()[self.key]["next"], "architecture-review")
        self.event("gate", id="architecture", items=test_reviews.items("architecture"))
        self.assertEqual(self.states()[self.key]["state"], "verified")
        self.assertEqual(self.states()["TASK-002"]["state"], "pending")
        self.assertIn("blocked", self.log.read_text())

    def test_drift_and_old_workflow_cannot_reuse_verdicts(self):
        old = self.implemented()
        self.peer()
        (self.root / "retry.py").write_text("new revision")
        self.assertEqual(self.states()[self.key]["state"], "stale")
        self.peer_after_change(old)
        self.implemented()
        self.peer("risk", "reader-b", revision=old["revision"], ok=False)
        self.assertEqual(self.states()[self.key]["pending_roles"], ["behavior", "risk"])
        self.items[0]["cross_review"] = "false"
        self.save_tasks()
        self.execute("resume", ok=False)

    def peer_after_change(self, old):
        data = dict(kind="peer", task=self.key, role="risk", reviewer="reader-b", status="clean",
                    evidence="old answer", revision=old["revision"], round=old["round"])
        self.execute("record", "retry", self.key, data=data, ok=False)

    def test_simultaneous_receipts_are_serialized(self):
        state = self.implemented()
        writers = []
        for role in ("behavior", "risk"):
            item = dict(task=self.key, kind="peer", role=role, reviewer="reader-" + role,
                        revision=state["revision"], round=state["round"], status="clean", evidence="fixture")
            proc = subprocess.Popen([sys.executable, "-B", str(test_sdd.SCRIPT), "record", "retry", self.key],
                                    text=True, cwd=self.root, stdin=subprocess.PIPE,
                                    stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
            proc.stdin.write(json.dumps(item))
            writers.append(proc)
        for proc in writers:
            proc.stdin.close()
        for proc in writers:
            with proc:
                self.assertEqual(proc.wait(timeout=10), 0, proc.stderr.read())
        self.assertEqual(self.states()[self.key]["review"], "clean")
        self.assertEqual(self.log.read_text().count('"kind":"peer"'), 2)

    def test_dispatch_excludes_dependency_read_write_conflict(self):
        self.implemented()
        self.peer()
        self.peer("risk", "reader-b")
        self.event("check", id="unit", status="passed", exit_code=0)
        self.items[2]["files"] = ["retry.py"]
        self.save_tasks()
        result = self.execute("dispatch", "retry", "--include-work")
        self.assertEqual([job["task"] for job in result["jobs"]], ["TASK-002"])
        self.assertEqual(result["deferred"][0]["reason"], "overlap")
        self.items.reverse()
        self.save_tasks()
        result = self.execute("dispatch", "retry", "--include-work")
        self.assertEqual([job["task"] for job in result["jobs"]], ["TASK-003"])
        self.assertEqual(result["deferred"][0]["reason"], "overlap")

    def test_read_only_check_without_project(self):
        context = dict(task="billing", revision="revision-a", round="batch-1")
        row = dict(context, role="risk", reviewer="r1", status="clean", evidence="case 1")
        payload = dict(context, authors=["writer"], reviews=[row])
        empty = self.root.parent / "no-spec"
        empty.mkdir()
        self.execute("cross-check", data=payload, root=empty, ok=False)
        payload["reviews"].append(dict(row, role="behavior", reviewer="r2"))
        self.assertEqual(self.execute("cross-check", data=payload, root=empty)["status"], "clean")
        payload["reviews"][0]["revision"] = "other"
        self.execute("cross-check", data=payload, root=empty, ok=False)
        self.assertFalse(list(empty.iterdir()))

    def test_effect_report_counts_pairs_and_rework_once(self):
        def report():
            script = test_sdd.HERE / "skill-evaluation/scripts/evaluate.py"
            data = subprocess.check_output([sys.executable, "-B", str(script), "report", "retry"], cwd=self.root)
            return json.loads(data)["features"][0]
        self.implemented()
        self.peer()
        self.assertIsNone(report()["first_review_clean"]["rate"])
        self.peer("risk", "reader-b", "changes")
        self.implemented()
        self.peer()
        self.peer("risk", "reader-b")
        self.event("check", id="unit", status="passed", exit_code=0)
        result = report()
        self.assertEqual(result["first_review_clean"], {"count": 0, "total": 1, "rate": 0})
        self.assertEqual(result["rework"]["count"], 1)
        self.assertEqual(result["peer_reviews"], {"clean": 1, "pending": 2})


if __name__ == "__main__":
    unittest.main()
