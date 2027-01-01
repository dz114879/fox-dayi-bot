"""Exercise the upgrade rehearsal with the actual CLI and temporary databases."""
from contextlib import closing
import fcntl
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import unittest


BOT = Path(os.environ.get("FOX_TEST_BOT", "./fox-dayi-bot")).resolve()
TOOL = Path(__file__).with_name("check_upgrade.py").resolve()


class Upgrade(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.source = self.root / "受限数据 ? #.sqlite"
        config = self.root / "config.toml"
        config.write_text('owner_id = "11"\ndatabase = "test.sqlite"\n[[guilds]]\nid = "12"\n')
        subprocess.run([BOT, "-config", config, "-check"], check=True, capture_output=True, timeout=10)
        (self.root / "test.sqlite").rename(self.source)
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("""
              INSERT INTO hosts VALUES('example.org','good','PRIVATE-SAMPLE','','rev1');
              INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,
                 phase,created_ms,due_ms,updated_ms,management_guild) VALUES('21','22','12','31','41','appointment',
                 'PRIVATE-SAMPLE','custom','[]','waiting',7,12,7,'99');
              INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,
                 phase,created_ms,updated_ms,source,legacy) VALUES('23','0','0','0','0','legacy',
                 '','custom','[]','revoked',8,9,'legacy.unknown','{"reason":"PRIVATE-SAMPLE"}');
              INSERT INTO target_locks VALUES('21',1);
              INSERT INTO deliveries VALUES('case/1','dm','21','queued','0',8,'');
              INSERT INTO deliveries VALUES('case/1','public','31','intent','0',8,'');
              INSERT INTO deliveries VALUES('case/1','card','32','done','441293216924',8,'');
              INSERT INTO daily_operations VALUES('2026-12-21','command',7);
            """)

    def make_v6(self) -> None:
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("DROP TABLE notice_audit; PRAGMA user_version=6;")

    def test_previous_six(self) -> None:
        self.make_v6()
        self.assertIn("结构 6 → 7", self.run_tool())

    def make_v5(self) -> None:
        self.make_v6()
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("DROP TABLE notice_settings; ALTER TABLE cases DROP COLUMN notice; PRAGMA user_version=5;")

    def test_previous_five(self):
        self.make_v5()
        self.assertIn("结构 5 → 7", self.run_tool())

    def make_v4(self) -> None:
        self.make_v5()
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("ALTER TABLE cases DROP COLUMN weight; PRAGMA user_version=4;")

    def make_v3(self) -> None:
        self.make_v4()
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript(
                "ALTER TABLE cases DROP COLUMN management_guild; PRAGMA user_version=3;"
            )

    def run_tool(self, ok=True, bot=BOT):
        before = self.source.read_bytes()
        tmp = self.root / "tmp"
        tmp.mkdir(exist_ok=True)
        result = subprocess.run([sys.executable, TOOL, "--bot", bot, "--db", self.source],
                                cwd=self.root, capture_output=True, timeout=25, text=True,
                                env={**os.environ, "TMPDIR": str(tmp)})
        log = result.stdout + result.stderr
        self.assertEqual(result.returncode, 0 if ok else 1, log)
        self.assertEqual(self.source.read_bytes(), before)
        self.assertEqual(list(tmp.iterdir()), [])
        for text in ("PRIVATE-SAMPLE", "example.org", "441293216924", "Traceback", "受限数据"):
            self.assertNotIn(text, log)
        return log

    def test_current_data_and_pending_summary(self):
        log = self.run_tool()
        for text in (
            "结构 7 → 7",
            "处罚记录 2 条",
            "等待预约 1 条",
            "目标占用 1 条",
            "待发 1 项",
            "投递待回执 1 项",
        ):
            self.assertIn(text, log)

    def test_preview_drafts_are_checked_but_never_printed(self):
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("""
              CREATE TABLE preview_broadcast_drafts(
                id INTEGER PRIMARY KEY AUTOINCREMENT,guild TEXT NOT NULL,author TEXT NOT NULL,
                body TEXT NOT NULL,schedule TEXT NOT NULL,targets TEXT NOT NULL) STRICT;
              INSERT INTO preview_broadcast_drafts VALUES(1,'12','21','PRIVATE-SAMPLE','1m','31');
            """)
        self.assertIn("结构 7 → 7", self.run_tool())
        changed = self.root / "draft-check"
        changed.write_text(f"""#!{sys.executable}
import sqlite3
with sqlite3.connect("rehearsal.sqlite") as db:
    db.execute("UPDATE preview_broadcast_drafts SET body='changed'")
""")
        changed.chmod(0o700)
        self.assertIn("preview_broadcast_drafts 的记录有差异", self.run_tool(False, changed))
        self.make_v3()
        self.assertIn("结构 3 → 7", self.run_tool())
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("ALTER TABLE preview_broadcast_drafts ADD COLUMN unknown TEXT;")
        self.assertIn("草稿表", self.run_tool(False))

    def test_unexpected_table_still_rejected(self):
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("CREATE TABLE other_data(value TEXT);")
        self.assertIn("表与版本", self.run_tool(False))

    def test_previous_four(self):
        self.make_v4()
        self.assertIn("结构 4 → 7", self.run_tool())

    def test_previous_versions(self):
        self.make_v3()
        self.assertIn("结构 3 → 7", self.run_tool())
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("""
              DROP TABLE daily_operations;
              DELETE FROM deliveries WHERE state='queued';
              ALTER TABLE deliveries DROP COLUMN detail;
              PRAGMA user_version=2;
            """)
        log = self.run_tool()
        self.assertIn("结构 2 → 7", log)
        self.assertIn("投递待回执 1 项", log)
        with closing(sqlite3.connect(self.source)) as db:
            schema = [r[0] for r in db.execute(
                "SELECT sql FROM sqlite_schema WHERE name IN ('hosts','host_audit')")]
        v1 = self.root / "v1.sqlite"
        with closing(sqlite3.connect(v1)) as db:
            db.executescript(";\n".join(schema) + """;
              PRAGMA application_id=0x464F5832;
              PRAGMA user_version=1;
              INSERT INTO hosts VALUES('example.org','good','PRIVATE-SAMPLE','','rev1');
            """)
        self.source = v1
        self.assertIn("结构 1 → 7", self.run_tool())

    def test_management_guild_must_not_be_backfilled(self):
        self.make_v3()
        changed = self.root / "backfill-check"
        changed.write_text(f"""#!{sys.executable}
import sqlite3, subprocess
subprocess.run([{str(BOT)!r}, "-config", "config.toml", "-check"], check=True)
with sqlite3.connect("rehearsal.sqlite") as db:
    db.execute("UPDATE cases SET management_guild=guild")
""")
        changed.chmod(0o700)
        self.assertIn("cases 的记录有差异", self.run_tool(False, changed))

    def test_missing_management_guild(self):
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("ALTER TABLE cases DROP COLUMN management_guild;")
        self.assertIn("管理服务器字段", self.run_tool(False))

    def test_busy_sidecars_and_bad_input(self):
        with self.source.open("rb") as stream:
            fcntl.flock(stream, fcntl.LOCK_EX)
            self.assertIn("正在使用", self.run_tool(False))
        for suffix in ("-wal", "-shm", "-journal"):
            marker = Path(str(self.source) + suffix)
            marker.touch()
            self.assertIn("辅助文件", self.run_tool(False))
            marker.unlink()
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("INSERT INTO target_locks VALUES('99',999);")
        self.assertIn("外键", self.run_tool(False))
        with closing(sqlite3.connect(self.source)) as db:
            db.executescript("PRAGMA user_version=99;")
        self.assertIn("结构 1～7", self.run_tool(False))
        self.source.write_bytes(b"invalid")
        self.run_tool(False)

    def test_equal_row_count_different_contents(self):
        changed = self.root / "test-check"
        changed.write_text(f"""#!{sys.executable}
import sqlite3
with sqlite3.connect("rehearsal.sqlite") as db:
    db.execute("UPDATE deliveries SET remote_id='222' WHERE state='done'")
""")
        changed.chmod(0o700)
        self.assertIn("deliveries 的记录有差异", self.run_tool(False, changed))


if __name__ == "__main__":
    unittest.main()
