#!/usr/bin/env python3
"""Install Codex workflows, or upgrade only unchanged, managed copies."""
import argparse
from contextlib import ExitStack
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading


SOURCE = Path(__file__).resolve().parent
ROOT = Path.home() / ".agents" / "skills"
CODEX = Path(os.environ.get("CODEX_HOME") or Path.home() / ".codex").expanduser()
GUIDE = CODEX / "AGENTS.md"
STATE = CODEX / "engineering-workflow-install.json"
BLOCK = (SOURCE / "global-guidance.md").read_bytes()
EXTRAS = {
    "design-review": (),
    "engineering-workflow": ("references/records.md", "scripts/next_step.py", "scripts/sdd.py",
                             "scripts/gates.py", "scripts/collaboration.py"),
    "multi-agent-review": ("references/protocol.md",),
    "spec-writing": ("assets/spec.md", "assets/plan.md", "assets/tasks.md"),
    "project-resume": (),
    "feature-development": (),
    "code-review": (),
    "test-verification": ("scripts/summarize.py",),
    "architecture-review": (),
    "financial-review": (),
    "release-review": (),
    "knowledge-capture": ("scripts/knowledge.py",),
    "skill-evaluation": ("scripts/evaluate.py",),
}


# The initial installer recorded ownership but no digests. Only these known
# versions may be migrated. Do not infer ownership from folder names alone.
LEGACY = {
    "engineering-workflow": "988d21bbcd30e718ec91775df1a78f17e0403bbced406818751edd2104ff6f1c",
    "feature-development": "9738a0fb86f4a086f2e699c9cfc8f8b55bd634ae4886762b81c63b0bb1ffef72",
    "code-review": "4cafedab5e696a0d16c335c99a9ed85f387fe476bc4af06d567bb111d6fe86d3",
    "test-verification": "bd43bf8431c730991cde6c02698968074edf50e792969f3396a0abe8c0883d9b",
    "design-review": "99feb0fd4cff7cec3986d535b7326c0e6a545be5fa100f3a6a212281041304c5",
}
OLD_GUIDES = {
    "2a3565e0a7fdc82fdc0097c6adc7b07a7aed1fd5017bca1f27509f4a9957f9be",  # first five
    "0ba076ec457cab25fade5dbe6d8604f90d393c685d0bedd6b6194d4bc0dee603",  # seven with SDD
    "eb7a8978ab05722b92d81ec27f8c79925437b5460586c0eab6e1840993fed7f1",  # twelve with specialist reviews
}


def files(name):
    return ("SKILL.md", "agents/openai.yaml", *EXTRAS[name])


def ensure(ok, message):
    if not ok:
        raise RuntimeError(message)


def read(path):
    ensure(not path.is_symlink(), f"保留符号链接，未修改 {path}")
    return path.read_bytes() if path.exists() else b""


def check_copy(name, strict=False):
    dest = ROOT / name
    ensure(dest.is_dir() and not dest.is_symlink(), f"请核对技能目录 {dest}")
    for relative in files(name):
        path = dest / relative
        expected = (SOURCE / name / relative).read_bytes()
        ensure(not path.parent.is_symlink() and path.is_file() and read(path) == expected,
               f"本地内容有差异，保留原文件 {path}")
    if strict:
        allowed = {dest / f for f in files(name)}
        allowed.update(p.parent for p in list(allowed))
        ensure(set(dest.rglob("*")) <= allowed, f"存在额外文件，保留目录 {dest}")


def fingerprint(folder):
    ensure(folder.is_dir() and not folder.is_symlink(), f"保留异常目录 {folder}")
    result = hashlib.sha256()
    for path in sorted(folder.rglob("*")):
        ensure(not path.is_symlink() and (path.is_file() or path.is_dir()), f"保留特殊文件 {path}")
        if path.is_file():
            result.update(str(path.relative_to(folder)).encode() + b"\0" + hashlib.sha256(read(path)).digest())
    return result.hexdigest()


def stage_skill(name, dest):
    for relative in files(name):
        path = dest / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(SOURCE / name / relative, path)


def write_guide(previous, updated):
    with tempfile.NamedTemporaryFile(dir=CODEX, delete=False) as temp:
        temp.write(updated)
    path = Path(temp.name)
    try:
        if GUIDE.exists():
            shutil.copymode(GUIDE, path)
        ensure(read(GUIDE) == previous, "全局配置已发生变化，请检查")
        path.replace(GUIDE)
    finally:
        path.unlink(missing_ok=True)


