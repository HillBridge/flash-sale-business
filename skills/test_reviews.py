"""Exercise specialist reviews using real SDD CLI processes, no network or model calls."""
import json
import subprocess
import sys
import unittest

if __package__:
    from . import test_sdd
else:
    import test_sdd


FIELDS = {
    "architecture": ["boundaries", "compatibility", "isolation", "recovery"],
    "financial": ["amount", "authorization", "idempotency", "state", "reconciliation", "privacy"],
    "release": ["candidate", "acceptance", "rollout", "monitoring", "rollback"],
}


def items(domain, change=None):
    result = {name: {"status": "passed", "evidence": "fixture assertion " + name}
              for name in FIELDS[domain]}
    if change:
        result[FIELDS[domain][0]].update(change)
    return result


class Reviews(test_sdd.ProjectFixture, unittest.TestCase):
    def configure(self, *domains):
        self.items[0]["reviews"] = list(domains)
        if "release" in domains:
            self.items[0]["depends"] = ["TASK-003"]
            self.items[1]["depends"] = []
            self.items[0]["depends"].append("TASK-002")
        for item in self.items:
            item["checks"]["failure"] = "fail safely"
        self.save_tasks("high-risk")

    def checked(self, key="TASK-001"):
        self.verify(key)
        self.event("check", key, id="failure", status="passed", exit_code=0)
        return self.states()[key]

    def gate(self, domain, change=None, **kwargs):
        return self.event("gate", id=domain, items=items(domain, change), **kwargs)

    def test_single_requests_read_only_and_money_escalates(self):
        for mode, action in {**{k: k + "-review" for k in FIELDS},
                             "knowledge": "knowledge-capture", "evaluate": "skill-evaluation"}.items():
            result = test_sdd.decide(dict(mode=mode, high_risk=True, needs_plan=True))
            self.assertEqual(result, {"next": action, "scope": "read-only"})
        for domains, level in [(["architecture"], "full"), (["financial"], "high-risk")]:
            state = test_sdd.decide(dict(mode="auto", size="local", reviews=domains))
            self.assertEqual(state, {"mode": level, "next": "spec-writing", "reviews": domains})

    def test_standalone_assessment_never_writes(self):
        before = self.log.read_bytes()
        for domain in FIELDS:
            self.assertEqual(self.execute("assess", domain, data=items(domain))["status"], "passed")
            missing = items(domain)
            del missing[FIELDS[domain][0]]
            self.execute("assess", domain, data=missing, ok=False)
            self.execute("assess", domain, data=items(domain, {"evidence": " "}), ok=False)
            self.execute("assess", domain, data=items(domain, {"status": "skipped"}), ok=False)
        self.assertEqual(before, self.log.read_bytes())

    def test_assess_failure_and_block_exit_nonzero_with_details(self):
        for status, code in (("blocked", 2), ("failed", 1)):
            payload = items("release", {"status": status})
            payload["monitoring"]["status"] = "blocked"
            p = subprocess.run([sys.executable, "-B", str(test_sdd.SCRIPT), "assess", "release"],
                               input=json.dumps(payload), text=True, capture_output=True, cwd=self.root)
            self.assertEqual(p.returncode, code)
            self.assertEqual(json.loads(p.stdout)["status"], status)
            self.assertIn("monitoring", json.loads(p.stdout)["blocked"])

    def test_unknown_duplicate_financial_and_narrow_release_scope(self):
        for invalid in (["unknown"], ["architecture", "architecture"], ["financial"], ["release"], "release"):
            self.items[0]["reviews"] = invalid
            self.save_tasks()
            self.execute("resume", ok=False)

    def test_partial_failed_or_premature_review_never_passes(self):
        self.configure("financial")
        self.gate("financial", ok=False)
        self.verify()
        self.gate("financial", ok=False)
        self.event("check", id="failure", status="passed", exit_code=0)
        old = self.log.read_bytes()
        self.gate("architecture", ok=False)
        self.gate("financial", {"status": "blocked"}, status="passed", ok=False)
        self.gate("financial", {"evidence": ""}, ok=False)
        self.assertEqual(self.log.read_bytes(), old)
        self.gate("financial", {"status": "blocked"})
        self.assertEqual(self.states()["TASK-001"]["state"], "incomplete")
        self.gate("financial", {"status": "failed"})
        self.assertEqual(self.states()["TASK-001"]["state"], "rework")
        self.gate("financial", ok=False)
        self.checked()
        self.gate("financial")
        self.assertEqual(self.states()["TASK-001"]["state"], "verified")
        self.assertIn("failed", self.log.read_text())

    def test_release_requires_current_checks_and_all_prior_reviews(self):
        self.configure("release", "financial", "architecture")
        self.checked("TASK-003")
        self.checked("TASK-002")
        self.assertEqual(self.checked()["next"], "architecture-review")
        self.gate("release", ok=False)
        self.assertEqual(self.gate("architecture")["next"], "financial-review")
        self.assertEqual(self.gate("financial")["next"], "release-review")
        self.assertEqual(self.gate("release")["next"], "report")
        retry = self.event("check", id="unit", status="passed", exit_code=0)
        self.assertEqual(retry["next"], "architecture-review")
        for domain in FIELDS:
            self.gate(domain)
        self.event("check", key="TASK-003", id="unit", status="failed", exit_code=1)
        self.assertEqual(self.states()["TASK-001"]["state"], "waiting")
        self.event("check", key="TASK-003", id="unit", status="passed", exit_code=0)
        self.assertEqual(self.states()["TASK-001"]["state"], "stale")

    def test_new_revision_rejects_stale_review_and_unblocks_other_tasks(self):
        self.configure("architecture")
        rev = self.checked()["revision"]
        self.assertEqual(self.gate("architecture", {"status": "blocked"})["next_task"], "TASK-003")
        (self.root / "retry.py").write_text("new")
        self.gate("architecture", revision=rev, ok=False)
        self.assertEqual(self.states()["TASK-001"]["state"], "stale")


if __name__ == "__main__":
    unittest.main()
