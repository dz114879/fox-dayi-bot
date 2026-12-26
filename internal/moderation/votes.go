package moderation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/storage"
)

type Vote struct {
	CaseID                         int64
	Guild, Channel, Message, Panel ID
	State                          string
	Yes                            int
}

func getVote(ctx context.Context, q queryer, id int64) (Vote, error) {
	var v Vote
	err := q.QueryRowContext(ctx, `SELECT case_id,guild,channel,message,panel_id,state,(SELECT count(*) FROM ballots WHERE case_id=v.case_id AND approve=1) FROM votes v WHERE case_id=?`, id).Scan(&v.CaseID, &v.Guild, &v.Channel, &v.Message, &v.Panel, &v.State, &v.Yes)
	return v, err
}
func (e *Engine) VoteStatus(ctx context.Context, p Principal, id int64) (Vote, error) {
	if p.Tier(e.Config) < config.Trusted {
		return Vote{}, community.ErrDenied
	}
	v, err := getVote(ctx, e.DB, id)
	if err == nil && v.Guild != p.Guild {
		return Vote{}, community.ErrDenied
	}
	return v, err
}
func (e *Engine) Cast(ctx context.Context, p Principal, id int64, channel, panel ID, approve bool) (Vote, error) {
	if p.Tier(e.Config) < config.Trusted {
		return Vote{}, community.ErrDenied
	}
	// The interaction is authorized in the panel guild. A delegated panel
	// cannot act for an unavailable source or a withdrawn assignment.
	var active []string
	if e.Guilds != nil {
		active = e.Guilds()
	}
	var v Vote
	var c Case
	var deleting bool
	err := storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		var err error
		v, err = getVote(ctx, tx, id)
		if err != nil {
			return err
		}
		if v.Guild != p.Guild || v.Channel != channel || v.Panel != panel {
			return community.ErrDenied
		}
		if v.State != "pending" {
			return storage.ErrChanged
		}
		c, err = load(ctx, tx, id)
		if err != nil {
			return err
		}
		if c.Source.Channel == 0 || v.Message == 0 || c.Source.ID != v.Message || c.ManagementGuild != v.Guild || c.Management(e.Config).Vote != v.Channel {
			return storage.ErrChanged
		}
		if c.Source.Guild != v.Guild && e.Guilds != nil && !slices.Contains(active, c.Source.Guild.String()) {
			return community.ErrUnavailable
		}
		err = storage.One(tx.ExecContext(ctx, `INSERT INTO ballots(case_id,user_id,approve) VALUES(?,?,?) ON CONFLICT DO NOTHING`, id, p.User.String(), approve))
		if errors.Is(err, storage.ErrChanged) {
			return ErrDuplicate
		}
		if err != nil {
			return err
		}
		if approve {
			v.Yes++
		}
		if !approve {
			v.State = "vetoed"
		} else if v.Yes >= 2 {
			v.State = "deleting"
			deleting = true
		} else {
			return nil
		}
		if v.State == "vetoed" {
			if err = e.queue(ctx, tx, id, "edit_vote", v.Channel); err != nil {
				return err
			}
		}
		return storage.One(tx.ExecContext(ctx, "UPDATE votes SET state=? WHERE case_id=? AND state='pending'", v.State, id))
	})
	if err != nil {
		return Vote{}, err
	}
	if !deleting {
		if v.State == "vetoed" {
			return v, e.flush(ctx, id)
		}
		return v, nil
	}
	// Only this claimant can issue the delete. Even an interruption before the
	// request is handled as uncertain and never results in a second delete.
	result, err := e.journal().Send(ctx, scope(c.ID), v.Message, community.Delivery{Kind: "delete_original", CaseID: c.ID, Source: c.Source, Guild: c.Source.Guild, Channel: c.Source.Channel, Message: v.Message})
	v.State = "unknown"
	if err == nil {
		switch result.Outcome {
		case community.Done:
			v.State = "deleted"
		case community.Failed:
			v.State = "failed"
		}
	}
	wb, cancel := writeback(ctx)
	defer cancel()
	updateErr := storage.Write(wb, e.DB, func(tx *sql.Tx) error {
		if err := storage.One(tx.ExecContext(wb, "UPDATE votes SET state=? WHERE case_id=? AND state='deleting'", v.State, id)); err != nil {
			return err
		}
		return e.queue(wb, tx, id, "edit_vote", v.Channel)
	})
	if updateErr != nil {
		v.State = "unknown"
	}
	if v.State != "deleted" {
		e.Alert("delete_"+v.State, id)
	}
	if updateErr == nil {
		err = errors.Join(err, e.flush(ctx, id))
	}
	return v, errors.Join(err, updateErr)
}

func (v Vote) Description() string {
	state := map[string]string{"pending": "等待下一票", "vetoed": "已否决，保留原文", "deleting": "删除请求处理中", "deleted": "已删除原消息", "failed": "删除失败", "unknown": "删除结果待核对"}[v.State]
	return fmt.Sprintf("记录 #%d · 同意 %d 票 · %s", v.CaseID, v.Yes, state)
}