def install():
    current = read(GUIDE)
    ensure(not read(CODEX / "AGENTS.override.md").strip(), "存在 AGENTS.override.md，需先核对生效规则")
    if STATE.exists():
        check_files()
        print("全局配置已存在，未重复写入")
        return
    ensure(not STATE.is_symlink(), f"请检查 {STATE}")
    ensure(b"<!-- engineering-workflow:" not in current, "已有同名规则，未覆盖")
    add = (b"\n\n" if current else b"") + BLOCK
    ensure(len(current + add) <= 32768, "全局指引过长，未写入")
    created = []
    for name in EXTRAS:
        dest = ROOT / name
        if dest.exists() or dest.is_symlink():
            check_copy(name)
        else:
            created.append(name)
    record = {"created": created, "guide_existed": GUIDE.exists(), "added": add.decode(),
              "hashes": {name: packaged_digest(name) for name in created}}
    CODEX.mkdir(parents=True, exist_ok=True)
    ROOT.mkdir(parents=True, exist_ok=True)
    with ExitStack() as undo:
        with STATE.open("x", encoding="utf-8") as stream:
            undo.callback(STATE.unlink)
            json.dump(record, stream, ensure_ascii=False, indent=2)
        for name in created:
            dest = ROOT / name
            dest.mkdir()
            undo.callback(shutil.rmtree, dest)
            stage_skill(name, dest)
            check_copy(name)
        write_guide(current, current + add)
        undo.pop_all()
    print(f"已新增 {len(created)} 项，复用 {len(EXTRAS) - len(created)} 项。已加入全局研发规则。")


def packaged_digest(name):
    result = hashlib.sha256()
    for relative in sorted(files(name)):
        result.update(relative.encode() + b"\0" + hashlib.sha256(read(SOURCE / name / relative)).digest())
    return result.hexdigest()


def upgrade():
    if not STATE.exists():
        return install()
    ensure(not read(CODEX / "AGENTS.override.md").strip(), "全局指引被覆盖，停止升级")
    raw = read(STATE)
    record = json.loads(raw)
    owned = record["created"]
    ensure(isinstance(owned, list) and len(owned) == len(set(owned))
           and set(owned) <= EXTRAS.keys(), "安装记录无效")
    current = read(GUIDE)
    old = record["added"].encode()
    prefix = b"\n\n" if old.startswith(b"\n\n") else b""
    original = old[len(prefix):]
    ensure((original == BLOCK or hashlib.sha256(original).hexdigest() in OLD_GUIDES)
           and current.count(old) == 1, "全局规则被修改，保留原配置")
    added = prefix + BLOCK
    updated = current.replace(old, added, 1)
    ensure(len(updated) <= 32768, "升级后的全局指引过长")
    previous = record.get("hashes", LEGACY)
    replacements = {}
    for name in EXTRAS:
        dest = ROOT / name
        if name in owned:
            before = fingerprint(dest)
            ensure(before == previous.get(name), f"个人版本有修改，保留 {dest}")
            if before != packaged_digest(name):
                replacements[name] = before
        elif dest.exists() or dest.is_symlink():
            check_copy(name)
        else:
            replacements[name] = None
            owned.append(name)
    if not replacements and updated == current:
        check_files()
        print("全局配置已经是当前版本")
        return
    record.update(added=added.decode(), hashes={k: packaged_digest(k) for k in owned})
    with tempfile.TemporaryDirectory(dir=ROOT) as stage, ExitStack() as undo:
        for name, before in replacements.items():
            dest = ROOT / name
            fresh = Path(stage) / name
            stage_skill(name, fresh)
            if before is not None:
                ensure(fingerprint(dest) == before, f"升级期间文件已被修改 {dest}")
                saved = Path(stage) / (name + ".old")
                dest.rename(saved)
                undo.callback(saved.rename, dest)
            else:
                ensure(not dest.exists() and not dest.is_symlink(), f"目录已存在 {dest}")
            fresh.rename(dest)
            undo.callback(dest.rename, fresh)
        if updated != current:
            write_guide(current, updated)
            undo.callback(write_guide, updated, current)
        check_files()
        ensure(read(STATE) == raw, "安装记录已发生变化")
        with tempfile.NamedTemporaryFile(dir=CODEX, delete=False, mode="w", encoding="utf-8") as tmp:
            json.dump(record, tmp, ensure_ascii=False, indent=2)
        try:
            Path(tmp.name).replace(STATE)
        finally:
            Path(tmp.name).unlink(missing_ok=True)
        undo.pop_all()
    print(f"已升级或新增 {len(replacements)} 项，其他个人设置已保留。")


