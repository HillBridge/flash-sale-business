"""Local SDD records. Run from the project root. Never execute content from a spec."""
import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import tempfile

sys.dont_write_bytecode = True
import collaboration
from next_step import decide, reviews
from gates import ITEMS, advance, assess


TEMPLATES = Path(__file__).resolve().parents[2] / "spec-writing" / "assets"
SPECS = Path("specs")
DOCS = ("spec.md", "plan.md", "tasks.md")
LOG = "verification.md"
SLUG = r"[a-z0-9][a-z0-9-]{0,79}"
CHECKPOINTS = {"working", "blocked", "implemented"}


def ensure(condition, message):
    if not condition:
        raise ValueError(message)


def unique(pairs):
    data = dict(pairs)
    ensure(len(data) == len(pairs), "JSON 有重复字段")
    return data


def digest(value):
    raw = json.dumps(value, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    return hashlib.sha256(raw.encode()).hexdigest()[:24]


def text(value):
    return isinstance(value, str) and bool(value.strip())


def feature_dir(slug):
    ensure(not SPECS.is_symlink(), "specs 不能指向其他目录")
    ensure(slug and re.fullmatch(SLUG, slug), "请用小写字母、数字和短横线标识需求")
    folder = SPECS / slug
    ensure(not folder.is_symlink(), "拒绝通过符号链接读写规格")
    return folder


def render(events):
    lines = ["# 验收历史", "", "按写入顺序保留记录。当前有效状态由 resume 核对工作区后给出。", "",
             "| 时间（UTC） | 任务 | 动作 | 结果 | 证据或下一步 |",
             "| --- | --- | --- | --- | --- |"]
    for event in events:
        action = event.get("id", event["kind"])
        if event["kind"] == "peer":
            action = f'{event["role"]} · {event["reviewer"]}'
        cells = (event["time"], event["task"], action,
                 event.get("status", event["kind"]), event["evidence"])
        row = [s.replace("|", r"\|").replace("<", "&lt;").replace("\n", " ") for s in cells]
        lines.append("| " + " | ".join(row) + " |")
    lines.extend(["", "<details><summary>版本及检查记录</summary>", "", "```jsonl"])
    lines.extend(json.dumps(e, ensure_ascii=False, separators=(",", ":")) for e in events)
    return "\n".join(lines + ["```", "", "</details>", ""])


def init(folder, mode):
    ensure(not folder.exists(), "已有同名规格，使用 resume，不覆盖")
    SPECS.mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(dir=SPECS) as tmp:
        staging = Path(tmp) / folder.name
        staging.mkdir()
        for name in DOCS:
            content = (TEMPLATES / name).read_text(encoding="utf-8")
            if name == "tasks.md":
                content = content.replace('"mode": "full"', f'"mode": "{mode}"')
            (staging / name).write_text(content, encoding="utf-8")
        (staging / LOG).write_text(render([]), encoding="utf-8")
        staging.rename(folder)
    return {"draft": str(folder), "next": "spec-writing"}


def fenced(content, language):
    blocks = re.findall(r"^```" + language + r"\n(.*?)^```[ \t]*$", content, re.M | re.S)
    ensure(len(blocks) == 1, f"需要唯一的 {language} 代码块")
    return blocks[0]


def read_docs(folder):
    values = []
    for name in (*DOCS, LOG):
        path = folder / name
        ensure(path.is_file() and not path.is_symlink(), f"缺少常规文件 {path}")
        values.append(path.read_text(encoding="utf-8"))
    spec, plan, tasks_md, log = values
    ensure(all(s.strip() and "{{" not in s for s in values[:3]), "规格草稿尚未填完")
    parts = re.split(r"^## (REQ-[0-9]{3,})[ \t]+", spec, flags=re.M)
    reqs = unique(list(zip(parts[1::2], parts[2::2])))
    ensure(reqs and all("\n" in v.strip() for v in reqs.values()), "每项需求需要标题和可验收的行为")
    data = json.loads(fenced(tasks_md, "json"), object_pairs_hook=unique)
    ensure(set(data) <= {"mode", "tasks", "retired"} and data["mode"] in ("full", "high-risk"), "任务模式无效")
    ensure(isinstance(data["tasks"], list) and data["tasks"], "任务清单为空")
    tasks = unique([(t["id"], t) for t in data["tasks"]])
    covered = set()
    for key, task in tasks.items():
        ensure(re.fullmatch(r"TASK-[0-9]{3,}", key) and text(task["title"]), f"任务编号或名称无效 {key}")
        for field in ("reqs", "depends", "files"):
            items = task[field]
            ensure(isinstance(items, list) and all(map(text, items)) and len(set(items)) == len(items),
                   f"{key} 的 {field} 需要唯一的字符串列表")
        ensure(task["files"] and task["reqs"] and set(task["reqs"]) <= reqs.keys(),
               f"{key} 缺失文件或引用了未知需求")
        ensure(set(task["depends"]) <= tasks.keys(), f"{key} 引用了未知前置任务")
        ensure(type(task.get("cross_review", False)) is bool, "cross_review 必须为布尔值")
        domains = reviews(task.get("reviews", []))
        ensure("financial" not in domains or data["mode"] == "high-risk",
               "资金专项需要 high-risk 及异常用例")
        checks = task["checks"]
        ensure(isinstance(checks, dict) and checks and all(
            re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.-]*", k) and text(v) for k, v in checks.items()
        ), f"{key} 需要用例标识和通过判据")
        if data["mode"] == "high-risk":
            ensure(len(checks) >= 2 and "failure" in checks and "## 回退" in plan,
                   f"{key} 高风险模式需要正常用例、failure 异常用例和回退方案")
        covered.update(task["reqs"])
    ensure(covered == reqs.keys(), f"缺少任务的需求 {sorted(reqs.keys() - covered)}")
    events = [json.loads(line, object_pairs_hook=unique) for line in fenced(log, "jsonl").splitlines()]
    ensure(render(events) == log, "验收记录与明细不符，请检查冲突或手工改动")
    previous = {e["task"] for e in events}
    previous.update(key for e in events for key in e.get("inputs", {}) if key.startswith("REQ-"))
    retired = data.get("retired", {})
    removed = previous - tasks.keys() - reqs.keys()
    ensure(isinstance(retired, dict) and all(text(reason) for reason in retired.values())
           and not retired.keys() & (reqs.keys() | tasks.keys()), "retired 应注明已移除编号和原因")
    ensure(removed <= retired.keys(), f"移除已有任务或需求需在 retired 说明原因 {sorted(removed - retired.keys())}")
    return parts[0], reqs, plan, data["mode"], tasks, events, log


