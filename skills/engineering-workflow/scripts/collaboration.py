"""Plan one wave and validate independent opinions. Never dispatch agents or run project code."""
from pathlib import Path
import re
import unicodedata


ROLES = ("behavior", "risk")


def identity(value):
    # Use a stable participant ID from the host, not a role title or display name.
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9_./:-]{1,160}", value):
        raise ValueError("参与者需提供稳定标识")
    return value.casefold()


def authors(values):
    if not isinstance(values, list) or not values or len({identity(a) for a in values}) != len(values):
        raise ValueError("需要全部实际实现者的唯一标识列表")
    return values


def collect(context, rows):
    """One result per role. Only missing evidence can be supplemented in the same round."""
    if not isinstance(rows, list):
        raise ValueError("评审记录必须为列表")
    for field in ("task", "revision", "round"):
        if not isinstance(context[field], str) or not context[field].strip():
            raise ValueError("缺少任务、版本或轮次")
    used = {identity(a): "writer" for a in authors(context["authors"])}
    verdicts = {}
    for row in rows:
        if any(row[key] != context[key] for key in ("task", "revision", "round")):
            raise ValueError("评审必须对应同一任务、版本及轮次")
        role, who = row["role"], identity(row["reviewer"])
        if role not in ROLES or used.get(who, role) != role:
            raise ValueError("两个评审角色需分别由未参与实现的不同评审者承担")
        if role in verdicts and verdicts[role] != "blocked":
            raise ValueError("同轮已提交结论，不能覆盖或重复投票")
        if (row["status"] not in ("clean", "changes", "blocked")
                or not isinstance(row["evidence"], str) or not row["evidence"].strip()
                or len(row["evidence"]) > 1500):
            raise ValueError("需要明确结论及非空脱敏证据")
        used[who] = role
        verdicts[role] = row["status"]
    missing = [r for r in ROLES if r not in verdicts]
    status = ("changes" if "changes" in verdicts.values() else "pending" if missing
              else "blocked" if "blocked" in verdicts.values() else "clean")
    return {"status": status, "pending_roles": missing, "verdicts": verdicts,
            "excluded": sorted(used)}


def file_keys(names):
    # Conservative for case-insensitive and Unicode-normalizing volumes, including hard links.
    keys = set()
    for name in names:
        keys.add(unicodedata.normalize("NFC", name).casefold())
        path = Path(name)
        if path.exists():
            stat = path.stat()
            keys.add((stat.st_dev, stat.st_ino))
    return keys


def dispatch(state, tasks, limit, include_work):
    if limit < 1:
        raise ValueError("可用名额必须大于零")
    jobs, held = [], []
    scopes, reading, writing = {}, set(), set()
    for task in state["tasks"]:  # snapshot orders dependencies first
        key = task["id"]
        scope = file_keys(task["files"])
        for dep in tasks[key]["depends"]:
            scope.update(scopes[dep])
        scopes[key] = scope
        if task.get("active_work"):
            reading.update(scope)
            writing.update(file_keys(task["files"]))

    # Review already frozen work first. Never pass another reviewer's opinion to a fresh reader.
    for task in state["tasks"]:
        key = task["id"]
        if not tasks[key].get("cross_review"):
            continue
        if task["state"] != "awaiting-peer":
            continue
        for role in task["pending_roles"]:
            if len(jobs) >= limit or scopes[key] & writing:
                held.append({"task": key, "role": role, "reason": "capacity" if len(jobs) >= limit else "overlap"})
                continue
            jobs.append({"task": key, "role": role, "round": task["round"], "revision": task["revision"],
                         "exclude": task["excluded"], "reqs": task["reqs"], "files": task["files"],
                         "criteria": tasks[key]["checks"], "write_files": []})
            reading.update(scopes[key])
    if include_work:
        by_id = {t["id"]: t for t in state["tasks"]}
        for key, definition in tasks.items():  # Use the declared order to break ties among ready tasks.
            task = by_id[key]
            if not definition.get("cross_review") or task["state"] not in ("pending", "rework"):
                continue
            if task.get("peer_status") == "changes" and task["pending_roles"]:
                held.append({"task": key, "role": "implement", "reason": "check-outstanding-review"})
                continue
            writes = file_keys(task["files"])
            if len(jobs) >= limit or scopes[key] & writing or writes & reading:
                held.append({"task": key, "role": "implement", "reason": "capacity" if len(jobs) >= limit else "overlap"})
                continue
            jobs.append({"task": key, "role": "implement", "revision": task["revision"],
                         "reqs": task["reqs"], "criteria": tasks[key]["checks"],
                         "write_files": task["files"]})
            reading.update(scopes[key])
            writing.update(writes)
    return {"feature": state["feature"], "jobs": jobs, "deferred": held}
