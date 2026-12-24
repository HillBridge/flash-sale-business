"""Check an explicit handoff. This helper never runs project code or modifies files."""
import json
import sys


SINGLE = {"analysis": "answer", "design": "design-review", "plan": "plan",
          "review": "code-review", "verify": "test-verification"}


DOMAINS = ("architecture", "financial", "release")
READ_ONLY = {name: name + "-review" for name in DOMAINS}
READ_ONLY.update(resume="project-resume", knowledge="knowledge-capture", evaluate="skill-evaluation")


READ_ONLY["cross-review"] = "multi-agent-review"


def reviews(names):
    if (not isinstance(names, list) or any(n not in DOMAINS for n in names)
            or len(names) != len(set(names))):
        raise ValueError("reviews 需要不重复的 architecture、financial 或 release")
    return [name for name in DOMAINS if name in names]


def decide(state):
    mode = state["mode"]
    cross = state.get("cross_review", False)
    if type(cross) is not bool:
        raise ValueError("cross_review 必须为布尔值")
    if cross and mode == "review":
        mode = "cross-review"
    if mode in SINGLE:
        return {"next": SINGLE[mode], "scope": "single"}
    if mode in READ_ONLY:
        return {"next": READ_ONLY[mode], "scope": "read-only"}
    if mode not in ("auto", "quick", "standard", "develop", "full", "high-risk"):
        raise ValueError("unknown mode")
    if state.get("needs_design"):
        return {"next": "design-review"}
    if state.get("needs_plan"):
        return {"next": "plan"}
    if mode == "auto":
        mode = {"local": "quick", "standard": "standard", "complex": "full"}[
            state.get("size", "standard")]
    domains = reviews(state.get("reviews", []))
    if (domains or cross) and mode != "high-risk":
        mode = "full"
    if state.get("high_risk", False) is not False or "financial" in domains:
        mode = "high-risk"
    if mode in ("full", "high-risk"):
        result = {"mode": mode, "next": "project-resume" if state.get("has_spec") else "spec-writing"}
        if cross:
            result["cross_review"] = True
        if domains:
            result["reviews"] = domains
        return result
    quick = mode == "quick"
    revision = state.get("revision")
    if not revision:
        return {"next": "direct-edit" if quick else "feature-development"}
    if not isinstance(revision, str) or not revision.strip():
        raise ValueError("invalid revision")
    spec = state.get("spec_version")
    if "spec_version" in state and (not isinstance(spec, str) or not spec.strip()):
        raise ValueError("invalid spec_version")
    if not quick:
        review = state.get("review") or {}
        if review.get("revision") != revision or review.get("spec_version") != spec:
            return {"next": "code-review"}
        status = review.get("status")
        if status == "changes":
            return {"next": "feature-development", "reason": "review"}
        if status != "clean":
            return {"next": "resolve-gaps", "reason": "review"}

    required = state.get("required", [])
    if not isinstance(required, list) or any(
        not isinstance(item, str) or not item.strip() for item in required
    ) or len(set(required)) != len(required):
        raise ValueError("required must contain unique check IDs")
    verify = "direct-check" if quick else "test-verification"
    if not required:
        return {"next": verify, "reason": "define-checks"}
    results = {}
    for run in state.get("runs", []):
        key = run["id"]
        if run.get("revision") != revision or run.get("spec_version") != spec:
            continue
        if key in results:
            raise ValueError("provide only the latest run per check")
        status = run["status"]
        if status == "passed":
            if (not isinstance(run.get("evidence"), str) or not run["evidence"].strip()
                    or type(run.get("exit_code", 0)) is not int or run.get("exit_code", 0) != 0):
                status = "partial"
        results[key] = status

    failures = [k for k in results if results[k] == "failed"]
    if failures:
        return {"next": "feature-development", "reason": "diagnose", "failed": failures}
    missing = [k for k in required if k not in results]
    if missing:
        return {"next": verify, "missing": missing}
    gaps = [k for k in required if results[k] != "passed"]
    if gaps:
        return {"next": "resolve-gaps", "incomplete": gaps}
    return {"next": "report", "revision": revision, "verified": required}


if __name__ == "__main__":
    try:
        print(json.dumps(decide(json.load(sys.stdin)), ensure_ascii=False))
    except (ValueError, KeyError, TypeError, AttributeError) as exc:
        sys.exit(f"Invalid handoff: {exc}")
