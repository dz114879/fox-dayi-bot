package moderation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/storage"
)

func guildResult(ctx context.Context, tx *sql.Tx, id int64, op string, g ID, status string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO case_results(case_id,op,guild,summary) VALUES(?,?,?,?)
 ON CONFLICT(case_id,op,guild) DO UPDATE SET summary=excluded.summary`, id, op, g.String(), status)
	return err
}

// DisplayNames is for presentation only. Missing names must never change
// authorization, the planned role IDs, or the result of a role operation.
func (e *Engine) DisplayNames(ctx context.Context, guild ID) map[ID]string {
	if _, ok := e.Config.Guilds[guild]; !ok {
		return nil
	}
	if reader, ok := e.Platform.(interface {
		Labels(context.Context, ID) map[ID]string
	}); ok {
		return reader.Labels(ctx, guild)
	}
	return nil
}

// Record every intended change together before the first remote request.
func (e *Engine) plan(ctx context.Context, c Case, scopes []community.Scope) error {
	type group struct {
		guild  ID
		status string
		held   []ID
	}
	c.Notice.Labels = map[ID]string{}
	groups := make([]group, 0, len(scopes))
	for _, s := range scopes {
		g := group{guild: s.Guild}
		m, err := e.Platform.Member(ctx, s.Guild, c.Source.Author)
		switch {
		case err != nil:
			g.status = "读取失败"
		case !m.Present:
			g.status = "不在服"
		case m.Bot:
			g.status = "机器人已跳过"
		default:
			for _, r := range s.Roles {
				if slices.Contains(m.Roles, r) {
					g.held = append(g.held, r)
				}
			}
			g.status = "无可移除身份组"
			if len(g.held) > 0 {
				g.status = "待执行"
			}
		}
		if names := e.DisplayNames(ctx, s.Guild); names != nil {
			c.Notice.Labels[s.Guild] = names[s.Guild]
			for _, id := range g.held {
				c.Notice.Labels[id] = names[id]
			}
		}
		groups = append(groups, g)
	}
	return storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		raw, err := json.Marshal(c.Notice)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE cases SET notice=? WHERE id=?", string(raw), c.ID); err != nil {
			return err
		}
		for _, g := range groups {
			if err := guildResult(ctx, tx, c.ID, "remove", g.guild, g.status); err != nil {
				return err
			}
			for _, r := range g.held {
				if _, err := tx.ExecContext(ctx, `INSERT INTO role_actions(case_id,op,guild,role_id,state,detail,changed_ms) VALUES(?,'remove',?,?,'planned','执行前持有',?)`, c.ID, g.guild.String(), r.String(), e.Now().UnixMilli()); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// A confirmed removal counts immediately, independently of final notifications.
// Failed legacy records keep their serials but do not advance the sequence.
func confirmRemoval(ctx context.Context, tx *sql.Tx, id, now int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE cases SET effective=1, updated_ms=?,
 serial=CASE WHEN serial=0 THEN (SELECT COALESCE(MAX(prior.serial),0)+1 FROM cases AS prior
   WHERE prior.user_id=cases.user_id AND prior.phase<>'failed') ELSE serial END
 WHERE id=? AND effective=0`, now, id)
	return err
}

func (e *Engine) setAction(ctx context.Context, a Action, from, state, detail string) error {
	return storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		now := e.Now().UnixMilli()
		if err := storage.One(tx.ExecContext(ctx, "UPDATE role_actions SET state=?,detail=?,changed_ms=? WHERE id=? AND state=? AND attempt=?", state, detail, now, a.ID, from, a.Attempt)); err != nil {
			return err
		}
		if a.Op == "remove" && state == "done" {
			return confirmRemoval(ctx, tx, a.CaseID, now)
		}
		return nil
	})
}
func (e *Engine) change(ctx context.Context, c Case, a Action) error {
	res, err := e.DB.ExecContext(ctx, "UPDATE role_actions SET state='intent',attempt=attempt+1,changed_ms=? WHERE id=? AND state='planned' AND attempt=?", e.Now().UnixMilli(), a.ID, a.Attempt)
	if err = storage.One(res, err); err != nil {
		return err
	}
	a.Attempt++
	out := e.Platform.ChangeRole(ctx, community.Change{CaseID: c.ID, ActionID: a.ID, Attempt: a.Attempt, Guild: a.Guild, User: c.Source.Author, Role: a.Role, Restore: a.Op == "restore"})
	if out != community.Failed && out != community.Done {
		out = community.Unknown
	}
	reason := "执行前持有"
	if a.Op == "restore" {
		reason = "恢复前缺失"
	}
	if err = e.setAction(ctx, a, "intent", string(out), reason); err != nil {
		e.Alert("role_writeback", c.ID)
		// Leave the intent for the bounded guard. Further role writes stop here.
		return err
	}
	return nil
}
func (e *Engine) execute(ctx context.Context, c Case, scheduled bool) error {
	scopes := c.Scopes
	if scheduled {
		if len(c.Management(e.Config).Logs) == 0 {
			e.Alert("log_missing", c.ID)
			return e.stopAppointment(ctx, c, "留证服务器已变更或不可用，未执行处罚")
		}
		if _, err := community.Current(ctx, e.Config, e.Platform, c.Source.Guild, c.Actor); err != nil {
			e.Alert("appointment_permission", c.ID)
			return e.stopAppointment(ctx, c, "创建者资格未通过复核")
		}
		scopes = community.Intersect(scopes, community.Scopes(e.Config, c.Source.Guild))
	}
	if err := e.plan(ctx, c, scopes); err != nil {
		return err
	}
	todo, err := actions(ctx, e.DB, "case_id=? AND op='remove' AND state='planned'", c.ID)
	if err != nil {
		return err
	}
	for _, a := range todo {
		if err = e.change(ctx, c, a); err != nil {
			return err
		}
	}
	return e.finish(ctx, c.ID, "remove")
}

