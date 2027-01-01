package community

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"fox-dayi-bot/internal/storage"
)

// DMKindPredicate conservatively fences every persisted direct-message kind,
// including malformed values. Dispatch still validates each kind with DMPart.
const DMKindPredicate = `(kind='dm' OR kind GLOB 'dm_*')`

// DMPartKind returns the canonical persisted kind for a 1-based direct-message
// part. Part one is "dm"; later parts are "dm_0002", "dm_0003", ...
func DMPartKind(part int) (string, bool) {
	if part < 1 {
		return "", false
	}
	if part == 1 {
		return "dm", true
	}
	return fmt.Sprintf("dm_%04d", part), true
}

// DMPart parses only canonical direct-message part kinds produced by
// DMPartKind. Non-canonical spellings such as "dm_0001" or "dm_2" are rejected.
func DMPart(kind string) (int, bool) {
	if kind == "dm" {
		return 1, true
	}
	suffix, ok := strings.CutPrefix(kind, "dm_")
	if !ok {
		return 0, false
	}
	part, err := strconv.Atoi(suffix)
	if err != nil || part < 2 {
		return 0, false
	}
	canonical, ok := DMPartKind(part)
	if !ok || canonical != kind {
		return 0, false
	}
	return part, true
}

type Journal struct {
	DB     *sql.DB
	Sender Sender
	Now    func() time.Time
}

type Result struct {
	Target  ID
	Kind    string
	Outcome Outcome
	Remote  ID
	Reused  bool
	Detail  string
}

func (j Journal) Record(ctx context.Context, scope, kind string, target ID) (Result, error) {
	r := Result{Target: target, Kind: kind, Reused: true}
	err := j.DB.QueryRowContext(ctx, `SELECT state,remote_id,detail FROM deliveries WHERE scope=? AND kind=? AND target=?`, scope, kind, target.String()).Scan(&r.Outcome, &r.Remote, &r.Detail)
	if r.Outcome == "intent" {
		r.Outcome = Unknown
	}
	return r, err
}

// Send first commits the unique intent, then releases the DB connection
// before entering the external API. Reusing a key never repeats the request.
func (j Journal) Send(ctx context.Context, scope string, target ID, d Delivery) (Result, error) {
	return j.send(ctx, scope, target, d, false)
}

// SendQueued can only claim a pre-existing, unattempted item. A stale worker
// cannot create an unintended new request by reusing this method.
func (j Journal) SendQueued(ctx context.Context, scope string, target ID, d Delivery) (Result, error) {
	return j.send(ctx, scope, target, d, true)
}

func (j Journal) send(ctx context.Context, scope string, target ID, d Delivery, queued bool) (Result, error) {
	r := Result{Target: target, Kind: d.Kind, Outcome: Failed}
	if scope == "" || target == 0 || d.Kind == "" || j.Sender == nil {
		return r, ErrInvalid
	}
	var insert sql.Result
	var err error
	if queued {
		insert, err = j.DB.ExecContext(ctx, `UPDATE deliveries SET state='intent',updated_ms=? WHERE scope=? AND kind=? AND target=? AND state='queued'`, j.Now().UnixMilli(), scope, d.Kind, target.String())
	} else {
		insert, err = j.DB.ExecContext(ctx, `INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES(?,?,?,'intent',?) ON CONFLICT DO NOTHING`, scope, d.Kind, target.String(), j.Now().UnixMilli())
	}
	if err != nil {
		return r, err
	}
	if n, err := insert.RowsAffected(); err != nil {
		return r, err
	} else if n == 0 {
		return j.Record(ctx, scope, d.Kind, target)
	}
	receipt := j.Sender.Deliver(ctx, d)
	switch receipt.Outcome {
	case Done, Failed:
		r.Outcome = receipt.Outcome
	default:
		r.Outcome = Unknown
	}
	if d.Kind == "snapshot" && r.Outcome == Done && !receipt.Snapshot {
		r.Outcome = Failed
	}
	r.Remote = receipt.ID
	if err = storage.One(j.DB.ExecContext(ctx, `UPDATE deliveries SET state=?,remote_id=?,updated_ms=? WHERE scope=? AND kind=? AND target=? AND state='intent'`, string(r.Outcome), r.Remote.String(), j.Now().UnixMilli(), scope, d.Kind, target.String())); err != nil {
		r.Outcome = Unknown
		return r, errors.New("投递后写回中断，结果待核对")
	}
	return r, nil
}

// RecoverWorkers only touches the scopes enabled for this service. Collect
// identifiers before invoking the reporter: it may also write to SQLite.
func RecoverWorkers(ctx context.Context, db *sql.DB, broadcasts, moderation bool, alert func(string, int64)) error {
	rows, err := db.QueryContext(ctx, `UPDATE deliveries SET state='unknown',detail='上次投递中断，结果待核对'
 WHERE state='intent' AND ((? AND scope LIKE 'run/%') OR (? AND (scope LIKE 'case/%' OR scope LIKE 'notice/%')) OR (? AND ?)) RETURNING scope`, broadcasts, moderation, broadcasts, moderation)
	if err != nil {
		return err
	}
	scopes := map[string]bool{}
	for rows.Next() {
		var s string
		if err = rows.Scan(&s); err != nil {
			rows.Close()
			return err
		}
		scopes[s] = true
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for s := range scopes {
		var id int64
		switch {
		case strings.HasPrefix(s, "notice/"):
			continue // Configuration changes are reported in Discord, not the alert webhook.
		case strings.HasPrefix(s, "case/"):
			id, _ = strconv.ParseInt(strings.TrimPrefix(s, "case/"), 10, 64)
			alert("delivery_unknown", id)
		case strings.HasPrefix(s, "run/"):
			if err = db.QueryRowContext(ctx, "SELECT job FROM broadcast_runs WHERE id=?", strings.TrimPrefix(s, "run/")).Scan(&id); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			alert("broadcast-unknown", id)
		default:
			alert("delivery_unknown", 0)
		}
	}
	return nil
}