def file_version(name):
    path = Path(name)
    ensure(not path.is_absolute() and path.parts and ".." not in path.parts
           and path.parts[0] not in (".git", "specs") and path.as_posix() == name,
           f"需要项目内的相对文件路径 {name}")
    ensure(not any(p.is_symlink() for p in [*reversed(path.parents), path]), f"不跟随链接 {name}")
    if not path.exists():
        return None
    ensure(path.is_file(), f"请逐项列出具体文件 {name}")
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(131072), b""):
            h.update(chunk)
    return h.hexdigest()[:24]


def validate_event(e, task):
    kind = e["kind"]
    ensure(text(e["evidence"]) and len(e["evidence"]) <= 1500 and text(e["revision"]),
           "需要当前版本和非空脱敏证据（最多 1500 字）")
    if kind == "peer":
        ensure(task.get("cross_review"), "未声明交叉评审")
    elif kind == "review":
        ensure(not task.get("cross_review"), "不能用普通复核替代独立评审")
        ensure(e["status"] in ("clean", "changes", "blocked"), "评审结果无效")
    elif kind == "gate":
        ensure(e["id"] in task.get("reviews", []), "专项未列入当前任务")
        ensure(assess(e["id"], e["items"])["status"] == e["status"], "专项结论与逐项证据不符")
    elif kind == "check":
        ensure(e["id"] in task["checks"], "检查未列入当前任务")
        ensure(e["status"] in ("passed", "failed", "partial", "blocked"), "验收结果无效")
        if e["status"] == "passed":
            ensure(type(e.get("exit_code")) is int and e["exit_code"] == 0,
                   "通过必须附带成功退出码，缺少实测证据时记录 partial")
    else:
        ensure(kind in CHECKPOINTS, "未知记录类型")


