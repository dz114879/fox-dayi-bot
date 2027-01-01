// Package moderation coordinates the punishment, appointment and reversal
// workflows. Callers supply a current interaction principal and a verified source.
// Production Discord mutation adapters are deliberately separate from this engine.
package moderation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/schedule"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/templates"
)

type ID = community.ID
type Principal = community.Principal
type Mode string

const (
	Normal      Mode = "normal"
	Remote      Mode = "remote"
	Appointment Mode = "appointment"
)

var (
	ErrLocked    = errors.New("目标已有预约、执行或待核实记录")
	ErrDuplicate = errors.New("本次提交已处理")
	ErrConfirm   = errors.New("需要原操作者再次确认")
	ErrEvidence  = errors.New("缺少同一管理频道内的有效卡片和原生快照")
	ErrBasis     = errors.New("最近一次有效处罚缺少可核对的移除明细")
	ErrNothing   = errors.New("没有有效处罚")
)

type Engine struct {
	Guilds   schedule.Guilds
	DB       *sql.DB
	Config   *config.Config
	Platform community.Platform

	Now       func() time.Time
	Wake      func()
	WakeQueue func()
	Alert     func(string, int64)
	flushing  sync.Map
}

func New(db *sql.DB, c *config.Config, p community.Platform) (*Engine, error) {
	err := templates.Ready(context.Background(), db)
	if err != nil {
		return nil, err
	}
	return &Engine{DB: db, Config: c, Platform: p, Now: time.Now, Wake: func() {}, Alert: func(string, int64) {}}, nil
}
func (e *Engine) journal() community.Journal {
	return community.Journal{DB: e.DB, Sender: e.Platform, Now: e.Now}
}

type Request struct {
	Revision          int64
	Essay             string
	Choice            templates.Snapshot
	Weight            int
	Nonce             string // ID of the original interaction, stable through confirmation
	Actor             Principal
	Source            community.Message
	Mode              Mode
	ReasonKey, Custom string
	ConfirmedBy       ID
	Delay             string
}
type Case struct {
	Notice                              caseNotice
	Weight                              int
	ID                                  int64
	Source                              community.Message
	ManagementGuild                     ID
	Actor                               ID
	ActorName                           string
	Mode                                Mode
	Reason, ReasonKey                   string
	Scopes                              []community.Scope
	Phase                               string
	Effective                           bool
	Serial, CreatedMS, DueMS, UpdatedMS int64
	Origin                              string
	LegacyMessageLink                   string // Untrusted display hint; never part of Source or authorization.
	Reversal                            int
	Revoker                             ID
}
type Action struct {
	ID, CaseID    int64
	Op            string
	Guild, Role   ID
	State, Detail string
	ChangedMS     int64
	Attempt       int
}
type GuildResult struct {
	Guild       ID
	Op, Summary string
}
type Report struct {
	Case
	Actions    []Action
	Results    []GuildResult
	Deliveries []community.Result
	Count      int
}

var minutes = regexp.MustCompile(`^([1-9][0-9]{0,2})m$`)

func Delay(s string) (time.Duration, error) {
	if s == "1h" || s == "2h" {
		return time.ParseDuration(s)
	}
	m := minutes.FindStringSubmatch(s)
	if m != nil {
		n, _ := strconv.Atoi(m[1])
		if n <= 120 {
			return time.Duration(n) * time.Minute, nil
		}
	}
	return 0, errors.New("延迟请填 1m～120m、1h 或 2h")
}

// A new assignment cannot authorize writes to a different guild for an old case.
func (c Case) Management(cfg *config.Config) config.Guild {
	id, host := cfg.Management(c.Source.Guild)
	if id != c.ManagementGuild {
		return config.Guild{}
	}
	return host
}

