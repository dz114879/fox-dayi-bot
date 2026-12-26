package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"fox-dayi-bot/internal/storage"
)

const MaxBatchBytes = 2 << 20
const MaxRows = 5000

var ErrBatch = errors.New("需要 JSON 数组，每项包含 host、verdict、name 和可选的 note")
var ErrConflict = errors.New("请先处理格式错误或冲突，再重新提交")

type Notice struct {
	Row  int    `json:"row"`
	Host string `json:"host,omitempty"`
	Kind string `json:"kind"`
}
type Conflict struct {
	Old, New Entry
}
type Plan struct {
	Conflicts []Conflict `json:"-"`
	invalid   bool
	Total     int      `json:"total"`
	Add       []Entry  `json:"entries"`
	Notices   []Notice `json:"notices"`
	Blocked   bool     `json:"blocked"`
	// Fingerprints are private. A preview is rechecked under the write lock.
	unchanged []Entry
	rows      map[string]int
}

func (p *Plan) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "共 %d 行，拟新增 %d 条，库内相同 %d 条。\n", p.Total, len(p.Add), len(p.unchanged))
	for _, n := range p.Notices {
		fmt.Fprintf(&b, "第 %d 行　%s　%s\n", n.Row, n.Host, n.Kind)
	}
	if p.Blocked && !p.CanResolve() {
		b.WriteString("请先处理列出的格式错误或冲突，再重新提交。\n")
	}
	return b.String()
}