def task_status(task, inputs, events):
    key = task["id"]
    revision = digest(inputs)
    info = {"id": key, "title": task["title"], "revision": revision, "reqs": task["reqs"],
            "files": task["files"], "checks": list(task["checks"])}
    domains = reviews(task.get("reviews", []))
    if domains:
        info["reviews"] = domains
    history = [e for e in events if e["task"] == key]
    if not history:
        return dict(info, state="pending", next="feature-development")
    info["last_note"] = history[-1]["evidence"]
    ensure(history[0]["kind"] in CHECKPOINTS, f"{key} 缺少任务基准")
    start = max(i for i, e in enumerate(history) if e["kind"] in CHECKPOINTS)
    checkpoint = history[start]
    if checkpoint["kind"] == "working":
        info["active_work"] = True
    previous = checkpoint["inputs"]
    ensure(digest(previous) == checkpoint["revision"], f"{key} 的基准记录损坏")
    if previous != inputs:
        changes = sorted((previous.keys() ^ inputs.keys()) |
                         {k for k in previous.keys() & inputs.keys() if previous[k] != inputs[k]})
        return dict(info, state="stale", changed=changes, next="feature-development")
    if checkpoint["kind"] != "implemented":
        return dict(info, state=checkpoint["kind"],
                    next="resolve-gaps" if checkpoint["kind"] == "blocked" else "feature-development")
    cross = task.get("cross_review")
    peers = []
    if cross:
        context = {"task": key, "revision": revision, "authors": checkpoint["authors"],
                   "round": digest([key, revision, start, checkpoint["time"], checkpoint["authors"]])}
        info["round"] = context["round"]
        pair = collaboration.collect(context, peers)
    review, runs, outcomes = {}, {}, {}
    for event in history[start + 1:]:
        validate_event(event, task)
        ensure(event["revision"] == revision, f"{key} 有跨版本记录")
        if event["kind"] == "peer":
            peers.append(event)
            pair = collaboration.collect(context, peers)
            review = {"revision": revision, "status": pair["status"]}
        elif event["kind"] == "review":
            review, runs, outcomes = event, {}, {}
        elif event["kind"] == "gate":
            ensure(review.get("status") == "clean" and runs.keys() == task["checks"].keys()
                   and all(r["status"] == "passed" for r in runs.values()), "专项前需通过全部检查")
            pending = next((d for d in domains if outcomes.get(d) != "passed"), None)
            ensure(event["id"] == pending and outcomes.get(pending) != "failed", "专项顺序或状态错误")
            outcomes[pending] = event["status"]
        else:
            ensure(review.get("status") == "clean", "需要同版复核结果")
            ensure("failed" not in outcomes.values(), "专项发现缺陷，修复后须重新交接实现")
            outcomes.clear()  # A new run supersedes the previous specialist evidence.
            runs[event["id"]] = event
    if cross:
        info.update(peer_status=pair["status"], pending_roles=pair["pending_roles"],
                    verdicts=pair["verdicts"], excluded=pair["excluded"])
        if pair["status"] == "pending":
            return dict(info, state="awaiting-peer", next="multi-agent-review")
    step = decide({"mode": "develop", "revision": revision, "required": info["checks"],
                   "review": review, "runs": list(runs.values())})
    stage = {"code-review": "implemented", "test-verification": "reviewed", "report": "verified",
             "resolve-gaps": "incomplete", "feature-development": "rework"}[step["next"]]
    if domains:
        info["gates"] = outcomes
        stage, step = advance(domains, outcomes, stage, step)
    return dict(info, state=stage, review=review.get("status"),
                results={k: v["status"] for k, v in runs.items()}, **step)


