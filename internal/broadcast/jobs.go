// Package broadcast owns guild-local tasks, target policy and delivery history.
package broadcast

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/schedule"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/internal/view"
)

type ID = community.ID
type Principal = community.Principal
type Transport interface {
	community.Reader
	community.Sender
}

type Engine struct {
	Guilds   schedule.Guilds
	DB       *sql.DB
	Config   *config.Config
	Platform Transport
	Now      func() time.Time
	Wake     func()
	Alert    func(string, int64)
	// OnRun receives the job number and fixed labels, never targets or content.
	OnRun func(job int64, kind, status string)
}

func New(db *sql.DB, c *config.Config, p Transport) *Engine {
	return &Engine{DB: db, Config: c, Platform: p, Now: time.Now, Wake: func() {}, Alert: func(string, int64) {}}
}

type Spec struct {
	Targets []ID
	Body    string
	At      time.Time
	Period  time.Duration
	First   bool
}

type Job struct {
	ID, Revision  int64
	Guild, Author ID
	Signature     string
	Status        string
	Created       time.Time
	Spec
}

func Beijing(s string) (time.Time, error) {
	return time.ParseInLocation("2006-01-02 15:04", strings.TrimSpace(s), time.FixedZone("CST", 8*3600))
}

func (j Job) Render() string {
	return j.Body + "\n\n由 " + view.Text(j.Signature, 64) + " 配置的定时广播"
}

func Validate(s Spec, tier config.Tier, now time.Time) error {
	if tier < config.Trusted {
		return community.ErrDenied
	}
	if len(s.Targets) == 0 || len(s.Targets) > 100 || strings.TrimSpace(s.Body) == "" || view.Units(s.Body) > 1900 {
		return community.ErrInvalid
	}
	for i, target := range s.Targets {
		if target == 0 || slices.Contains(s.Targets[:i], target) {
			return community.ErrInvalid
		}
	}
	if s.Period == 0 {
		if s.First || s.At.UnixMilli() <= now.UnixMilli() {
			return errors.New("请输入未来的北京时间")
		}
	} else {
		minPeriod := 10 * time.Minute
		if tier == config.Owner {
			minPeriod = time.Minute
		}
		if s.Period < minPeriod || s.Period%time.Minute != 0 || !s.At.IsZero() {
			return fmt.Errorf("间隔须为整分钟，最少 %d 分钟", int(minPeriod/time.Minute))
		}
	}
	return nil
}

