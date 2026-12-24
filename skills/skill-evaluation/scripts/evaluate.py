"""Read local SDD evidence or compare paired measurements, without running project code."""
import argparse
from collections import Counter, defaultdict
import json
import math
from pathlib import Path
import re
from statistics import mean
import sys

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "engineering-workflow/scripts"))
import sdd

METRICS = ("minutes", "tokens", "interventions", "regressions")
INVALID = (OSError, ValueError, KeyError, TypeError, AttributeError, IndexError)


def ratio(count, total):
    return {"count": count, "total": total, "rate": round(count / total, 4) if total else None}


def summarize(folder):
    state, tasks, _, events, _ = sdd.snapshot(folder)
    verified = {t["id"] for t in state["tasks"] if t["state"] == "verified"}
    coverage = state["coverage"]
    complete = sum(set(keys) <= verified for keys in coverage.values())
    # Keep the first review and adverse history even after a successful repair.
    first, rework, observed = {}, set(), set()
    opinions = defaultdict(dict)
    for e in events:
        key = e["task"]
        if key not in tasks or e["kind"] not in ("review", "peer", "check", "gate"):
            continue
        if e["kind"] == "peer":
            pair = opinions[key, e["round"]]
            pair[e["role"]] = e["status"]
            if "changes" in pair.values():
                first.setdefault(key, "changes")
            elif set(pair) == set(sdd.collaboration.ROLES):
                first.setdefault(key, "blocked" if "blocked" in pair.values() else "clean")
            else:
                continue  # A single clean opinion is not a completed review.
        observed.add(key)
        if e["kind"] == "review":
            first.setdefault(key, e["status"])
        if e["status"] in ("failed", "changes"):
            rework.add(key)
    gates = defaultdict(Counter)
    peer_states = Counter()
    for task in state["tasks"]:
        if tasks[task["id"]].get("cross_review"):
            current = task["state"]
            peer_states[current if current in ("stale", "waiting") else task.get("peer_status", "pending")] += 1
        for domain in task.get("reviews", []):
            status = task.get("gates", {}).get(domain, "pending")
            if task["state"] in ("waiting", "stale"):
                status = task["state"]
            gates[domain][status] += 1
    return {
        "feature": folder.name, "mode": state["mode"],
        "verified_tasks": ratio(len(verified), len(tasks)),
        "verified_requirements": ratio(complete, len(coverage)),
        "states": Counter(t["state"] for t in state["tasks"]),
        "first_review_clean": ratio(sum(v == "clean" for v in first.values()), len(first)),
        "rework": ratio(len(rework), len(observed)),
        "gates": dict(gates), "peer_reviews": peer_states,
        "attention": [{"task": t["id"], "state": t["state"], "next": t["next"]}
                      for t in state["tasks"] if t["id"] not in verified]
    }


def report(slug):
    sdd.ensure(not sdd.SPECS.is_symlink(), "请核对项目根目录")
    if slug:
        return {"features": [summarize(sdd.feature_dir(slug))], "unavailable": []}
    results, unavailable = [], []
    for folder in sorted(sdd.SPECS.glob("*")):
        if not re.fullmatch(sdd.SLUG, folder.name) or not folder.is_dir():
            continue
        try:
            results.append(summarize(sdd.feature_dir(folder.name)))
        except INVALID:
            # Mark excluded drafts or damaged logs instead of printing their contents.
            unavailable.append(folder.name)
    return {"features": results, "unavailable": unavailable}


def compare(rows):
    sdd.ensure(isinstance(rows, list) and rows, "至少需要一组同任务对照")
    seen = set()
    pairs = {name: [] for name in METRICS}
    for row in rows:
        sdd.ensure(isinstance(row, dict) and set(row) == {"case", "baseline", "candidate"},
                   "每组需有 case、baseline、candidate")
        case = row["case"]
        sdd.ensure(sdd.text(case) and case.strip() not in seen, "用例编号为空或重复")
        seen.add(case.strip())
        old, new = row["baseline"], row["candidate"]
        for side in (old, new):
            sdd.ensure(isinstance(side, dict) and side.keys() <= pairs.keys(), "存在未知指标")
            for name, value in side.items():
                sdd.ensure((type(value) is int or (name == "minutes" and type(value) is float))
                           and 0 <= value <= sys.maxsize and math.isfinite(value), "指标必须是有效的非负数")
        common = old.keys() & new.keys()
        sdd.ensure(common, "同一用例至少需要一对同名指标")
        for name in common:
            pairs[name].append((old[name], new[name]))
    result = {}
    for name, values in pairs.items():
        before = mean(x for x, _ in values) if values else None
        after = mean(y for _, y in values) if values else None
        result[name] = {"pairs": len(values), "baseline": before, "candidate": after,
                        "delta": after - before if values else None}
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    actions.add_parser("report").add_argument("slug", nargs="?")
    actions.add_parser("compare")
    args = parser.parse_args()
    if args.action == "report":
        return report(args.slug)
    return compare(json.load(sys.stdin, object_pairs_hook=sdd.unique))


if __name__ == "__main__":
    try:
        print(json.dumps(main(), ensure_ascii=False, indent=2))
    except INVALID as exc:
        sys.exit(f"评估未完成。{exc}")