def snapshot(folder):
    header, reqs, plan, mode, tasks, events, log = read_docs(folder)
    versions, inputs, states = {}, {}, {}
    common = {"workspace": digest(str(folder.resolve())), "spec": digest(header),
              "plan": digest(plan), "mode": mode}
    for task in tasks.values():
        for name in task["files"]:
            if name not in versions:
                versions[name] = file_version(name)
    ancestors = {}
    pending = list(tasks)
    while pending:
        ready = [k for k in pending if set(tasks[k]["depends"]) <= states.keys()]
        ensure(ready, f"任务依赖循环 {pending}")
        for key in ready:
            task = tasks[key]
            basis = dict(common, task=digest(task))
            basis.update({r: digest(reqs[r]) for r in task["reqs"]})
            basis.update({"file:" + path: versions[path] for path in task["files"]})
            basis.update({dep: states[dep]["revision"] for dep in task["depends"]})
            ancestors[key] = set(task["depends"])
            for dep in task["depends"]:
                ancestors[key].update(ancestors[dep])
            domains = task.get("reviews", [])
            if domains:
                basis["policies"] = digest({d: ITEMS[d] for d in domains})
            if "release" in domains:
                ensure(ancestors[key] == tasks.keys() - {key}, "发布评审应放在依赖全部其他任务的最终批次")
                basis["release_evidence"] = digest([e for e in events if e["task"] in ancestors[key]])
            inputs[key] = basis
            status = task_status(task, basis, events)
            waiting = [d for d in task["depends"] if states[d]["state"] != "verified"]
            if waiting:
                status.update(state="waiting", depends_on=waiting, next="wait")
            states[key] = status
            pending.remove(key)
    todo = [s for s in states.values() if s["state"] != "verified"]
    active = next((s for s in todo if s["next"] not in ("wait", "resolve-gaps")), None)
    result = {"feature": folder.name, "mode": mode, "tasks": list(states.values()),
              "next": active["next"] if active else "resolve-gaps" if todo else "report",
              "next_task": active["id"] if active else None,
              "coverage": {req: [s["id"] for s in states.values() if req in s["reqs"]] for req in reqs},
              "historical_only": sorted({e["task"] for e in events} - tasks.keys())}
    return result, tasks, inputs, events, log


