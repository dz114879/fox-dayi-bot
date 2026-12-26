package catalog

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestBatchAuditAndReimport(t *testing.T) {
	s := openTest(t, filepath.Join(t.TempDir(), "batch"))
	ctx := t.Context()
	data := []byte(`[
 {"host":"https://name:hidden@SITE.example:8443/private?test=concealed","name":"一","verdict":"good","note":"说明"},
 {"host":"site.example","name":"一","verdict":"good","note":"说明"},
 {"host":"[2001:db8::3]:80","name":"二","verdict":"bad"}]`)
	p, err := s.Preview(ctx, data)
	if err != nil || p.Blocked || len(p.Add) != 2 || len(p.Notices) != 3 || strings.Contains(p.Describe(), "hidden") || strings.Contains(p.Describe(), "concealed") {
		t.Fatal(err, p.Describe())
	}
	if err = s.Apply(ctx, operator, p); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.db.QueryRow("SELECT count(*) FROM host_audit WHERE actor='11' AND before_json IS NULL AND after_json IS NOT NULL").Scan(&n); err != nil || n != 2 {
		t.Fatal(err, n)
	}
	b, n, err := s.Export(ctx)
	if err != nil || n != 2 || bytes.Contains(b, []byte("revision")) {
		t.Fatal(err, n)
	}
	dest := openTest(t, filepath.Join(t.TempDir(), "dest"))
	p, err = dest.Preview(ctx, b)
	if err != nil || p.Blocked {
		t.Fatal(err)
	}
	if err = dest.Apply(ctx, operator, p); err != nil {
		t.Fatal(err)
	}
	again, _, err := dest.Export(ctx)
	if err != nil || !bytes.Equal(b, again) {
		t.Fatal(err)
	}
	p, err = dest.Preview(ctx, b)
	if err != nil || p.Blocked || len(p.Add) != 0 {
		t.Fatal(err)
	}
	if err = dest.Edit(ctx, operator, Entry{Host: "site.example", Name: "changed", Verdict: Bad}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(dest.Apply(ctx, operator, p), ErrChanged) {
		t.Fatal("did not recheck unchanged row")
	}
	p, err = dest.Preview(ctx, b)
	if err != nil || !p.Blocked || !errors.Is(dest.Apply(ctx, operator, p), ErrConflict) {
		t.Fatal(err)
	}
}
func TestConflictsAndAtomicity(t *testing.T) {
	a := `{"host":"example.org","verdict":"good","name":"一"}`
	b := `{"host":"example.org","verdict":"bad","name":"二"}`
	for _, s := range []string{"[" + a + "," + b + "]", "[" + b + "," + a + "]", `[{"host":"x.org","verdict":"bad","verdict":"good","name":"一"}]`, `[{"host":"bad?hide","verdict":"bad","name":"二"}]`} {
		p, err := ParseBatch([]byte(s))
		if err != nil || !p.Blocked || len(p.Add) != 0 || strings.Contains(p.Describe(), "hide") {
			t.Fatal(err, p)
		}
	}
	for _, bad := range []string{"null", "[]{}", "[{}", "[!]", strings.Repeat(" ", MaxBatchBytes+1)} {
		if _, err := ParseBatch([]byte(bad)); err == nil {
			t.Fatal("invalid batch accepted")
		}
	}
	s := openTest(t, filepath.Join(t.TempDir(), "atomic"))
	ctx := t.Context()
	p, err := s.Preview(ctx, []byte("["+a+","+strings.Replace(b, "example.org", "zzz.org", 1)+"]"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec("CREATE TRIGGER stop BEFORE INSERT ON host_audit WHEN NEW.host='zzz.org' BEGIN SELECT RAISE(ABORT,'test'); END")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Apply(ctx, operator, p); err == nil {
		t.Fatal("expected abort")
	}
	if g, b, err := s.Counts(ctx); g+b != 0 || err != nil {
		t.Fatal(g, b, err)
	}
}

func TestResolvedConflictsAtomicAndReviewed(t *testing.T) {
	s := openTest(t, filepath.Join(t.TempDir(), "resolutions"))
	ctx := t.Context()
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if err := s.Add(ctx, operator, Entry{Host: host, Verdict: Good, Name: "旧"}); err != nil {
			t.Fatal(err)
		}
	}
	raw := `[{"host":"a.example.com","name":"新甲","verdict":"bad"},{"host":"b.example.com","name":"新乙","verdict":"bad"},{"host":"c.example.com","name":"新增","verdict":"bad"}]`
	p, err := s.Preview(ctx, []byte(raw))
	if err != nil || !p.CanResolve() || len(p.Conflicts) != 2 {
		t.Fatal(err, p)
	}
	if !errors.Is(s.ApplyResolved(ctx, operator, p, []bool{true}), ErrConflict) {
		t.Fatal("partial choice set accepted")
	}
	if err = s.Edit(ctx, operator, Entry{Host: "b.example.com", Verdict: Good, Name: "并发修改"}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(s.ApplyResolved(ctx, operator, p, []bool{true, false}), ErrChanged) {
		t.Fatal("missed concurrent change")
	}
	if old, err := s.Exact(ctx, "a.example.com"); err != nil || old.Name != "旧" {
		t.Fatal("partial conflict update")
	}
	if _, err = s.Exact(ctx, "c.example.com"); !errors.Is(err, ErrMissing) {
		t.Fatal("partial addition")
	}
	broken, err := s.Preview(ctx, []byte(strings.TrimSuffix(raw, "]")+",{}]"))
	if err != nil || broken.CanResolve() || !errors.Is(s.ApplyResolved(ctx, operator, broken, []bool{true, true}), ErrConflict) {
		t.Fatal("accepted invalid file")
	}
	p, err = s.Preview(ctx, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyResolved(ctx, operator, p, []bool{true, false}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.db.QueryRow("SELECT count(*) FROM host_audit WHERE host='a.example.com' AND action='edit' AND before_json IS NOT NULL AND after_json IS NOT NULL").Scan(&n); err != nil || n != 1 {
		t.Fatal("missing audit", err, n)
	}
}
