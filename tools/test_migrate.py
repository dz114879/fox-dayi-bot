"""Run the actual CLI against synthetic, isolated backups."""

from pathlib import Path
import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import unittest

BOT = Path(os.environ.get("FOX_TEST_BOT", "./fox-dayi-bot")).resolve()
TOOL = Path(__file__).with_name("migrate.py")


class Migration(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.source = self.root / "old ? #.db"
        self.output = self.root / "new.db"
        self.good = self.root / "good.json"
        self.bad = self.root / "bad.json"
        db = sqlite3.connect(self.source)
        db.execute("""CREATE TABLE quick_punish_records(id INTEGER PRIMARY KEY, user_id TEXT,
          user_name TEXT, executor_id TEXT, executor_name TEXT, timestamp TEXT, original_message_id TEXT,
          original_message_link TEXT, channel_id TEXT, channel_name TEXT, reason TEXT,
          punish_count INTEGER, removed_roles TEXT, removed_roles_by_guild TEXT, source_guild_id TEXT,
          source_type TEXT, status TEXT, extra_field TEXT)""")
        db.execute("CREATE TABLE unrelated(private TEXT)")
        for number, status, user, source in (
            (4, "executed", "20", "local"),
            (6, "failed", "21", "local"),
            (17, "revoked", "20", "local"),
            (23, "executed", "20", "sync"),
        ):
            local = source == "local"
            db.execute(
                "INSERT INTO quick_punish_records VALUES(" + ",".join("?" * 18) + ")",
                [
                    number,
                    user,
                    "目标",
                    "42",
                    "执行者",
                    "2025-01-02T08:00:00.123456",
                    "712" if local else None,
                    "https://discord.com/channels/1/45/712" if local else None,
                    "45" if local else None,
                    "交流",
                    "原因",
                    number - 3,
                    "[31,32]" if local else "[]",
                    '{"1":[31],"2":[32]}' if local else "{}",
                    "1" if local else None,
                    source,
                    status,
                    "原始内容",
                ],
            )
        db.commit()
        db.close()
        self.good.write_text(
            json.dumps(
                {
                    "good": {
                        "https://Api.Example.COM.:8443/private?key=HIDDEN": [
                            "站点",
                            "说明",
                        ],
                        "api.example.com": ["站点", "说明"],
                        "例子.测试": ["中文", ""],
                        "[2001:db8::1]:8080": ["", ""],
                        "192.0.2.4": ["IPv4", "示例"],
                    }
                }
            )
        )
        self.bad.write_text(json.dumps({"bad": {"example.com": ["父域", "规则"]}}))
        self.initial = self.source.read_bytes()

    def call(self, ok, binary=BOT):
        result = subprocess.run(
            [
                sys.executable,
                str(TOOL),
                "--bot",
                str(binary),
                "--db",
                str(self.source),
                "--good",
                str(self.good),
                "--bad",
                str(self.bad),
                "--out",
                str(self.output),
                "--legacy-tz",
                "Asia/Shanghai",
            ],
            timeout=20,
            capture_output=True,
            text=True,
        )
        log = result.stdout + result.stderr
        self.assertEqual(result.returncode == 0, ok, log)
        self.assertNotIn("HIDDEN", log)
        self.assertNotIn("Traceback", log)
        self.assertEqual(self.source.read_bytes(), self.initial)
        self.assertEqual(list(self.root.glob(".fox-stage-*")), [])
        return log

    def test_delivery_and_repeat(self):
        log = self.call(True)
        self.assertIn("批内重复", log)
        self.assertIn("适用范围扩大", log)
        self.assertIn("当前有效 2 次", log)
        self.assertIn("核对父子域　api.example.com", log)
        db = sqlite3.connect(self.output)
        self.assertEqual(db.execute("SELECT count(*) FROM cases").fetchone()[0], 4)
        self.assertEqual(
            db.execute("SELECT serial FROM cases WHERE id=23").fetchone()[0], 20
        )
        self.assertEqual(
            db.execute("SELECT created_ms FROM cases WHERE id=4").fetchone()[0],
            1735776000123,
        )
        self.assertEqual(
            db.execute("SELECT count(*) FROM role_actions").fetchone()[0], 4
        )
        self.assertEqual(db.execute("SELECT count(*) FROM deliveries").fetchone()[0], 0)
        self.assertEqual(
            db.execute(
                "SELECT count(*) FROM sqlite_schema WHERE name='unrelated'"
            ).fetchone()[0],
            0,
        )
        self.assertIn(
            "xn--fsqu00a.xn--0zwm56d",
            {r[0] for r in db.execute("SELECT host FROM hosts")},
        )
        self.assertEqual(
            json.loads(
                db.execute("SELECT legacy FROM cases WHERE id=23").fetchone()[0]
            )["extra_field"],
            "原始内容",
        )
        db.close()
        before = self.output.read_bytes()
        self.call(False)
        self.assertEqual(before, self.output.read_bytes())

    def test_conflict_and_invalid(self):
        self.bad.write_text('{"bad":{"api.example.com":["x",""]}}')
        self.assertIn("冲突", self.call(False))
        self.assertFalse(self.output.exists())
        for invalid in ("[broken", '{"bad":{},"bad":{}}', '{"bad":{"a.com":[]}}'):
            self.bad.write_text(invalid)
            self.call(False)
            self.assertFalse(self.output.exists())

    def test_symlink_does_not_hide_committed_revocation(self):
        db = sqlite3.connect(self.source)
        self.addCleanup(db.close)
        db.execute("PRAGMA journal_mode=WAL")
        db.execute("PRAGMA wal_autocheckpoint=0")
        db.execute("UPDATE quick_punish_records SET status='revoked' WHERE id=4")
        db.commit()
        wal = Path(str(self.source) + "-wal")
        before = wal.read_bytes()
        alias = self.root / "latest.sqlite"
        alias.symlink_to(self.source.name)
        self.source = alias
        self.initial = alias.read_bytes()
        self.assertIn("事务文件", self.call(False))
        self.assertFalse(self.output.exists())
        self.assertEqual(before, wal.read_bytes())

    def test_ambiguous_legacy_ipv6_requires_review(self):
        self.bad.write_text('{"bad":{"2001:db8::1:8443":["站点",""]}}')
        self.assertIn("bad 第 1 项 IPv6", self.call(False))
        self.assertFalse(self.output.exists())
        self.good.write_text('{"good":{}}')
        self.bad.write_text(
            '{"bad":{"[2001:db8::1]:8443":["站点",""],"2001:db8::2":["其他",""]}}'
        )
        self.assertIn("适用范围扩大", self.call(True))
        db = sqlite3.connect(self.output)
        self.addCleanup(db.close)
        self.assertEqual(
            {row[0] for row in db.execute("SELECT host FROM hosts")},
            {"2001:db8::1", "2001:db8::2"},
        )

    def test_corrupt_db_and_wal(self):
        marker = Path(str(self.source) + "-wal")
        marker.touch()
        self.call(False)
        marker.unlink()
        self.initial = b"unreadable"
        self.source.write_bytes(self.initial)
        self.call(False)
        self.assertFalse(self.output.exists())

    def test_verify_failure(self):
        broken = self.root / "test-binary"
        broken.write_text(
            "#!/bin/sh\nif [ \"$1\" = -verify-stage ]; then echo '{}'; exit 0; fi\n"
            f'exec "{BOT}" "$@"\n'
        )
        broken.chmod(0o700)
        self.call(False, broken)
        self.assertFalse(self.output.exists())


if __name__ == "__main__":
    unittest.main()
