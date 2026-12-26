package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

var operator = Actor{"11", "110"}

func openTest(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestCatalogAndAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data & space", "catalog.sqlite")
	s := openTest(t, path)
	ctx := t.Context()
	entries := []Entry{
		{Host: "example.com", Verdict: Bad, Name: "父域名"},
		{Host: "HTTPS://API.Example.com:443/path?query", Verdict: Good, Name: "独立接口", Note: "测试"},
		{Host: "192.0.2.8", Verdict: Bad, Name: "IP"},
	}
	for _, entry := range entries {
		if err := s.Add(ctx, operator, entry); err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(s.Add(ctx, operator, entries[0]), ErrDuplicate) {
		t.Fatal("overwrite on duplicate")
	}
	for k, want := range map[string]string{
		"sub.api.example.com": "api.example.com", "www.example.com": "example.com",
		"https://api.example.com:8443/v1": "api.example.com", "192.0.2.8": "192.0.2.8",
		"192.0.2.89": "", "another-example.com": "", "unused.net": "",
	} {
		got, err := s.Lookup(ctx, k)
		if want == "" && !errors.Is(err, ErrMissing) || want != "" && (err != nil || got.Host != want) {
			t.Errorf("lookup %s = %+v %v", k, got, err)
		}
	}
	if good, bad, err := s.Counts(ctx); good != 1 || bad != 2 || err != nil {
		t.Fatal(good, bad, err)
	}
	old, err := s.Exact(ctx, "api.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Edit(ctx, Actor{"22", "220"}, Entry{Host: old.Host, Verdict: Bad, Name: "新名称"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Remove(ctx, operator, old); !errors.Is(err, ErrChanged) {
		t.Fatal("stale delete", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, path)
	e, err := s.Lookup(ctx, "sub.api.example.com")
	if err != nil || e.Verdict != Bad || e.Name != "新名称" {
		t.Fatal(e, err)
	}
	var n int
	if err = s.db.QueryRow(`SELECT count(*) FROM host_audit WHERE actor='22' AND guild='220' AND action='edit'
 AND at_utc<>'' AND json_extract(before_json,'$.verdict')='good' AND json_extract(after_json,'$.verdict')='bad'`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if err = s.Remove(ctx, operator, e); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow("SELECT count(*) FROM host_audit").Scan(&n); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	if err = s.Add(ctx, operator, e); err != nil {
		t.Fatal(err)
	}
	if err = s.Remove(ctx, operator, e); !errors.Is(err, ErrChanged) {
		t.Fatal("delete after re-add", err)
	}
}

func TestAuditFailureRollsBack(t *testing.T) {
	s := openTest(t, filepath.Join(t.TempDir(), "catalog.sqlite"))
	if _, err := s.db.Exec("DROP TABLE host_audit"); err != nil {
		t.Fatal(err)
	}
	e := Entry{Host: "api.example.com", Verdict: Good, Name: "示例"}
	if err := s.Add(t.Context(), operator, e); err == nil {
		t.Fatal("no audit written")
	}
	if _, err := s.Exact(t.Context(), e.Host); !errors.Is(err, ErrMissing) {
		t.Fatal("partial write", err)
	}
}

func TestOpenDoesNotAdoptLegacyOrInvalidDatabase(t *testing.T) {
	for _, stmt := range []string{"CREATE TABLE quick_punish_records (id INTEGER)", "PRAGMA user_version=99", "PRAGMA application_id=0x464F5832; PRAGMA user_version=1; CREATE TABLE hosts(host TEXT)"} {
		p := filepath.Join(t.TempDir(), "old.db")
		db, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		if s, err := Open(context.Background(), p); err == nil {
			s.Close()
			t.Fatal("adopted existing db")
		}
		var n int
		if err = db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='host_audit'").Scan(&n); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		db.Close()
	}
}

func TestSearchAndConcurrency(t *testing.T) {
	s := openTest(t, filepath.Join(t.TempDir(), "catalog.sqlite"))
	var wg sync.WaitGroup
	for i := range PageSize + 1 {
		wg.Go(func() {
			if err := s.Add(t.Context(), operator, Entry{Host: fmt.Sprintf("s%d.example.com", i), Verdict: Good, Name: "Site 测试"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, q := range []string{"EXAMPLE", "site", "测试"} {
		got, next, err := s.Search(t.Context(), q, 0)
		if err != nil || len(got) != PageSize || !next {
			t.Fatal(q, got, next, err)
		}
		got, next, err = s.Search(t.Context(), q, 1)
		if err != nil || len(got) != 1 || next {
			t.Fatal(q, got, next, err)
		}
	}
}
