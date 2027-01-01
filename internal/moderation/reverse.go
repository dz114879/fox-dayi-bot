package moderation

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/storage"
)

// Revoke always locates the latest effective case under the write lock.
// Exemptions are explicit reasons keyed by original removal action ID.
// A stale choice must never apply to a different case.
func (e *Engine) Revoke(ctx context.Context, p Principal, user ID, exemptions map[int64]string) (Report, error) {
	return e.RevokeIfLatest(ctx, p, user, 0, exemptions)
}
func (e *Engine) Latest(ctx context.Context, p Principal, user ID) (Report, error) {
	if p.Tier(e.Config) < config.Trusted {
		return Report{}, community.ErrDenied
	}
	c, err := scanCase(e.DB.QueryRowContext(ctx, "SELECT "+columns+" FROM cases WHERE user_id=? AND effective=1 ORDER BY created_ms DESC,id DESC LIMIT 1", user.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return Report{}, ErrNothing
	}
	if err != nil {
		return Report{}, err
	}
	if c.Source.Guild != p.Guild && p.Tier(e.Config) != config.Owner {
		return Report{}, community.ErrDenied
	}
	return e.report(ctx, c.ID)
}

// expected protects a confirmation screen from reversing a newer case.
func (e *Engine) RevokeIfLatest(ctx context.Context, p Principal, user ID, expected int64, exemptions map[int64]string) (Report, error) {
	tier := p.Tier(e.Config)
	if tier < config.Trusted || len(exemptions) > 0 && tier != config.Owner {
		return Report{}, community.ErrDenied
	}
	if user == 0 {
		return Report{}, community.ErrInvalid
	}
	for _, why := range exemptions {
		if strings.TrimSpace(why) == "" || utf8.RuneCountInString(why) > 1000 {
			return Report{}, community.ErrInvalid
		}
	}
	var c Case
	var original []Action
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		var occupied bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM target_locks WHERE user_id=?)", user.String()).Scan(&occupied); err != nil {
			return err
		}
		if occupied {
			return ErrLocked
		}
		var err error
		c, err = scanCase(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM cases WHERE user_id=? AND effective=1 ORDER BY created_ms DESC,id DESC LIMIT 1", user.String()))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNothing
		}
		if err != nil {
			return err
		}
		if c.Source.Guild != p.Guild && tier != config.Owner {
			return community.ErrDenied
		}
		if expected != 0 && c.ID != expected {
			return storage.ErrChanged
		}
		if c.Phase != "active" && c.Phase != "partial" {
			return storage.ErrChanged
		}
		if err = acquire(ctx, tx, user, c.ID); err != nil {
			return err
		}
		original, err = actions(ctx, tx, "case_id=? AND op='remove' AND state='done'", c.ID)
		if err != nil {
			return err
		}
		if len(original) == 0 {
			return ErrBasis
		}
		seen := 0
		now := e.Now().UnixMilli()
		for _, a := range original {
			if _, ok := exemptions[a.ID]; ok {
				seen++
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO role_actions(case_id,op,guild,role_id,state,changed_ms) VALUES(?,'restore',?,?,'planned',?)
     ON CONFLICT(case_id,op,guild,role_id) DO UPDATE SET state='planned',changed_ms=excluded.changed_ms WHERE state IN('failed','interrupted')`, c.ID, a.Guild.String(), a.Role.String(), now)
			if err != nil {
				return err
			}
		}
		if seen != len(exemptions) {
			return storage.ErrChanged
		}
		// Imported cases have no prior Fox deliveries. Bind the first reversal
		// to the explicit route of a known source, never to the operator's guild.
		if c.Mode == "legacy" && c.Reversal == 0 {
			c.ManagementGuild, _ = e.Config.Management(c.Source.Guild)
		}
		if err = storage.One(tx.ExecContext(ctx, `UPDATE cases SET phase='reversing',revoker=?,reversal=reversal+1,updated_ms=?,management_guild=? WHERE id=? AND phase=?`, p.User.String(), now, c.ManagementGuild.String(), c.ID, c.Phase)); err != nil {
			return err
		}
		// Fence a concurrent notification worker that already read the old
		// report. Only unclaimed success messages can be superseded.
		if _, err = tx.ExecContext(ctx, `UPDATE deliveries SET state='skipped',updated_ms=?,detail='已开始撤销'
		 WHERE scope=? AND (`+community.DMKindPredicate+` OR kind IN ('public','vote')) AND state='queued'`, now, scope(c.ID)); err != nil {
			return err
		}
		return audit(ctx, tx, c, p.User, "reverse", nil, c.Phase, "reversing", "按最近有效记录撤销", now)
	})
	if err != nil {
		return Report{}, err
	}
	c.Phase = "reversing"
	c.Reversal++
	err = func() error {
		defer e.guard(ctx, c)
		pending, err := actions(ctx, e.DB, "case_id=? AND op='restore' AND state='planned'", c.ID)
		if err == nil {
			for _, a := range pending {
				var why string
				for _, r := range original {
					if r.Guild == a.Guild && r.Role == a.Role {
						why = exemptions[r.ID]
						break
					}
				}
				if err = e.restore(ctx, c, p, a, why); err != nil {
					break
				}
			}
		}
		if err == nil {
			err = e.finish(ctx, c.ID, "restore")
		}
		return err
	}()
	if err != nil {
		e.Alert("restore_interrupted", c.ID)
	}
	wb, cancel := writeback(ctx)
	defer cancel()
	report, readErr := e.report(wb, c.ID)
	return report, errors.Join(err, readErr)
}
func (e *Engine) restore(ctx context.Context, c Case, p Principal, a Action, why string) error {
	var permanent string
	if _, ok := e.Config.Guilds[a.Guild]; !ok {
		permanent = "服务器已退出授权范围"
	} else {
		m, err := e.Platform.Member(ctx, a.Guild, c.Source.Author)
		switch {
		case err != nil || m.Bot:
			return e.setAction(ctx, a, "planned", "failed", "成员查询失败")
		case !m.Present:
			permanent = "成员已离服"
		case slices.Contains(m.Roles, a.Role):
			return e.setAction(ctx, a, "planned", "held", "已持有，无需恢复")
		default:
			exists, err := e.Platform.RoleExists(ctx, a.Guild, a.Role)
			if err != nil {
				return e.setAction(ctx, a, "planned", "failed", "角色查询失败")
			}
			if exists {
				return e.change(ctx, c, a)
			}
			permanent = "身份组已删除"
		}
	}
	if why == "" {
		return e.setAction(ctx, a, "planned", "failed", permanent)
	}
	return storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		now := e.Now().UnixMilli()
		if err := storage.One(tx.ExecContext(ctx, "UPDATE role_actions SET state='exempt',detail=?,changed_ms=? WHERE id=? AND state='planned'", permanent, now, a.ID)); err != nil {
			return err
		}
		return audit(ctx, tx, c, p.User, "exempt", &a, "planned", "exempt", permanent+" · "+why, now)
	})
}