def check_files():
    ensure(BLOCK in read(GUIDE), "未检测到完整的全局研发规则")
    ensure(not read(CODEX / "AGENTS.override.md").strip(), "全局规则被 AGENTS.override.md 覆盖")
    for name in EXTRAS:
        check_copy(name)


def uninstall():
    if not STATE.exists():
        print("没有本脚本的安装记录，保留现状")
        return
    record = json.loads(read(STATE))
    created = record["created"]
    ensure(isinstance(created, list) and set(created) <= EXTRAS.keys()
           and len(set(created)) == len(created), "安装记录不匹配")
    add = record["added"].encode()
    current = read(GUIDE)
    ensure(add in (BLOCK, b"\n\n" + BLOCK) and current.count(add) == 1,
           "全局规则有改动，未执行回退")
    for name in created:
        check_copy(name, strict=True)
    remaining = current.replace(add, b"", 1)
    with tempfile.TemporaryDirectory(dir=ROOT) as staging, ExitStack() as undo:
        for name in created:
            moved = Path(staging) / name
            (ROOT / name).rename(moved)
            undo.callback(moved.rename, ROOT / name)
        if record["guide_existed"] or remaining:
            write_guide(current, remaining)
        else:
            GUIDE.unlink()
        undo.callback(write_guide, remaining, current)
        STATE.unlink()
        undo.pop_all()
    print("已撤销本次新增的技能与规则，保留原有配置。")


def discover(directories):
    """Ask the local Codex registry only. No thread is created and no model is called."""
    process = subprocess.Popen(
        ["codex", "app-server", "--listen", "stdio://"], stdin=subprocess.PIPE,
        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, cwd=directories[0])
    timer = threading.Timer(15, process.kill)

    def send(message):
        process.stdin.write(json.dumps(message) + "\n")
        process.stdin.flush()

    def receive(seq):
        for line in process.stdout:
            reply = json.loads(line)
            if reply.get("id") == seq:
                if "error" in reply:
                    raise RuntimeError(str(reply["error"]))
                return reply["result"]
        raise RuntimeError("Codex 未返回技能清单")

    timer.start()
    try:
        send({"id": 1, "method": "initialize", "params": {
            "clientInfo": {"name": "check_skills", "version": "1.0"}}})
        receive(1)
        send({"method": "initialized", "params": {}})
        send({"id": 2, "method": "skills/list", "params": {
            "cwds": [str(p) for p in directories], "forceReload": True}})
        return receive(2)["data"]
    finally:
        process.stdin.close()
        process.stdout.close()
        try:
            process.wait(timeout=2)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()
        timer.cancel()


def check():
    check_files()
    if not shutil.which("codex"):
        print("文件检查通过。本机找不到 Codex CLI，未验证运行时识别。")
        return
    with tempfile.TemporaryDirectory() as work:
        projects = [Path(work).resolve() / name for name in ("project-a", "project b")]
        for directory in projects:
            directory.mkdir()
        results = discover(projects)
        ensure({Path(d["cwd"]).resolve() for d in results} == set(projects), "项目清单不完整")
        for entry in results:
            for name in EXTRAS:
                matches = [s for s in entry["skills"] if s["enabled"] and s["name"] == name]
                expected = (ROOT / name / "SKILL.md").resolve()
                ensure(len(matches) == 1 and matches[0]["scope"] == "user"
                       and Path(matches[0]["path"]).resolve() == expected,
                       f"请核对同名、禁用或未发现的技能 {name}")
        print("Codex 在两个独立目录均识别并启用了全部用户级技能")
        print(", ".join(EXTRAS))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=["install", "upgrade", "check", "uninstall"])
    action = parser.parse_args().action
    try:
        if action == "uninstall":
            uninstall()
        else:
            if action == "install":
                install()
            elif action == "upgrade":
                upgrade()
            check()
    except (RuntimeError, OSError, KeyError, ValueError, TypeError) as exc:
        print(f"未能完成 {action}。{exc}", file=sys.stderr)
        sys.exit(1)
