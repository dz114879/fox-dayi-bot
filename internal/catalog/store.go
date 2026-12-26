package catalog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"
	"unicode/utf8"

	"fox-dayi-bot/internal/storage"
)

const (
	Good = "good"
	Bad  = "bad"
)

var (
	ErrMissing   = errors.New("名单中没有这条主机记录")
	ErrDuplicate = errors.New("主机已收录，请使用修改命令")
	ErrChanged   = errors.New("记录已经变更，请重新查看后操作")
	ErrInvalid   = errors.New("主机、结论、站点名或说明无效")
)

type Store struct{ db *sql.DB }

func Open(ctx context.Context, path string) (*Store, error) {
	db, err := storage.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	return &Store{db}, nil
}
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	db, err := storage.ReadOnly(ctx, path)
	if err != nil {
		return nil, err
	}
	return &Store{db}, nil
}
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) Close() error { return s.db.Close() }

type Entry struct {
	Host     string `json:"host"`
	Verdict  string `json:"verdict"`
	Name     string `json:"name"`
	Note     string `json:"note"`
	Revision string `json:"revision,omitempty"`
}

type Actor struct{ User, Guild string }

const byKey = "SELECT host, verdict, name, note, revision FROM hosts WHERE host=?"

func scan(row interface{ Scan(...any) error }) (Entry, error) {
	var e Entry
	err := row.Scan(&e.Host, &e.Verdict, &e.Name, &e.Note, &e.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, ErrMissing
	}
	return e, err
}

func (s *Store) Exact(ctx context.Context, host string) (Entry, error) {
	key, err := Normalize(host)
	if err != nil {
		return Entry{}, err
	}
	return scan(s.db.QueryRowContext(ctx, byKey, key))
}

// Lookup performs indexed probes from the nearest rule to the parent domain.
// IP literals are never treated as suffixes.
func (s *Store) Lookup(ctx context.Context, host string) (Entry, error) {
	key, err := Normalize(host)
	if err != nil {
		return Entry{}, err
	}
	_, ipErr := netip.ParseAddr(key)
	for {
		e, err := scan(s.db.QueryRowContext(ctx, byKey, key))
		if !errors.Is(err, ErrMissing) || ipErr == nil {
			return e, err
		}
		_, key, _ = strings.Cut(key, ".")
		if !strings.Contains(key, ".") {
			return Entry{}, ErrMissing
		}
	}
}

func snapshot(e Entry) (any, error) {
	if e.Host == "" {
		return nil, nil
	}
	data, err := json.Marshal(e)
	return string(data), err
}

func (s *Store) Add(ctx context.Context, a Actor, e Entry) error  { return s.change(ctx, a, "add", e) }
func (s *Store) Edit(ctx context.Context, a Actor, e Entry) error { return s.change(ctx, a, "edit", e) }
func (s *Store) Remove(ctx context.Context, a Actor, confirmed Entry) error {
	return s.change(ctx, a, "remove", confirmed)
}

func (s *Store) change(ctx context.Context, a Actor, op string, e Entry) error {
	return storage.Write(ctx, s.db, func(tx *sql.Tx) error { return changeTx(ctx, tx, a, op, e) })
}

func clean(e Entry) (Entry, error) {
	key, err := Normalize(e.Host)
	if err != nil {
		return Entry{}, err
	}
	e.Host = key
	e.Name = strings.TrimSpace(e.Name)
	e.Note = strings.TrimSpace(e.Note)
	if (e.Verdict != Good && e.Verdict != Bad) || e.Name == "" || utf8.RuneCountInString(e.Name) > 80 || utf8.RuneCountInString(e.Note) > 300 {
		return Entry{}, ErrInvalid
	}
	return e, nil
}
func changeTx(ctx context.Context, tx *sql.Tx, a Actor, op string, e Entry) error {
	if a.User == "" || a.Guild == "" {
		return ErrInvalid
	}
	e, err := clean(e)
	if err != nil {
		return err
	}
	key := e.Host
	old, err := scan(tx.QueryRowContext(ctx, byKey, key))
	switch {
	case err == nil && op == "add":
		return ErrDuplicate
	case errors.Is(err, ErrMissing) && op == "add": // first insertion
	case err != nil:
		return err
	case op == "remove" && e.Revision != old.Revision:
		return ErrChanged
	}
	e.Revision = rand.Text()
	switch op {
	case "add":
		_, err = tx.ExecContext(ctx, "INSERT INTO hosts(host,verdict,name,note,revision) VALUES(?,?,?,?,?)", key, e.Verdict, e.Name, e.Note, e.Revision)
	case "edit":
		_, err = tx.ExecContext(ctx, "UPDATE hosts SET verdict=?,name=?,note=?,revision=? WHERE host=?", e.Verdict, e.Name, e.Note, e.Revision, key)
	case "remove":
		_, err = tx.ExecContext(ctx, "DELETE FROM hosts WHERE host=?", key)
		e = Entry{}
	default:
		return ErrInvalid
	}
	if err != nil {
		return err
	}
	before, err := snapshot(old)
	if err != nil {
		return err
	}
	after, err := snapshot(e)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO host_audit(at_utc,actor,guild,action,host,before_json,after_json) VALUES(?,?,?,?,?,?,?)`,
		time.Now().UTC().Format(time.RFC3339Nano), a.User, a.Guild, op, key, before, after)
	if err != nil {
		return err
	}
	return nil
}

func (s *Store) Counts(ctx context.Context) (good, bad int, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT count(*) FILTER (WHERE verdict='good'),count(*) FILTER (WHERE verdict='bad') FROM hosts").Scan(&good, &bad)
	return
}

const PageSize = 5

// Discord string choices accept at most 100 characters and 25 suggestions.
func (s *Store) Suggestions(ctx context.Context, query string) ([]Entry, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	rows, err := s.db.QueryContext(ctx, `SELECT host,verdict,name FROM hosts
 WHERE length(host)<=100 AND (instr(host,?)>0 OR instr(lower(name),?)>0)
 ORDER BY host=? DESC, instr(host,?)=1 DESC, host LIMIT 25`, q, q, q, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Host, &e.Verdict, &e.Name); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}

func (s *Store) Search(ctx context.Context, q string, page int) ([]Entry, bool, error) {
	q = strings.TrimSpace(q)
	if q == "" || page < 0 || page > 1000000 {
		return nil, false, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT host, verdict, name, note, revision FROM hosts
 WHERE instr(host, lower(?))>0 OR instr(lower(name),lower(?))>0
 ORDER BY host LIMIT ? OFFSET ?`, q, q, PageSize+1, page*PageSize)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var result []Entry
	for rows.Next() {
		if len(result) == PageSize {
			return result, true, nil
		}
		e, err := scan(rows)
		if err != nil {
			return nil, false, err
		}
		result = append(result, e)
	}
	return result, false, rows.Err()
}
