package storage

import (
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWriterLifetime(t *testing.T) {
	if child := os.Getenv("FOX_TEST_LOCK_PATH"); child != "" {
		db, err := Open(t.Context(), child)
		if db != nil {
			db.Close()
		}
		if !errors.Is(err, ErrInUse) {
			t.Fatalf("unexpected lock result: %v", err)
		}
		return
	}
	ctx := t.Context()
	p := filepath.Join(t.TempDir(), "fox db.sqlite")
	first, err := Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	first.SetMaxIdleConns(0)
	if _, err = first.Exec("INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES('case/1','dm','9','intent',0)"); err != nil {
		t.Fatal(err)
	}
	alias := p + ".alias"
	if err = os.Link(p, alias); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWriterLifetime$")
	cmd.Env = append(os.Environ(), "FOX_TEST_LOCK_PATH="+alias)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if second, err := Open(ctx, p); !errors.Is(err, ErrInUse) {
		if second != nil {
			second.Close()
		}
		t.Fatal("second writer got past lock", err)
	}
	var state string
	if err = first.QueryRow("SELECT state FROM deliveries").Scan(&state); err != nil || state != "intent" {
		t.Fatal(err, state)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := Open(ctx, p)
	if err != nil {
		t.Fatal("lock not released", err)
	}
	next.Close()
}

func TestUpgradeTwoKeepsReceiptsAndRollsBack(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v2.sqlite")
	old, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err = old.Exec(schema + operations + `
	 INSERT INTO deliveries VALUES('case/1','dm','7','done','455',44);
	 INSERT INTO deliveries VALUES('case/1','public','9','intent','0',45);
	 CREATE TABLE daily_operations(bad INTEGER);`); err != nil {
		t.Fatal(err)
	}
	if d, err := Open(t.Context(), p); err == nil {
		d.Close()
		t.Fatal("corrupt upgrade accepted")
	}
	var version, count int
	if err = old.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatal(version, err)
	}
	if err = old.QueryRow("SELECT count(*) FROM deliveries").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if _, err = old.Exec("DROP TABLE daily_operations"); err != nil {
		t.Fatal(err)
	}
	old.Close()
	db, err := Open(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.QueryRow("SELECT count(*) FROM deliveries WHERE (state='done' AND remote_id='455') OR state='intent'").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if _, err = db.Exec("INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES('case/1','vote','7','queued',0)"); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeThreeDoesNotBackfillManagementGuild(t *testing.T) {
	p := filepath.Join(t.TempDir(), "v3.sqlite")
	old, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err = old.Exec(schema + operations + recovery + `
	 INSERT INTO cases(id,user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,created_ms,updated_ms,source,legacy) VALUES
	 (7,'21','22','12','31','41','appointment','','custom','[]','waiting',7,7,'local',NULL),
	 (8,'23','0','0','0','0','legacy','','custom','[]','revoked',8,9,'legacy.unknown','{"id":8}');`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	db, err := Open(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM cases WHERE management_guild IS NULL AND (
	 (id=7 AND guild='12' AND source='local' AND legacy IS NULL) OR
	 (id=8 AND guild='0' AND source='legacy.unknown' AND legacy='{"id":8}'))`).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if _, err = db.Exec("UPDATE cases SET management_guild='99' WHERE id=7"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	reopened, err := Open(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var guild string
	if err = reopened.QueryRow("SELECT management_guild FROM cases WHERE id=7").Scan(&guild); err != nil || guild != "99" {
		t.Fatal(guild, err)
	}
}

func TestRejectsMissingManagementGuild(t *testing.T) {
	p := filepath.Join(t.TempDir(), "broken.sqlite")
	old, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err = old.Exec(schema + operations + recovery + "PRAGMA user_version=4;"); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(t.Context(), p); err == nil {
		db.Close()
		t.Fatal("accepted schema 4 without cases.management_guild")
	}
}
