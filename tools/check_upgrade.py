#!/usr/bin/env python3
"""在私有临时副本上演练 Go 数据库升级，逐项核对旧记录。"""

import argparse
from contextlib import closing
import fcntl
import hashlib
from itertools import zip_longest
import os
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
import tempfile


APP_ID = 0x464F5832
CURRENT = 7
SUPPORTED = "Go 结构 1～7"
V1 = {"hosts", "host_audit"}
V2 = V1 | {"broadcast_allow", "broadcasts", "broadcast_runs", "cases", "target_locks",
           "case_results", "role_actions", "case_audit", "evidence", "votes", "ballots",
           "deliveries", "sqlite_sequence"}
V3 = V2 | {"daily_operations"}
TABLES = {1: V1, 2: V2, 3: V3, 4: V3, 5: V3, 6: V3 | {"notice_settings"}}
TABLES[7] = TABLES[6] | {"notice_audit"}
DRAFTS = "preview_broadcast_drafts"


class Problem(Exception):
    """A diagnostic that may be printed without revealing private records."""


def standalone(path):
    if any(os.path.lexists(str(path) + suffix) for suffix in ("-wal", "-shm", "-journal")):
        raise Problem("检测到 SQLite 辅助文件，请先用 SQLite 备份功能生成独立副本。")
    if not path.is_file() or not path.stat().st_size:
        raise Problem("请提供一份有效的 Go 测试库备份。")


def digest(stream):
    stream.seek(0)
    result = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        result.update(chunk)
    return result.digest()


def read_only(path):
    standalone(path)
    db = sqlite3.connect(path.as_uri() + "?mode=ro&immutable=1", uri=True)
    db.execute("PRAGMA query_only=ON")
    db.execute("PRAGMA trusted_schema=OFF")
    return db


def schema(db):
    version = db.execute("PRAGMA user_version").fetchone()[0]
    if (
        db.execute("PRAGMA application_id").fetchone()[0] != APP_ID
        or version not in TABLES
    ):
        raise Problem(
            f"请提供 Fox {SUPPORTED} 的独立备份。Python 1.0 使用 tools/migrate.py。"
        )
    tables = {r[0] for r in db.execute("SELECT name FROM sqlite_schema WHERE type='table'")}
    drafts = version >= 3 and DRAFTS in tables
    if drafts:
        expected = [("id", "INTEGER", 0, 1, 0)] + [
            (key, "TEXT", 1, 0, 0) for key in ("guild", "author", "body", "schedule", "targets")]
        fields = [(r[1], r[2], r[3], r[5], r[6]) for r in db.execute(f"PRAGMA table_xinfo({DRAFTS})")]
        if fields != expected or db.execute(
                "SELECT strict FROM pragma_table_list WHERE schema='main' AND name=?", (DRAFTS,)).fetchone() != (1,):
            raise Problem("广播草稿表的结构与版本记录不一致。")
        tables.remove(DRAFTS)
    if tables - {"sqlite_stat1", "sqlite_stat4"} != TABLES[version]:
        raise Problem("数据库的表与版本记录不一致，请先检查备份。")
    if version >= 4:
        fields = [r[1:] for r in db.execute("PRAGMA table_xinfo(cases)")]
        expected = [("management_guild", "TEXT", 0, None, 0, 0)]
        if version >= 5:
            expected.append(("weight", "INTEGER", 1, "1", 0, 0))
        if version >= 6:
            expected.append(("notice", "TEXT", 0, None, 0, 0))
        if fields[-len(expected):] != expected:
            raise Problem("处罚记录的管理服务器字段与版本记录不一致。")
    if db.execute("SELECT 1 FROM sqlite_schema WHERE type IN ('trigger','view') LIMIT 1").fetchone():
        raise Problem("该备份含自定义触发器或视图，请先人工复核。")
    if db.execute("PRAGMA integrity_check(1)").fetchone() != ("ok",) or db.execute("PRAGMA foreign_key_check").fetchone():
        raise Problem("数据库完整性或外键检查失败。")
    return version, drafts


def columns(db, table):
    # Only known table names are used to build queries. Column positions keep
    # names and row data in the backup out of SQL and error messages.
    return [(row[1], row[2], row[5]) for row in db.execute(f"PRAGMA table_info({table})")]


