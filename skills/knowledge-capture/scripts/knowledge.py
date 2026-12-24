"""Store scoped, evidence-backed decisions next to the relevant project spec."""
import argparse
from datetime import datetime, timezone
import fcntl
import json
import os
from pathlib import Path
import re
import sys
import tempfile

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "engineering-workflow/scripts"))
import sdd

BOOK = "knowledge.jsonl"
REQUIRED = {"id", "revision", "check", "scope", "decision", "reason", "limit"}
# A backstop for common accidental pastes. Human redaction is still required.
PRIVATE = re.compile(r"(?i)(?:\b(?:authorization|cookie|password|pwd|token|access_token|secret|api[_-]?key|cpf|cnpj|pix[_ -]?key)\b[\"']?\s*[:=]|"
                     r"\bbearer\s+\S+|-----BEGIN [^-\n]*PRIVATE KEY|[\w.+-]+@[\w.-]+\.\w+|"
                     r"(?<!\d)(?:\d[./ -]?){10,}\d(?!\d)|https?://)")


def validate(item, known):
    sdd.ensure(isinstance(item, dict) and REQUIRED <= item.keys() <= REQUIRED | {"supersedes"},
               "需要 id、revision、check、scope、decision、reason、limit，可选 supersedes")
    sdd.ensure(all(sdd.text(v) and len(v) <= 500 and "\n" not in v for v in item.values()),
               "每项应为至多 500 字的单行摘要")
    sdd.ensure(re.fullmatch(sdd.SLUG, item["id"]) and item["id"] not in known, "编号无效或已使用")
    sdd.ensure(re.fullmatch(r"[0-9a-f]{24}", item["revision"]), "版本不合法")
    sdd.ensure(not any(PRIVATE.search(v) for k, v in item.items() if k != "revision"),
               "请脱敏，只保留决策和适用边界")
    if "supersedes" in item:
        previous = item["supersedes"]
        sdd.ensure(previous in known and all(r.get("supersedes") != previous for r in known.values()),
                   "只能替代本需求下尚未被替代的历史记录")


def read(book):
    sdd.ensure(not book.is_symlink(), "拒绝读取符号链接")
    if not book.exists():
        return "", {}
    sdd.ensure(book.is_file(), "经验记录应为常规文件")
    content = book.read_text(encoding="utf-8")
    records = {}
    for line in content.splitlines():
        row = json.loads(line, object_pairs_hook=sdd.unique)
        sdd.ensure(re.fullmatch(r"TASK-[0-9]{3,}", row["task"]) and sdd.text(row["time"]), "记录损坏")
        validate({k: v for k, v in row.items() if k not in ("task", "time")}, records)
        records[row["id"]] = row
    return content, records


def supported(row, tasks):
    task = tasks.get(row["task"])
    return (task and task["state"] == "verified" and row["revision"] == task["revision"]
            and task["results"].get(row["check"]) == "passed")


def tasks_for(folder):
    return {t["id"]: t for t in sdd.snapshot(folder)[0]["tasks"]}


def list_records(slug):
    sdd.ensure(not sdd.SPECS.is_symlink(), "请核对项目根目录")
    folders = [sdd.feature_dir(slug)] if slug else [
        sdd.feature_dir(p.name) for p in sorted(sdd.SPECS.glob("*"))
        if re.fullmatch(sdd.SLUG, p.name) and (p / BOOK).is_file()]
    rows = []
    for folder in folders:
        sdd.ensure(folder.is_dir(), "需求目录不存在")
        _, records = read(folder / BOOK)
        if not records:
            continue
        tasks = tasks_for(folder)
        superseded = {r.get("supersedes") for r in records.values()}
        for key, row in records.items():
            status = ("superseded" if key in superseded else
                      "current" if supported(row, tasks) else "stale")
            rows.append(dict(row, feature=folder.name, status=status))
    return rows


def record(folder, key, item):
    book = folder / BOOK
    directory = os.open(folder, os.O_RDONLY)
    try:
        fcntl.flock(directory, fcntl.LOCK_EX)
        content, records = read(book)
        validate(item, records)
        row = dict(item, task=key, time=datetime.now(timezone.utc).isoformat(timespec="seconds"))
        sdd.ensure(supported(row, tasks_for(folder)), "只可引用本项目已验收版本和已通过检查")
        line = json.dumps(row, ensure_ascii=False, separators=(",", ":"))
        with tempfile.NamedTemporaryFile(dir=folder, mode="w", encoding="utf-8", delete=False) as tmp:
            path = Path(tmp.name)
            tmp.write(content + ("\n" if content and not content.endswith("\n") else "") + line + "\n")
        try:
            sdd.ensure(read(book)[0] == content, "记录已变化，请重新核对")
            path.replace(book)
        finally:
            path.unlink(missing_ok=True)
        return {"feature": folder.name, "saved": row["id"], "path": str(book)}
    finally:
        os.close(directory)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    show = actions.add_parser("list")
    show.add_argument("slug", nargs="?")
    save = actions.add_parser("record")
    save.add_argument("slug")
    save.add_argument("task")
    args = parser.parse_args()
    if args.action == "list":
        return list_records(args.slug)
    return record(sdd.feature_dir(args.slug), args.task, json.load(sys.stdin, object_pairs_hook=sdd.unique))


if __name__ == "__main__":
    try:
        print(json.dumps(main(), ensure_ascii=False, indent=2))
    except (OSError, ValueError, KeyError, TypeError, AttributeError, IndexError) as exc:
        sys.exit(f"项目经验检查未通过。{exc}")