// Decode rows using explicit keys. Duplicate JSON object keys or unsupported
// fields must not silently override a verdict within an individual row.
func readRow(raw json.RawMessage) (Entry, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return Entry{}, ErrInvalid
	}
	var e Entry
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return Entry{}, ErrInvalid
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return Entry{}, ErrInvalid
		}
		seen[key] = true
		var v *string
		if err = d.Decode(&v); err != nil || v == nil {
			return Entry{}, ErrInvalid
		}
		switch key {
		case "host":
			e.Host = *v
		case "verdict":
			e.Verdict = *v
		case "name":
			e.Name = *v
		case "note":
			e.Note = *v
		default:
			return Entry{}, ErrInvalid
		}
	}
	return e, nil
}
func widened(raw string) bool {
	raw = strings.TrimSpace(raw)
	if _, err := netip.ParseAddr(raw); err == nil {
		return false
	}
	if !strings.Contains(raw, "://") && !strings.HasPrefix(raw, "//") {
		raw = "//" + raw
	}
	u, err := url.Parse(raw)
	return err == nil && (u.Port() != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil)
}
func ParseBatch(data []byte) (Plan, error) {
	var p Plan
	if len(data) > MaxBatchBytes || !utf8.Valid(data) {
		return p, ErrBatch
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('[') {
		return p, ErrBatch
	}
	type line struct {
		row int
		e   Entry
	}
	groups := map[string][]line{}
	p.rows = map[string]int{}
	for dec.More() {
		p.Total++
		if p.Total > MaxRows {
			return Plan{}, errors.New("每批最多 5000 行")
		}
		var raw json.RawMessage
		if err = dec.Decode(&raw); err != nil {
			return Plan{}, fmt.Errorf("第 %d 行 JSON 格式错误", p.Total)
		}
		v, parseErr := readRow(raw)
		e, err := clean(v)
		if err != nil || parseErr != nil {
			p.Notices = append(p.Notices, Notice{p.Total, "", "格式错误"})
			p.Blocked = true
			continue
		}
		if widened(v.Host) {
			p.Notices = append(p.Notices, Notice{p.Total, e.Host, "忽略端口、路径和参数，适用范围扩大到整个主机"})
		}
		groups[e.Host] = append(groups[e.Host], line{p.Total, e})
	}
	if end, err := dec.Token(); err != nil || end != json.Delim(']') {
		return Plan{}, ErrBatch
	}
	if _, err = dec.Token(); !errors.Is(err, io.EOF) {
		return Plan{}, ErrBatch
	}
	for host, items := range groups {
		first := items[0].e
		conflict := slices.ContainsFunc(items, func(l line) bool { return l.e != first })
		if conflict {
			p.Blocked = true
			for _, l := range items {
				p.Notices = append(p.Notices, Notice{l.row, host, "批内冲突，请人工裁定"})
			}
			continue
		}
		for _, l := range items[1:] {
			p.Notices = append(p.Notices, Notice{l.row, host, "批内重复，合并为一条"})
		}
		p.rows[host] = items[0].row
		p.Add = append(p.Add, first)
	}
	slices.SortFunc(p.Add, func(a, b Entry) int { return strings.Compare(a.Host, b.Host) })
	slices.SortStableFunc(p.Notices, func(a, b Notice) int { return a.Row - b.Row })
	return p, nil
}

func (s *Store) Preview(ctx context.Context, data []byte) (Plan, error) {
	p, err := ParseBatch(data)
	if err != nil {
		return Plan{}, err
	}
	p.invalid = p.Blocked
	var add []Entry
	for _, r := range p.Add {
		old, err := s.Exact(ctx, r.Host)
		if errors.Is(err, ErrMissing) {
			add = append(add, r)
			continue
		}
		if err != nil {
			return Plan{}, errors.New("无法核对现有名单")
		}
		if old.Name != r.Name || old.Note != r.Note || old.Verdict != r.Verdict {
			p.Notices = append(p.Notices, Notice{Row: p.rows[r.Host], Host: r.Host, Kind: "与现有规则冲突"})
			p.Conflicts = append(p.Conflicts, Conflict{Old: old, New: r})
			p.Blocked = true
		} else {
			p.unchanged = append(p.unchanged, old)
		}
	}
	p.Add = add
	return p, nil
}
func (s *Store) Apply(ctx context.Context, a Actor, p Plan) error {
	return s.ApplyResolved(ctx, a, p, nil)
}

func (p *Plan) CanResolve() bool { return !p.invalid && len(p.Conflicts) > 0 }

// An explicit decision is required for every existing host that differs.
// Check revisions even for retained records before committing any changes.
func (s *Store) ApplyResolved(ctx context.Context, a Actor, p Plan, useNew []bool) error {
	if (p.Blocked && !p.CanResolve()) || len(useNew) != len(p.Conflicts) {
		return ErrConflict
	}
	return storage.Write(ctx, s.db, func(tx *sql.Tx) error {
		for i, c := range p.Conflicts {
			if c.Old.Host != c.New.Host {
				return ErrConflict
			}
			cur, err := scan(tx.QueryRowContext(ctx, byKey, c.Old.Host))
			if err != nil || cur.Revision != c.Old.Revision {
				return ErrChanged
			}
			if useNew[i] {
				if err := changeTx(ctx, tx, a, "edit", c.New); err != nil {
					return err
				}
			}
		}
		for _, e := range p.unchanged {
			cur, err := scan(tx.QueryRowContext(ctx, byKey, e.Host))
			if err != nil || cur.Revision != e.Revision {
				return ErrChanged
			}
		}
		for _, e := range p.Add {
			if err := changeTx(ctx, tx, a, "add", e); err != nil {
				if errors.Is(err, ErrDuplicate) {
					return ErrChanged
				}
				return err
			}
		}
		return nil
	})
}
func (s *Store) Export(ctx context.Context) ([]byte, int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT host,verdict,name,note,revision FROM hosts ORDER BY host")
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var buf bytes.Buffer
	buf.WriteString("[\n")
	count := 0
	for rows.Next() {
		e, err := scan(rows)
		if err != nil {
			return nil, 0, err
		}
		e.Revision = ""
		b, err := json.Marshal(e)
		if err != nil {
			return nil, 0, err
		}
		if count > 0 {
			buf.WriteString(",\n")
		}
		buf.Write(b)
		count++
		if count > MaxRows || buf.Len() > MaxBatchBytes-3 {
			return nil, 0, errors.New("名单超过单个文件上限，请使用离线备份")
		}
	}
	if err = rows.Err(); err != nil {
		return nil, 0, err
	}
	buf.WriteString("\n]\n")
	return buf.Bytes(), count, nil
}