func (e *Engine) channel(ctx context.Context, g, ch ID) error {
	info, err := e.Platform.Channel(ctx, ch)
	if err != nil {
		return community.ErrUnavailable
	}
	if info.Missing || info.ID != ch || info.Guild != g {
		return community.ErrDenied
	}
	return nil
}
func (e *Engine) Allow(ctx context.Context, p Principal, ch ID, enabled bool) error {
	if p.Tier(e.Config) != config.Owner || ch == 0 {
		return community.ErrDenied
	}
	if enabled {
		if err := e.channel(ctx, p.Guild, ch); err != nil {
			return err
		}
		_, err := e.DB.ExecContext(ctx, "INSERT OR IGNORE INTO broadcast_allow VALUES(?,?)", p.Guild.String(), ch.String())
		return err
	}
	var affected []int64
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM broadcast_allow WHERE guild=? AND channel=?", p.Guild.String(), ch.String()); err != nil {
			return err
		}
		// A sending round has already passed the all-target check. Invalidate
		// the entire plan, but never rewrite an in-flight request's receipt.
		rows, err := tx.QueryContext(ctx, `UPDATE broadcasts SET status='paused',revision=revision+1
			WHERE guild=? AND author<>? AND status IN ('active','ended') AND EXISTS (
			 SELECT 1 FROM broadcast_runs r JOIN deliveries d ON d.scope='run/'||r.id
			 WHERE r.job=broadcasts.id AND r.status='sending' AND d.target=? AND d.kind='broadcast'
			 AND (r.revision=broadcasts.revision OR EXISTS (
			  SELECT 1 FROM deliveries q WHERE q.scope=d.scope AND q.state='queued'))
			) RETURNING id`, p.Guild.String(), e.Config.Owner.String(), ch.String())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			affected = append(affected, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range affected {
			if err := skipQueued(ctx, tx, id, e.Now(), "目标已移出白名单"); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && len(affected) > 0 {
		e.Wake()
		for _, id := range affected {
			e.Alert("broadcast-check", id)
		}
	}
	return err
}

func (e *Engine) Allowed(ctx context.Context, p Principal) ([]ID, error) {
	if p.Tier(e.Config) < config.Trusted {
		return nil, community.ErrDenied
	}
	rows, err := e.DB.QueryContext(ctx, "SELECT channel FROM broadcast_allow WHERE guild=? ORDER BY channel", p.Guild.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ID
	for rows.Next() {
		var id ID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		result = append(result, id)
	}
	return result, rows.Err()
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkTargets(ctx context.Context, q querier, p Principal, tier config.Tier, targets []ID) error {
	if tier == config.Owner {
		return nil
	}
	if tier < config.Trusted {
		return community.ErrDenied
	}
	for _, ch := range targets {
		var allowed int
		err := q.QueryRowContext(ctx, "SELECT count(*) FROM broadcast_allow WHERE guild=? AND channel=?", p.Guild.String(), ch.String()).Scan(&allowed)
		if err != nil {
			return err
		}
		if allowed != 1 {
			return community.ErrDenied
		}
	}
	return nil
}

func (e *Engine) verify(ctx context.Context, j Job) (Principal, error) {
	original, err := community.Current(ctx, e.Config, e.Platform, j.Guild, j.Author)
	if err != nil {
		return original, err
	}
	if original.Tier(e.Config) < config.Owner && j.Period > 0 && j.Period < 10*time.Minute {
		return original, community.ErrDenied
	}
	for _, ch := range j.Targets {
		if err = e.channel(ctx, j.Guild, ch); err != nil {
			return original, err
		}
	}
	return original, checkTargets(ctx, e.DB, original, original.Tier(e.Config), j.Targets)
}

const selectJob = `SELECT id,revision,guild,author,signature,targets,body,period_ms,due_ms,created_ms,status FROM broadcasts `

func scan(row interface{ Scan(...any) error }) (j Job, err error) {
	var targets string
	var period, due, created int64
	if err = row.Scan(&j.ID, &j.Revision, &j.Guild, &j.Author, &j.Signature, &targets, &j.Body, &period, &due, &created, &j.Status); err != nil {
		return
	}
	err = json.Unmarshal([]byte(targets), &j.Targets)
	j.Period = time.Duration(period) * time.Millisecond
	j.At = time.UnixMilli(due).UTC()
	j.Created = time.UnixMilli(created).UTC()
	if len(j.Targets) == 0 || j.Period < 0 || j.Author == 0 || j.Guild == 0 {
		return Job{}, community.ErrInvalid
	}
	return
}

func (e *Engine) Get(ctx context.Context, p Principal, id int64) (Job, error) {
	tier := p.Tier(e.Config)
	if tier < config.Trusted {
		return Job{}, community.ErrDenied
	}
	j, err := scan(e.DB.QueryRowContext(ctx, selectJob+"WHERE id=? AND guild=? AND status<>'deleted'", id, p.Guild.String()))
	if errors.Is(err, sql.ErrNoRows) || err == nil && tier != config.Owner && j.Author != p.User {
		return Job{}, community.ErrDenied
	}
	return j, err
}

func (e *Engine) List(ctx context.Context, p Principal, q string, page int) ([]Job, bool, error) {
	tier := p.Tier(e.Config)
	if tier < config.Trusted || page < 0 || page > 1000000 {
		return nil, false, community.ErrDenied
	}
	rows, err := e.DB.QueryContext(ctx, selectJob+`WHERE guild=? AND status<>'deleted' AND (? OR author=?) AND
  (instr(lower(body),lower(?))>0 OR instr(signature,?)>0) ORDER BY id DESC LIMIT 6 OFFSET ?`, p.Guild.String(), tier == config.Owner, p.User.String(), q, q, page*5)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		if len(jobs) == 5 {
			return jobs, true, nil
		}
		j, err := scan(rows)
		if err != nil {
			return nil, false, err
		}
		jobs = append(jobs, j)
	}
	return jobs, false, rows.Err()
}

// Cancellable only lists visible, unfinished jobs. The caller must fetch
// the job again and confirm the displayed revision before ending it.
func (e *Engine) Cancellable(ctx context.Context, p Principal, q string) ([]Job, error) {
	tier := p.Tier(e.Config)
	if tier < config.Trusted {
		return nil, community.ErrDenied
	}
	q = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(q), "#"))
	rows, err := e.DB.QueryContext(ctx, selectJob+`WHERE guild=? AND status IN ('active','paused') AND (? OR author=?)
  AND (instr(cast(id as text),?)=1 OR instr(lower(body),lower(?))>0)
  ORDER BY (cast(id as text)=?) DESC,id DESC LIMIT 25`, p.Guild.String(), tier == config.Owner, p.User.String(), q, q, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Job
	for rows.Next() {
		j, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, j)
	}
	return result, rows.Err()
}

