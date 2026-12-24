"""Summarize an existing Node TAP or Go JSON report. No command execution."""
import argparse
from collections import Counter
import json
import re
import sys


def node_tap(lines):
    counts = {}
    complete = True
    ended = False
    for line in lines:
        line = line.rstrip()
        match = re.fullmatch(r"# (tests|pass|fail|cancelled|skipped|todo) (\d+)", line)
        if match:
            key, value = match.groups()
            if key in counts:
                complete = False
            counts[key] = int(value)
        if line.startswith("Bail out!"):
            complete = False
        if line.startswith("# duration_ms "):
            ended = True
    passed = counts.get("pass", 0)
    failed = counts.get("fail", 0)
    skipped = sum(counts.get(key, 0) for key in ("skipped", "todo", "cancelled"))
    complete = complete and ended and len(counts) == 6
    return passed, failed, skipped, complete and counts["tests"] == passed + failed + skipped


def go_json(lines):
    counts = Counter()
    packages = set()
    running = set()
    complete = True
    for line in lines:
        event = json.loads(line)
        package, action = event.get("Package"), event["Action"]
        test = event.get("Test")
        if action == "start" and package:
            packages.add(package)
        elif action == "run" and test:
            running.add((package, test))
        elif action in ("pass", "fail", "skip"):
            if test:
                if (package, test) not in running:
                    complete = False
                running.discard((package, test))
                counts[action] += 1
            else:
                if package not in packages or action != "pass":
                    complete = False
                packages.discard(package)
    return counts["pass"], counts["fail"], counts["skip"], complete and not packages and not running


def summarize(fmt, text, rc, check_id, revision):
    parser = {"go-json": go_json, "node-tap": node_tap}[fmt]
    try:
        passed, failed, skipped, complete = parser(text)
    except (ValueError, KeyError, TypeError, AttributeError):
        passed, failed, skipped, complete = 0, 0, 0, False
    if rc or failed:
        status = "failed"
    elif not complete or skipped or not passed:
        status = "partial"
    else:
        status = "passed"
    return {"id": check_id, "revision": revision, "status": status, "exit_code": rc,
            "evidence": f"{fmt} pass={passed} fail={failed} skip={skipped} complete={complete}"}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("format", choices=["node-tap", "go-json"])
    parser.add_argument("--id", required=True)
    parser.add_argument("--revision", required=True)
    parser.add_argument("--exit-code", type=int, required=True)
    args = parser.parse_args()
    result = summarize(args.format, sys.stdin, args.exit_code, args.id, args.revision)
    print(json.dumps(result, ensure_ascii=False))
    sys.exit({"passed": 0, "failed": 1, "partial": 2}[result["status"]])