def compare(before, after, version, drafts):
    current, has_drafts = schema(after)
    if current != CURRENT:
        raise Problem("请用配套的新版程序执行演练。")
    if has_drafts != drafts:
        raise Problem("广播草稿表的存在状态发生变化。")
    optional = {DRAFTS} if drafts else set()
    for table in sorted(TABLES[CURRENT] | optional):
        if table not in TABLES[version] and table not in optional:
            if after.execute(f"SELECT 1 FROM {table} LIMIT 1").fetchone():
                raise Problem(f"新增表 {table} 出现计划外记录。")
            continue
        original = columns(before, table)
        expected = original.copy()
        suffix = ()
        if version == 2 and table == "deliveries":
            expected.append(("detail", "TEXT", 0))
            suffix = ("",)
        elif version < 4 and table == "cases":
            expected.append(("management_guild", "TEXT", 0))
            suffix = (None,)
        if version < 5 and table == "cases":
            expected.append(("weight", "INTEGER", 0))
            suffix += (1,)
        if version < 6 and table == "cases":
            expected.append(("notice", "TEXT", 0))
            suffix += (None,)
        if columns(after, table) != expected:
            raise Problem(f"{table} 的字段出现计划外变化。")
        order = [str(i) for i, col in enumerate(original, 1) if col[2]]
        if table == "sqlite_sequence":
            order = ["1", "2"]
        if not order:
            raise Problem(f"{table} 缺少预期的主键。")
        # Stream both cursors in the same deterministic order. Compare the
        # entire record, including legacy JSON and confirmed remote IDs.
        statement = f"SELECT * FROM {table} ORDER BY " + ",".join(order)
        for old, new in zip_longest(
            before.execute(statement), after.execute(statement)
        ):
            if old is None or new != old + suffix:
                raise Problem(f"{table} 的记录有差异，演练停止。")


def report(db):
    def count(table, where="1"):
        return db.execute(f"SELECT count(*) FROM {table} WHERE {where}").fetchone()[0]

    total = db.execute("SELECT coalesce(sum(weight),0) FROM cases WHERE effective=1").fetchone()[0]
    return [
        f"名单 {count('hosts')} 条，名单审计 {count('host_audit')} 条，处罚记录 {count('cases')} 条，有效 {count('cases', 'effective=1')} 条，计 {total} 次。",
        "活动广播 %d 条，等待预约 %d 条，待决投票 %d 条，目标占用 %d 条。" % (
            count("broadcasts", "status='active'"), count("cases", "phase='waiting'"),
            count("votes", "state='pending'"), count("target_locks")),
        "身份组待核实 %d 项，身份组请求待回执 %d 项，待发 %d 项，投递待回执 %d 项，投递结果待核对 %d 项。" % (
            count("role_actions", "state='unknown'"), count("role_actions", "state='intent'"),
            count("deliveries", "state='queued'"), count("deliveries", "state='intent'"),
            count("deliveries", "state='unknown'")),
    ]


def rehearse(bot, source):
    source, bot = source.resolve(), bot.resolve()
    standalone(source)
    with source.open("rb") as stream, tempfile.TemporaryDirectory(prefix="fox-upgrade-") as tmp:
        try:
            fcntl.flock(stream, fcntl.LOCK_SH | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Problem("数据库正在使用，请提供一份单独的备份。") from None
        root = Path(tmp).resolve()
        copy = root / "rehearsal.sqlite"
        with copy.open("xb") as stage:
            shutil.copyfileobj(stream, stage)
        with copy.open("rb") as stage:
            initial = digest(stage)
        if digest(stream) != initial:
            raise Problem("复制时源文件发生变化，请重新取备份。")
        config = root / "config.toml"
        config.write_text('owner_id = "1"\ndatabase = "rehearsal.sqlite"\n[[guilds]]\nid = "2"\n',
                          encoding="utf-8")
        with closing(read_only(source)) as before:
            version, drafts = schema(before)
            for _ in range(2):
                subprocess.run([bot, "-config", config, "-check"], cwd=root, check=True,
                               stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                               env={"PATH": os.defpath, "TMPDIR": str(root)}, timeout=30)
                with closing(read_only(copy)) as after:
                    compare(before, after, version, drafts)
                    lines = report(after)
        standalone(source)
        if not os.path.samestat(os.fstat(stream.fileno()), source.stat()) or digest(stream) != initial:
            raise Problem("演练期间源文件发生变化，请重新取备份。")
    print(f"结构 {version} → {CURRENT}。副本连续检查两次，原有字段、记录和序号均一致，备份摘要保持原样。")
    print(*lines, sep="\n")
    print("以上为任务恢复前的计数。临时副本已清理。")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bot", type=Path, default=Path("./fox-dayi-bot"), help="配套的新版程序")
    parser.add_argument(
        "--db", type=Path, required=True, help=f"{SUPPORTED} 的独立 SQLite 备份"
    )
    args = parser.parse_args()
    os.umask(0o077)
    try:
        if sqlite3.sqlite_version_info < (3, 37):
            raise Problem("请使用关联 SQLite 3.37 或更高版本的 Python。")
        rehearse(args.bot, args.db)
    except Problem as exc:
        print(exc, file=sys.stderr)
        return 1
    except subprocess.SubprocessError:
        print("新版程序检查副本失败或超时，请核对程序版本和备份。", file=sys.stderr)
        return 1
    except (sqlite3.Error, OSError, ValueError, RuntimeError):
        print("请核对备份完整性、程序路径、文件权限和临时空间。", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
