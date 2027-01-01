#!/usr/bin/env python3
"""从 1.0 只读备份生成独立的 2.0 数据库。仅使用 Python 标准库与新版可执行文件。"""

import argparse
import collections
import datetime as dt
import ipaddress
import json
import os
from pathlib import Path
import re
import sqlite3
import subprocess
import sys
import tempfile
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError


class Problem(Exception):
    """A location and safe diagnostic, without source text or credentials."""


def unique_keys(pairs):
    out = {}
    for k, v in pairs:
        if k in out:
            raise Problem("JSON 内有重复键，请逐条核对")
        out[k] = v
    return out


def parse_json(data, source):
    try:
        return json.loads(data, object_pairs_hook=unique_keys)
    except json.JSONDecodeError as exc:
        raise Problem(f"{source} 第 {exc.lineno} 行第 {exc.colno} 列格式错误") from None
    except (UnicodeError, TypeError, Problem, RecursionError):
        raise Problem(f"{source} 编码、重复键或格式错误") from None


def ambiguous_ipv6(host: str) -> bool:
    # Legacy normalization removed brackets before appending a port. A bare
    # address may therefore encode two different host identities.
    prefix, _, port = host.strip().partition("/")[0].rpartition(":")
    if (
        ":" not in prefix
        or not re.fullmatch(r"[0-9]{1,5}", port)
        or not 0 < int(port) <= 65535
    ):
        return False
    try:
        ipaddress.IPv6Address(prefix)
    except ipaddress.AddressValueError:
        return False
    return True


def hosts(path, verdict):
    if path.stat().st_size > 2 * 1024 * 1024:
        raise Problem(f"{verdict} 输入超过 2 MiB")
    obj = parse_json(path.read_bytes(), verdict)
    if (
        not isinstance(obj, dict)
        or set(obj) != {verdict}
        or not isinstance(obj[verdict], dict)
    ):
        raise Problem(f"{verdict} 文件需要单个同名对象")
    for n, (host, pair) in enumerate(obj[verdict].items(), 1):
        if (
            not isinstance(pair, list)
            or len(pair) != 2
            or any(not isinstance(s, str) for s in pair)
        ):
            raise Problem(f"{verdict} 第 {n} 项需要名称与说明")
        if ambiguous_ipv6(host):
            raise Problem(
                f"{verdict} 第 {n} 项 IPv6 地址与端口有歧义，请人工核对后用方括号明确主机范围"
            )
        name, note = pair
        if not name.strip():
            print(f"{verdict} 第 {n} 项名称空缺，标为未记录")
            name = "未记录"
        yield dict(host=host, verdict=verdict, name=name, note=note)


def invoke(binary, mode, stage, data=b""):
    result = subprocess.run(
        [str(binary.resolve()), mode, str(stage)],
        input=data,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        timeout=180,
        check=False,
        env={"PATH": "/usr/bin:/bin", "LANG": "C.UTF-8"},
    )
    if not result.stdout:
        raise Problem(f"{mode} 执行失败，请核对版本、数据格式、权限及单批上限")
    obj = parse_json(result.stdout, mode)
    if not isinstance(obj, dict):
        raise Problem(f"{mode} 返回格式异常")
    if mode == "-stage-hosts":
        for n in obj.get("Notices") or []:
            print(f"合并序号 {n['row']}　{n.get('host', '')}　{n['kind']}")
        if obj.get("Blocked"):
            raise Problem("名单含冲突或格式错误，请人工裁定后重跑")
    if result.returncode:
        raise Problem(f"{mode} 返回失败，已停止交付")
    return obj


def snowflake(v, missing=False):
    if missing and v in (None, "", "0", 0):
        return "0"
    s = str(v)
    if re.fullmatch("[1-9][0-9]{0,19}", s) is None or int(s) >= 2**64:
        raise Problem("Discord ID 无效")
    return s


def unix_ms(value, tz):
    if value in (None, ""):
        return 0
    try:
        when = dt.datetime.fromisoformat(value)
        if when.tzinfo is None:
            a = when.replace(tzinfo=tz, fold=0)
            b = when.replace(tzinfo=tz, fold=1)
            if a.utcoffset() != b.utcoffset():
                raise Problem("旧时间在夏令时切换区间，请核对偏移")
            when = a
        delta = when.astimezone(dt.timezone.utc) - dt.datetime(
            1970, 1, 1, tzinfo=dt.timezone.utc
        )
        return delta // dt.timedelta(milliseconds=1)
    except (ValueError, TypeError, OverflowError):
        raise Problem("时间格式无效") from None