func actionStatus(a Action) string {
	label := map[string]string{"done": "已完成", "unknown": "待核实", "failed": "失败", "interrupted": "中断未执行", "held": "已持有", "exempt": "已豁免"}[a.State]
	if label == "" {
		return "待执行"
	}
	return label
}
func summary(list []Action) string {
	var parts []string
	for _, a := range list {
		parts = append(parts, fmt.Sprintf("%d %s", a.Role, actionStatus(a)))
	}
	return strings.Join(parts, "，")
}

// Settle the batch only after every action has a recorded outcome.
func (e *Engine) settle(ctx context.Context, tx *sql.Tx, c Case, op string) error {
	list, err := actions(ctx, tx, "case_id=? AND op=?", c.ID, op)
	if err != nil {
		return err
	}
	groups := map[ID][]Action{}
	var done, unknown int
	for _, a := range list {
		groups[a.Guild] = append(groups[a.Guild], a)
		switch a.State {
		case "unknown":
			unknown++
		case "done", "held", "exempt":
			done++
		case "planned", "intent":
			return storage.ErrChanged
		}
	}
	for g, rows := range groups {
		if err = guildResult(ctx, tx, c.ID, op, g, summary(rows)); err != nil {
			return err
		}
	}
	phase := "review"
	if op == "remove" {
		// Owner reconciliation or recovery of an older interrupted batch can
		// be the first confirmation visible to the case.
		if done > 0 && !c.Effective {
			if err = confirmRemoval(ctx, tx, c.ID, e.Now().UnixMilli()); err != nil {
				return err
			}
			c.Effective = true
		}
		if unknown == 0 {
			phase = "failed"
			if c.Effective {
				phase = "active"
			}
		}
	} else if unknown == 0 {
		phase = "partial"
		if len(list) > 0 && done == len(list) {
			phase = "revoked"
			c.Effective = false
		}
	}
	if err = storage.One(tx.ExecContext(ctx, `UPDATE cases SET phase=?,effective=?,updated_ms=? WHERE id=? AND phase=?`, phase, c.Effective, e.Now().UnixMilli(), c.ID, c.Phase)); err != nil {
		return err
	}
	resolved := c.Phase == "review"
	c.Phase = phase
	if !resolved || phase != "review" {
		if err = e.queueResult(ctx, tx, c, op, resolved); err != nil {
			return err
		}
	}
	if phase != "review" {
		return release(ctx, tx, c)
	}
	return nil
}
func (e *Engine) finish(ctx context.Context, id int64, op string) error {
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		c, err := load(ctx, tx, id)
		if err != nil {
			return err
		}
		if op == "remove" && c.Phase != "executing" || op == "restore" && c.Phase != "reversing" {
			return storage.ErrChanged
		}
		return e.settle(ctx, tx, c, op)
	})
	if err != nil {
		return err
	}
	return e.flush(ctx, id)
}
func (e *Engine) Pending(ctx context.Context, p Principal) ([]Action, error) {
	if p.Tier(e.Config) != config.Owner {
		return nil, community.ErrDenied
	}
	return actions(ctx, e.DB, "state='unknown' AND case_id IN (SELECT id FROM cases WHERE phase='review')")
}
func (e *Engine) Resolve(ctx context.Context, p Principal, action Action, applied bool, basis string) (Report, error) {
	if p.Tier(e.Config) != config.Owner {
		return Report{}, community.ErrDenied
	}
	basis = strings.TrimSpace(basis)
	if basis == "" || utf8.RuneCountInString(basis) > 1000 {
		return Report{}, community.ErrInvalid
	}
	state := "failed"
	if applied {
		state = "done"
	}
	var a Action
	var final bool
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		// A retried restoration reuses its row, but not its attempt number.
		items, err := actions(ctx, tx, "id=? AND attempt=? AND state='unknown'", action.ID, action.Attempt)
		if err != nil {
			return err
		}
		if len(items) != 1 {
			return storage.ErrChanged
		}
		a = items[0]
		c, err := load(ctx, tx, a.CaseID)
		if err != nil {
			return err
		}
		if c.Phase != "review" {
			return storage.ErrChanged
		}
		now := e.Now().UnixMilli()
		if err = storage.One(tx.ExecContext(ctx, "UPDATE role_actions SET state=?,detail=? WHERE id=? AND state='unknown'", state, "Owner 已核实", a.ID)); err != nil {
			return err
		}
		basis = fmt.Sprintf("第 %d 次尝试 · %s", a.Attempt, basis)
		if err = audit(ctx, tx, c, p.User, "resolve", &a, "unknown", state, basis, now); err != nil {
			return err
		}
		if err = e.settle(ctx, tx, c, a.Op); err != nil {
			return err
		}
		c, err = load(ctx, tx, c.ID)
		final = c.Phase != "review"
		return err
	})
	if err != nil {
		return Report{}, err
	}
	if final {
		err = e.flush(ctx, a.CaseID)
	}
	result, readErr := e.report(ctx, a.CaseID)
	return result, errors.Join(err, readErr)
}
