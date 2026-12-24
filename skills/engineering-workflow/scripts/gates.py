"""Validate evidence structure only. A passing checklist never authorizes a release."""

ITEMS = {
    "architecture": ("boundaries", "compatibility", "isolation", "recovery"),
    "financial": ("amount", "authorization", "idempotency", "state", "reconciliation", "privacy"),
    "release": ("candidate", "acceptance", "rollout", "monitoring", "rollback"),
}


def assess(domain, items):
    required = ITEMS[domain]
    if not isinstance(items, dict) or set(items) != set(required):
        raise ValueError(f"{domain} 需要逐项给出 {', '.join(required)}")
    for name, item in items.items():
        if (not isinstance(item, dict) or set(item) != {"status", "evidence"}
                or item["status"] not in ("passed", "failed", "blocked")
                or not isinstance(item["evidence"], str) or not item["evidence"].strip()
                or len(item["evidence"]) > 500):
            raise ValueError(f"{name} 需要明确的结果和脱敏依据（最多 500 字）")
    failed = [name for name in required if items[name]["status"] == "failed"]
    blocked = [name for name in required if items[name]["status"] == "blocked"]
    return {"id": domain, "status": "failed" if failed else "blocked" if blocked else "passed",
            "failed": failed, "blocked": blocked}


def advance(domains, outcomes, state, step):
    """Only completed ordinary checks can enter the specialist sequence."""
    if step["next"] != "report":
        return state, step
    for domain in domains:
        status = outcomes.get(domain)
        if status == "failed":
            return "rework", {"next": "feature-development", "failed_gate": domain}
        if status == "blocked":
            return "incomplete", {"next": "resolve-gaps", "blocked_gate": domain}
        if status != "passed":
            return "awaiting-review", {"next": domain + "-review", "pending_gate": domain}
    return state, step