def parsed_roles(row):
    """Only explicit guild-to-role assignments can support a later restoration."""
    grouped = parse_json(row.get("removed_roles_by_guild") or "{}", "分服明细")
    flat = parse_json(row.get("removed_roles") or "[]", "旧移除列表")
    if not isinstance(grouped, dict) or not isinstance(flat, list):
        raise Problem("移除列表或分服明细格式错误")
    by_guild = {}
    for guild, ids in grouped.items():
        if not isinstance(ids, list):
            raise Problem("分服身份组应为列表")
        by_guild[snowflake(guild)] = {snowflake(r) for r in ids}
        if len(ids) != len(by_guild[guild]):
            raise Problem("分服明细含重复身份组")
    raw = {snowflake(r) for r in flat}
    known = set().union(*by_guild.values())
    # An incomplete mapping must never enable a partial legacy restoration.
    if raw - known:
        return {}, True
    return by_guild, not known


def record(db, row, tz):
    no = row["id"]
    if type(no) is not int or no <= 0:
        raise Problem("记录编号无效")
    user = snowflake(row["user_id"])
    actor = snowflake(row.get("executor_id"), True)
    guild = snowflake(row.get("source_guild_id"), True)
    ch = snowflake(row.get("channel_id"), True)
    message = snowflake(row.get("original_message_id"), True)
    when = unix_ms(row.get("timestamp"), tz)
    origin = "legacy." + (row.get("source_type") or "unknown")
    stage = {"executed": "active", "failed": "failed", "revoked": "revoked"}.get(
        row["status"]
    )
    if stage is None:
        raise Problem("未知历史状态，请人工核对")
    active = stage == "active"
    serial = row.get("punish_count") or 0
    if type(serial) is not int or serial < 0:
        raise Problem("历史序号无效")
    roles, incomplete = parsed_roles(row)
    db.execute(
        """INSERT INTO cases(id,user_id,user_name,actor,actor_name,guild,channel,message,
            mode,reason,reason_key,scopes,phase,effective,serial,created_ms,updated_ms,legacy,source)
            VALUES(?,?,?,?,?,?,?,?,'legacy',?,'custom','[]',?,?,?,?,?,?,?)""",
        (
            no,
            user,
            row.get("user_name") or "",
            actor,
            row.get("executor_name") or "",
            guild,
            ch,
            message,
            row.get("reason") or "",
            stage,
            active,
            serial,
            when,
            when,
            json.dumps(row, ensure_ascii=False, allow_nan=False),
            origin,
        ),
    )
    details = []
    if stage != "failed":
        for g, ids in sorted(roles.items()):
            for role in sorted(ids):
                details.append((no, g, role))
                db.execute(
                    """INSERT INTO role_actions(case_id,op,guild,role_id,state,detail,changed_ms)
                       VALUES(?,'remove',?,?,'done','旧库明确记录',?)""",
                    (no, g, role, when),
                )
            if ids:
                db.execute(
                    "INSERT INTO case_results VALUES(?,'remove',?,?)",
                    (no, g, "历史移除 " + "、".join(sorted(ids))),
                )
    if incomplete and active:
        print(f"记录 #{no} 移除依据缺失或不完整，保留原字段供核对")
    return dict(
        ID=no,
        Serial=serial,
        User=user,
        Phase=stage,
        Origin=origin,
        Effective=active,
        Time=when,
    ), details


def report_suffix_changes(db: sqlite3.Connection) -> None:
    # Compare the normalized rules, never raw keys containing paths or secrets.
    rules = dict(db.execute("SELECT host, verdict FROM hosts ORDER BY host"))
    for host, verdict in rules.items():
        if verdict != "good":
            continue
        parent = host.partition(".")[2]
        while parent:
            if rules.get(parent) == "bad":
                print(
                    f"请核对父子域　{host} 的下级域名可能从违规变为合规：新版取最近规则，旧版后缀优先查违规表；违规父域 {parent}"
                )
                break
            parent = parent.partition(".")[2]