func (e *Engine) Create(ctx context.Context, p Principal, s Spec) (Job, error) {
	now := e.Now()
	if err := Validate(s, p.Tier(e.Config), now); err != nil {
		return Job{}, err
	}
	j := Job{Guild: p.Guild, Author: p.User, Signature: p.Name, Status: "active", Revision: 1, Created: now, Spec: s}
	j.Targets = slices.Clone(s.Targets)
	if j.Signature == "" {
		j.Signature = p.User.String()
	}
	if s.Period > 0 {
		j.At = now.Add(s.Period)
	}
	original, err := e.verify(ctx, j)
	if err != nil {
		return Job{}, err
	}
	if err = Validate(s, original.Tier(e.Config), e.Now()); err != nil {
		return Job{}, err
	}
	targets, err := json.Marshal(j.Targets)
	if err != nil {
		return Job{}, err
	}
	err = storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if err := checkTargets(ctx, tx, original, original.Tier(e.Config), j.Targets); err != nil {
			return err
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO broadcasts(guild,author,signature,targets,body,period_ms,due_ms,created_ms,status)
  VALUES(?,?,?,?,?,?,?,?,'active')`, j.Guild.String(), j.Author.String(), j.Signature, string(targets), j.Body, j.Period.Milliseconds(), j.At.UnixMilli(), now.UnixMilli())
		if err != nil {
			return err
		}
		j.ID, err = r.LastInsertId()
		return err
	})
	if err != nil {
		return Job{}, err
	}
	e.Wake()
	if s.First {
		_, err = e.manual(ctx, j.ID, j.Revision, "first")
		if err != nil {
			return j, fmt.Errorf("广播 #%d 已创建，首发未完成，%w", j.ID, err)
		}
	}
	return j, nil
}

func skipQueued(ctx context.Context, tx *sql.Tx, id int64, now time.Time, reason string) error {
	_, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='skipped',detail=?,updated_ms=?
		WHERE kind='broadcast' AND state='queued' AND scope IN
		(SELECT 'run/'||id FROM broadcast_runs WHERE job=? AND status='sending')`, reason, now.UnixMilli(), id)
	return err
}

// Change references the exact revision shown to the operator. Resuming an
// interval keeps the old phase. Explicitly editing the interval resets it.
func (e *Engine) Change(ctx context.Context, p Principal, id, revision int64, op string, s Spec) error {
	j, err := e.Get(ctx, p, id)
	if err != nil {
		return err
	}
	if j.Revision != revision {
		return storage.ErrChanged
	}
	var original Principal
	switch op {
	case "pause":
		if j.Status != "active" {
			return storage.ErrChanged
		}
		j.Status = "paused"
	case "resume", "edit":
		if op == "resume" && j.Status != "paused" || j.Status == "ended" {
			return storage.ErrChanged
		}
		if op == "edit" {
			if s.First {
				return community.ErrInvalid
			}
			j.Targets = slices.Clone(s.Targets)
		}
		candidate := j
		if op == "edit" {
			candidate.Period = s.Period
		}
		original, err = e.verify(ctx, candidate)
		if err != nil {
			return err
		}
		now := e.Now()
		if op == "edit" {
			if err = Validate(s, original.Tier(e.Config), now); err != nil {
				return err
			}
			j.Body = s.Body
			if s.Period == 0 {
				j.At = s.At
			} else if s.Period != j.Period {
				j.At = now.Add(s.Period)
			}
			j.Period = s.Period
		} else {
			j.Status = "active"
		}
		if j.Status == "active" && !j.At.After(now) {
			if j.Period == 0 {
				j.Status = "ended"
			} else {
				j.At = nextAfter(j.At, j.Period, now)
			}
		}
	case "cancel":
		if j.Status != "active" && j.Status != "paused" {
			return storage.ErrChanged
		}
		j.Status = "ended"
	case "delete":
		j.Status = "deleted"
	default:
		return community.ErrInvalid
	}
	targets, err := json.Marshal(j.Targets)
	if err != nil {
		return err
	}
	err = storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if op == "edit" || op == "resume" {
			if err := checkTargets(ctx, tx, original, original.Tier(e.Config), j.Targets); err != nil {
				return err
			}
		}
		if err := storage.One(tx.ExecContext(ctx, `UPDATE broadcasts SET body=?,targets=?,period_ms=?,due_ms=?,status=?,revision=revision+1 WHERE id=? AND revision=?`,
			j.Body, string(targets), j.Period.Milliseconds(), j.At.UnixMilli(), j.Status, id, revision)); err != nil {
			return err
		}
		return skipQueued(ctx, tx, id, e.Now(), "任务已变更，跳过未发送目标")
	})
	if err == nil {
		e.Wake()
	}
	return err
}
