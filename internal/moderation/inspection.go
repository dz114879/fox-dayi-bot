package moderation

import (
	"context"
	"database/sql"
	"errors"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
)

// Review evidence is fetched only for the current Owner.
type AuditEntry struct {
	Actor                         ID
	Action, Before, After, Reason string
	ActionID, AtMS                int64
}
type Inspection struct {
	Report
	Vote  *Vote
	Audit []AuditEntry
}

func (e *Engine) Inspect(ctx context.Context, p Principal, id int64) (Inspection, error) {
	var info Inspection
	if p.Tier(e.Config) < config.Trusted {
		return info, community.ErrDenied
	}
	r, err := e.report(ctx, id)
	if err != nil {
		return info, err
	}
	info.Report = r
	v, err := getVote(ctx, e.DB, id)
	if err == nil {
		info.Vote = &v
	} else if !errors.Is(err, sql.ErrNoRows) {
		return info, err
	}
	if p.Tier(e.Config) != config.Owner {
		return info, nil
	}
	rows, err := e.DB.QueryContext(ctx, `SELECT actor,action,coalesce(action_id,0),before_state,after_state,reason,at_ms FROM case_audit WHERE case_id=? ORDER BY id DESC`, id)
	if err != nil {
		return info, err
	}
	defer rows.Close()
	for rows.Next() {
		var a AuditEntry
		if err = rows.Scan(&a.Actor, &a.Action, &a.ActionID, &a.Before, &a.After, &a.Reason, &a.AtMS); err != nil {
			return info, err
		}
		info.Audit = append(info.Audit, a)
	}
	return info, rows.Err()
}

type Issue struct {
	ID                                  int64
	Phase                               string
	Pending, Unknown, Failed            int
	VoteUnknown, Residual, MissingPanel bool
}

// Use a keyset so a new incident does not shift the older pages. Retain
// historical failures for audit even after role reconciliation has finished.
func (e *Engine) Issues(ctx context.Context, p Principal, before int64) ([]Issue, bool, error) {
	if p.Tier(e.Config) != config.Owner {
		return nil, false, community.ErrDenied
	}
	if before < 0 {
		return nil, false, community.ErrInvalid
	}
	const limit = 15
	rows, err := e.DB.QueryContext(ctx, `WITH records(id,phase,pending,uncertain,failed,vote_unknown,residual,missing_panel) AS (
 SELECT c.id,c.phase,
 coalesce(sum(d.state='queued'),0),coalesce(sum(d.state IN('unknown','intent')),0),
 coalesce(sum(d.state='failed'),0),coalesce(v.state='unknown',0),
 coalesce(max(c.mode='appointment' AND c.phase IN ('canceled','failed') AND d.kind IN ('snapshot','card')
  AND d.remote_id<>'0' AND NOT EXISTS(
   SELECT 1 FROM deliveries z WHERE z.scope=d.scope AND z.kind='clear_'||d.kind AND z.target=d.target AND z.state='done')),0),
 coalesce(max(d.kind='vote' AND d.state='done' AND v.case_id IS NULL),0)
 FROM cases c LEFT JOIN deliveries d ON d.scope='case/'||c.id LEFT JOIN votes v ON v.case_id=c.id
 WHERE (?=0 OR c.id<?) GROUP BY c.id
)
 SELECT * FROM records WHERE phase='review' OR pending+uncertain+failed+vote_unknown+residual+missing_panel>0
 ORDER BY id DESC LIMIT ?`, before, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var result []Issue
	for rows.Next() {
		var v Issue
		if err = rows.Scan(&v.ID, &v.Phase, &v.Pending, &v.Unknown, &v.Failed, &v.VoteUnknown, &v.Residual, &v.MissingPanel); err != nil {
			return nil, false, err
		}
		result = append(result, v)
	}
	return result[:min(limit, len(result))], len(result) > limit, rows.Err()
}