def record(folder, key, data):
    import fcntl
    # Serialize writers without creating a persistent lockfile in the project.
    directory = os.open(folder, os.O_RDONLY)
    try:
        fcntl.flock(directory, fcntl.LOCK_EX)
        result, tasks, inputs, events, log = snapshot(folder)
        status = next((s for s in result["tasks"] if s["id"] == key), None)
        ensure(status and status["state"] != "waiting", "任务不存在或前置任务尚未通过")
        ensure(data["revision"] == status["revision"], "工作区或规格已变化，拒收过期记录")
        event = {k: data[k] for k in ("revision", "evidence")}
        event.update(kind=data.get("kind", "check"), task=key,
                     time=datetime.now(timezone.utc).isoformat(timespec="seconds"))
        if event["kind"] in CHECKPOINTS:
            if event["kind"] == "implemented":
                ensure(None not in inputs[key].values(), "缺少任务声明的实现或测试文件")
                if tasks[key].get("cross_review"):
                    event["authors"] = collaboration.authors(data["authors"])
                else:
                    ensure("authors" not in data, "请先声明 cross_review 再记录协作实现")
            event["inputs"] = inputs[key]
        elif event["kind"] == "peer":
            ensure(data["task"] == key and status.get("round") and data["round"] == status["round"],
                   "评审任务或轮次不符，请重新读取当前交接")
            event.update({k: data[k] for k in ("round", "role", "reviewer", "status")})
        elif event["kind"] == "review":
            ensure(status["state"] == "implemented" or status.get("review") == "blocked",
                   "先核对实现并记录 implemented")
            event["status"] = data["status"]
        elif event["kind"] == "gate":
            domain = data["id"]
            ensure(domain and domain in (status.get("pending_gate"), status.get("blocked_gate")),
                   "先通过当版必测项，再按顺序完成待评专项")
            conclusion = assess(domain, data["items"])["status"]
            ensure(data.get("status", conclusion) == conclusion, "专项结论与证据不符")
            event.update(id=domain, status=conclusion, items=data["items"])
        elif event["kind"] == "check":
            ensure(not status.get("failed_gate"), "专项失败需重新交接实现")
            ensure(status.get("review") == "clean", "先完成当前版本的代码复核")
            event.update(id=data["id"], status=data["status"], exit_code=data.get("exit_code"))
        validate_event(event, tasks[key])
        if event["kind"] == "peer":
            # Reject duplicates, self-review and stale handoffs before any write.
            task_status(tasks[key], inputs[key], events + [event])
        path = folder / LOG
        updated = render(events + [event])
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=folder, delete=False) as f:
            tmp = Path(f.name)
            f.write(updated)
        try:
            ensure(path.read_text(encoding="utf-8") == log, "验收历史已变化，重新读取后再写入")
            tmp.replace(path)
        finally:
            tmp.unlink(missing_ok=True)
        return snapshot(folder)[0]
    finally:
        os.close(directory)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    create = actions.add_parser("init")
    create.add_argument("slug")
    create.add_argument("--mode", choices=["full", "high-risk"], default="full")
    resume = actions.add_parser("resume")
    resume.add_argument("slug", nargs="?")
    review = actions.add_parser("assess", help="只读汇总单次专项结论，从标准输入读取各项证据")
    review.add_argument("domain", choices=list(ITEMS))
    batch = actions.add_parser("dispatch", help="只读生成一批候选分工，不启动 Agent")
    batch.add_argument("slug")
    batch.add_argument("--limit", type=int, default=2)
    batch.add_argument("--include-work", action="store_true", help="列出可实施任务，不授予写权限")
    actions.add_parser("cross-check", help="只读校验一对评审意见，无需建立规格")
    save = actions.add_parser("record")
    save.add_argument("slug")
    save.add_argument("task")
    args = parser.parse_args()
    if args.action == "dispatch":
        state, tasks, *_ = snapshot(feature_dir(args.slug))
        return collaboration.dispatch(state, tasks, args.limit, args.include_work)
    if args.action == "cross-check":
        data = json.load(sys.stdin, object_pairs_hook=unique)
        return collaboration.collect(data, data["reviews"])
    if args.action == "assess":
        return assess(args.domain, json.load(sys.stdin, object_pairs_hook=unique))
    if args.action == "init":
        return init(feature_dir(args.slug), args.mode)
    if args.action == "record":
        return record(feature_dir(args.slug), args.task, json.load(sys.stdin, object_pairs_hook=unique))
    if not args.slug:
        ensure(not SPECS.is_symlink(), "请核对项目根目录")
        names = sorted(p.name for p in SPECS.glob("*") if not p.is_symlink() and p.is_dir()
                       and re.fullmatch(SLUG, p.name))
        if len(names) != 1:
            return {"features": names, "next": "select-feature" if names else "inspect-existing-plan"}
        args.slug = names[0]
    return snapshot(feature_dir(args.slug))[0]


if __name__ == "__main__":
    try:
        result = main()
        print(json.dumps(result, ensure_ascii=False, indent=2))
        if result.get("status") in ("failed", "changes"):
            sys.exit(1)
        if result.get("status") in ("pending", "blocked"):
            sys.exit(2)
    except (OSError, ValueError, KeyError, TypeError, AttributeError, IndexError) as exc:
        sys.exit(f"SDD 检查未通过。{exc}")