func (e *Engine) prepare(ctx context.Context, r Request) (Case, error) {
	var c Case
	s, p := r.Source, r.Actor
	if p.Tier(e.Config) < config.Trusted || s.Guild != p.Guild {
		return c, community.ErrDenied
	}
	if s.Bot || s.Author == 0 || s.Channel == 0 || s.ID == 0 || strings.TrimSpace(r.Nonce) == "" || len(r.Nonce) > 128 {
		return c, community.ErrInvalid
	}
	if r.Weight == 0 {
		r.Weight = 1
	}
	if r.Weight != 1 && r.Weight != 2 {
		return c, community.ErrInvalid
	}
	cfg, err := templates.Load(ctx, e.DB)
	if err != nil {
		return c, err
	}
	if r.Essay == "" {
		r.Essay = "auto"
	}
	choice, err := cfg.Resolve(r.ReasonKey, r.Custom, r.Essay)
	if err != nil {
		return c, community.ErrInvalid
	}
	if r.Revision != 0 && (cfg.Revision != r.Revision || r.Choice != choice) {
		return c, storage.ErrChanged
	}
	now := e.Now()
	c = Case{Weight: r.Weight, Source: s, Actor: p.User, ActorName: p.Name, Mode: r.Mode, Reason: choice.Reason, Notice: caseNotice{Snapshot: choice}, ReasonKey: r.ReasonKey, Scopes: community.Scopes(e.Config, p.Guild), Phase: "executing", CreatedMS: now.UnixMilli(), Origin: "local"}
	c.ManagementGuild, _ = e.Config.Management(s.Guild)
	if c.ManagementGuild == 0 {
		return Case{}, community.ErrDenied
	}
	if r.Mode != Appointment && r.Delay != "" {
		return Case{}, community.ErrInvalid
	}
	switch r.Mode {
	case Normal:
		if r.ConfirmedBy != p.User {
			return Case{}, ErrConfirm
		}
	case Remote:
	case Appointment:
		d, err := Delay(r.Delay)
		if err != nil {
			return Case{}, err
		}
		c.DueMS = now.Add(d).UnixMilli()
		c.Phase = "preparing"
	default:
		return Case{}, community.ErrInvalid
	}
	return c, nil
}
func acquire(ctx context.Context, tx *sql.Tx, user ID, id int64) error {
	err := storage.One(tx.ExecContext(ctx, "INSERT INTO target_locks(user_id,case_id) VALUES(?,?) ON CONFLICT(user_id) DO NOTHING", user.String(), id))
	if errors.Is(err, storage.ErrChanged) {
		return ErrLocked
	}
	return err
}
func release(ctx context.Context, tx *sql.Tx, c Case) error {
	return storage.One(tx.ExecContext(ctx, "DELETE FROM target_locks WHERE user_id=? AND case_id=?", c.Source.Author.String(), c.ID))
}
func (e *Engine) Start(ctx context.Context, r Request) (Report, error) {
	c, err := e.prepare(ctx, r)
	if err != nil {
		return Report{}, err
	}
	scopes, err := json.Marshal(c.Scopes)
	if err != nil {
		return Report{}, err
	}
	raw, err := json.Marshal(c.Notice)
	if err != nil {
		return Report{}, err
	}
	s := c.Source
	err = storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if r.Revision != 0 {
			var rev int64
			if err := tx.QueryRowContext(ctx, "SELECT revision FROM notice_settings WHERE id=1").Scan(&rev); err != nil {
				return err
			}
			if rev != r.Revision {
				return storage.ErrChanged
			}
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO cases(user_id,user_name,actor,actor_name,guild,channel,message,mode,reason,reason_key,scopes,phase,created_ms,due_ms,updated_ms,request_id,management_guild,weight,notice)
   VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(request_id) DO NOTHING`, s.Author.String(), s.Name, c.Actor.String(), c.ActorName, s.Guild.String(), s.Channel.String(), s.ID.String(), string(c.Mode), c.Reason, c.ReasonKey, string(scopes), c.Phase, c.CreatedMS, c.DueMS, c.CreatedMS, r.Nonce, c.ManagementGuild.String(), c.Weight, string(raw))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrDuplicate
		}
		if c.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		if err = acquire(ctx, tx, s.Author, c.ID); err != nil {
			return err
		}
		if c.Mode == Appointment {
			return e.queueLogs(ctx, tx, c, "snapshot", "card")
		}
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	err = func() error {
		defer e.guard(ctx, c)
		if c.Mode == Appointment {
			return e.book(ctx, c)
		}
		return e.execute(ctx, c, false)
	}()
	if err != nil && !errors.Is(err, ErrEvidence) {
		e.Alert("case_interrupted", c.ID)
	}
	wb, cancel := writeback(ctx)
	defer cancel()
	report, readErr := e.report(wb, c.ID)
	return report, errors.Join(err, readErr)
}

const columns = `coalesce(notice,'{}'),weight,id,user_id,user_name,actor,actor_name,guild,channel,message,mode,reason,reason_key,scopes,phase,effective,serial,created_ms,due_ms,updated_ms,source,reversal,revoker,coalesce(management_guild,guild),
 CASE WHEN mode='legacy' AND json_valid(legacy) THEN coalesce(json_extract(legacy,'$.original_message_link'),'') ELSE '' END`
const actionColumns = `id,case_id,op,guild,role_id,state,detail,changed_ms,attempt`

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}
type scanner interface{ Scan(...any) error }

func scanCase(s scanner) (Case, error) {
	var c Case
	var scopes, raw string
	err := s.Scan(&raw, &c.Weight, &c.ID, &c.Source.Author, &c.Source.Name, &c.Actor, &c.ActorName, &c.Source.Guild, &c.Source.Channel, &c.Source.ID, &c.Mode, &c.Reason, &c.ReasonKey, &scopes, &c.Phase, &c.Effective, &c.Serial, &c.CreatedMS, &c.DueMS, &c.UpdatedMS, &c.Origin, &c.Reversal, &c.Revoker, &c.ManagementGuild, &c.LegacyMessageLink)
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &c.Notice); err != nil {
			return c, err
		}
		err = json.Unmarshal([]byte(scopes), &c.Scopes)
	}
	return c, err
}
func load(ctx context.Context, q queryer, id int64) (Case, error) {
	return scanCase(q.QueryRowContext(ctx, "SELECT "+columns+" FROM cases WHERE id=?", id))
}
func cases(ctx context.Context, q queryer, filter string, args ...any) ([]Case, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+columns+" FROM cases WHERE "+filter, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Case
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func actions(ctx context.Context, q queryer, filter string, args ...any) ([]Action, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+actionColumns+" FROM role_actions WHERE "+filter+" ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Action
	for rows.Next() {
		var a Action
		if err = rows.Scan(&a.ID, &a.CaseID, &a.Op, &a.Guild, &a.Role, &a.State, &a.Detail, &a.ChangedMS, &a.Attempt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func (e *Engine) report(ctx context.Context, id int64) (Report, error) {
	c, err := load(ctx, e.DB, id)
	r := Report{Case: c}
	if err != nil {
		return r, err
	}
	if r.Actions, err = actions(ctx, e.DB, "case_id=?", id); err != nil {
		return r, err
	}
	if err = e.DB.QueryRowContext(ctx, "SELECT coalesce(sum(weight),0) FROM cases WHERE user_id=? AND effective=1", c.Source.Author.String()).Scan(&r.Count); err != nil {
		return r, err
	}
	rows, err := e.DB.QueryContext(ctx, "SELECT guild,op,summary FROM case_results WHERE case_id=? ORDER BY op,guild", id)
	if err != nil {
		return r, err
	}
	for rows.Next() {
		var g GuildResult
		if err = rows.Scan(&g.Guild, &g.Op, &g.Summary); err != nil {
			rows.Close()
			return r, err
		}
		r.Results = append(r.Results, g)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return r, err
	}
	rows, err = e.DB.QueryContext(ctx, "SELECT kind,target,state,remote_id,detail FROM deliveries WHERE scope=? ORDER BY kind,target", scope(id))
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var d community.Result
		if err = rows.Scan(&d.Kind, &d.Target, &d.Outcome, &d.Remote, &d.Detail); err != nil {
			return r, err
		}
		if d.Outcome == "intent" {
			d.Outcome = community.Unknown
		}
		r.Deliveries = append(r.Deliveries, d)
	}
	return r, rows.Err()
}
func scope(id int64) string { return fmt.Sprintf("case/%d", id) }
func (e *Engine) Detail(ctx context.Context, p Principal, id int64) (Report, error) {
	if p.Tier(e.Config) < config.Trusted {
		return Report{}, community.ErrDenied
	}
	return e.report(ctx, id)
}

type HistoryPage struct {
	Cases                             []Case
	Total, Effective, Active, Revoked int
	Waiting                           *Case
}

func (e *Engine) History(ctx context.Context, p Principal, u ID, offset, limit int) (HistoryPage, error) {
	return e.Timeline(ctx, p, u, "all", offset, limit)
}
func (e *Engine) Timeline(ctx context.Context, p Principal, u ID, filter string, offset, limit int) (HistoryPage, error) {
	var page HistoryPage
	if p.Tier(e.Config) < config.Trusted {
		return page, community.ErrDenied
	}
	if u == 0 || offset < 0 || limit < 1 || limit > 100 {
		return page, community.ErrInvalid
	}
	cond := map[string]string{"all": "1", "active": "(effective=1 OR phase='revoked')", "scheduled": "mode='appointment'"}[filter]
	if cond == "" {
		return page, community.ErrInvalid
	}
	tx, err := e.DB.BeginTx(ctx, nil)
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FILTER(WHERE "+cond+"),coalesce(sum(weight*effective),0),coalesce(sum(effective),0),count(*) FILTER(WHERE phase='revoked') FROM cases WHERE user_id=?", u.String()).Scan(&page.Total, &page.Effective, &page.Active, &page.Revoked); err != nil {
		return page, err
	}
	waiting, err := cases(ctx, tx, "user_id=? AND phase='waiting' LIMIT 1", u.String())
	if err != nil {
		return page, err
	}
	if len(waiting) > 0 {
		page.Waiting = &waiting[0]
	}
	page.Cases, err = cases(ctx, tx, "user_id=? AND "+cond+" ORDER BY created_ms DESC,id DESC LIMIT ? OFFSET ?", u.String(), limit, offset)
	return page, err
}
func audit(ctx context.Context, tx *sql.Tx, c Case, actor ID, kind string, a *Action, before, after, why string, at int64) error {
	var id any
	if a != nil {
		id = a.ID
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO case_audit(case_id,actor,action,action_id,before_state,after_state,reason,at_ms) VALUES(?,?,?,?,?,?,?,?)`, c.ID, actor.String(), kind, id, before, after, why, at)
	return err
}
