package storage

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestUpgradePreservesExistingData(t *testing.T) {
	p := filepath.Join(t.TempDir(), "existing.sqlite")
	old, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec(schema + "INSERT INTO hosts VALUES('example.com','good','test','','v1');"); err != nil {
		t.Fatal(err)
	}
	old.Close()
	for range 2 {
		db, err := Open(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		var name string
		if err = db.QueryRow("SELECT name FROM hosts").Scan(&name); err != nil || name != "test" {
			t.Fatal(name, err)
		}
		var v int
		if err = db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != schemaVersion {
			t.Fatal(v, err)
		}
		if _, err = db.Exec("INSERT INTO target_locks VALUES('42',777)"); err == nil {
			t.Fatal("foreign keys disabled")
		}
		db.Close()
	}
}

func TestMigrationAtomic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "old.sqlite")
	old, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err = old.Exec(schema + "CREATE TABLE cases(id INTEGER);"); err != nil {
		t.Fatal(err)
	}
	if db, err := Open(context.Background(), p); err == nil {
		db.Close()
		t.Fatal("bad migration")
	}
	var count, v int
	if err = old.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='broadcasts'").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if err = old.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 1 {
		t.Fatal(v, err)
	}
}

func TestOfflineVerifierIsReadOnly(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "audit.sqlite")
	if audit, err := ReadOnly(ctx, path); err == nil {
		audit.Close()
		t.Fatal("created missing file")
	}
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if audit, err := ReadOnly(ctx, path); err == nil {
		audit.Close()
		t.Fatal("accepted old schema")
	}
	var v int
	if err = old.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 1 {
		t.Fatal("unexpected migration")
	}
	old.Close()
	current, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	current.Close()
	audit, err := ReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	if _, err = audit.Exec("DELETE FROM hosts"); err == nil {
		t.Fatal("read-only connection allowed writes")
	}
}