def copy_records(src, stage, tz):
    # SQLite immutable mode requires a consistent, standalone snapshot.
    src = src.resolve(strict=True)
    for suffix in ("-wal", "-shm", "-journal"):
        if os.path.lexists(str(src) + suffix):
            raise Problem("检测到旧库事务文件，请先用 SQLite 备份功能生成完整副本")
    old = sqlite3.connect(src.as_uri() + "?mode=ro&immutable=1", uri=True)
    new = sqlite3.connect(stage)
    expected, details = [], []
    try:
        old.row_factory = sqlite3.Row
        old.execute("PRAGMA query_only=ON")
        old.execute("PRAGMA trusted_schema=OFF")
        if (
            old.execute(
                "SELECT 1 FROM sqlite_schema WHERE type='table' AND name='quick_punish_records'"
            ).fetchone()
            is None
        ):
            raise Problem("备份缺少 quick_punish_records 表")
        cols = {r[1] for r in old.execute("PRAGMA table_info(quick_punish_records)")}
        if not {"id", "user_id", "status"}.issubset(cols):
            raise Problem("缺少处罚编号、目标或状态列")
        new.execute("PRAGMA foreign_keys=ON")
        new.execute("PRAGMA trusted_schema=OFF")
        report_suffix_changes(new)
        with new:
            for i, row in enumerate(
                old.execute("SELECT * FROM quick_punish_records ORDER BY id"), 1
            ):
                try:
                    check, actions = record(new, dict(row), tz)
                except Problem as exc:
                    raise Problem(f"旧库第 {i} 条　{exc}") from None
                except (TypeError, ValueError, sqlite3.Error, OverflowError):
                    raise Problem(f"旧库第 {i} 条字段或写入异常") from None
                expected.append(check)
                details.extend(actions)
        actual = list(
            new.execute(
                "SELECT case_id,guild,role_id FROM role_actions ORDER BY case_id,guild,role_id"
            )
        )
        if sorted(details) != actual:
            raise Problem("分服移除明细对账失败")
        raw = new.execute("SELECT legacy FROM cases ORDER BY id")
        for before, after in zip(
            old.execute("SELECT * FROM quick_punish_records ORDER BY id"),
            raw,
            strict=True,
        ):
            if dict(before) != json.loads(after[0]):
                raise Problem("历史原始字段对账失败")
    finally:
        old.close()
        new.close()
    return expected, len(details)


def migrate(a):
    out = a.out.absolute()
    if os.path.lexists(out):
        raise Problem("输出位置已存在，请换用新的文件名")
    tz = ZoneInfo(a.legacy_tz)
    first = list(hosts(a.good, "good"))
    last = list(hosts(a.bad, "bad"))
    raw = json.dumps(first + last, ensure_ascii=False, separators=(",", ":")).encode()
    if len(raw) > 2 * 1024 * 1024 or len(first) + len(last) > 5000:
        raise Problem("合并名单超过 2 MiB 或 5000 条，需先核对名单规模")
    print(f"合并顺序　good {len(first)} 条，随后 bad {len(last)} 条")
    with tempfile.TemporaryDirectory(dir=out.parent, prefix=".fox-stage-") as tmp:
        stage = Path(tmp) / "v2.sqlite"
        plan = invoke(a.bot, "-stage-hosts", stage, raw)
        expected, roles = copy_records(a.db, stage, tz)
        verified = invoke(a.bot, "-verify-stage", stage)
        counts = collections.Counter()
        for item in expected:
            counts[item["User"]] += int(item["Effective"])
        phases = collections.Counter(item["Phase"] for item in expected)
        if (
            sorted(verified["Cases"], key=lambda r: r["ID"]) != expected
            or verified["Counts"] != dict(counts)
            or verified["Active"] != dict(counts)
            or plan["Total"] != len(first) + len(last)
            or verified["Good"] + verified["Bad"] != plan["Unique"]
        ):
            raise Problem("新版查询结果对账失败")
        if any(Path(str(stage) + ext).exists() for ext in ("-wal", "-journal")):
            raise Problem("暂存库尚未完成写回")
        with stage.open("rb") as f:
            os.fsync(f.fileno())
        # A hard link creates the final name atomically and refuses an existing target.
        os.link(stage, out)
    print(
        f"逐用户对账通过　{len(counts)} 人，当前有效 {sum(counts.values())} 次，"
        f"分服明细 {roles} 项，历史状态 {dict(phases)}"
    )
    print(
        f"名单　合规 {verified['Good']}，违规 {verified['Bad']}，合并后 {plan['Unique']} 条"
    )
    print("新库已交付，旧库保持原样。")


def main():
    p = argparse.ArgumentParser(description=__doc__)
    for opt in ("bot", "db", "good", "bad", "out"):
        p.add_argument("--" + opt, type=Path, required=True)
    p.add_argument(
        "--legacy-tz", required=True, help="1.0 服务器时区，例如 Asia/Shanghai"
    )
    try:
        migrate(p.parse_args())
    except Problem as exc:
        print(f"迁移停止　{exc}", file=sys.stderr)
        return 1
    except (
        OSError,
        sqlite3.Error,
        ZoneInfoNotFoundError,
        subprocess.SubprocessError,
        ValueError,
        TypeError,
        KeyError,
    ):
        print(
            "迁移停止，请检查源文件、旧时区、暂存空间和新版程序版本。", file=sys.stderr
        )
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
