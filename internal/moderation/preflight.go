package moderation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/templates"
)

// Ready refuses moderation startup when the shared notice document is missing
// or invalid, or when pending work or queued notices lack a confirmable case
// snapshot. A review case with only role reconciliation left, such as an
// interrupted restoration of a pre-2.1 effective record, may proceed without
// an old notice so the Owner can resolve it.
func Ready(ctx context.Context, db *sql.DB) error {
	if err := templates.Ready(ctx, db); err != nil {
		return err
	}
	rows, err := db.QueryContext(ctx, `SELECT c.id,c.phase,c.notice FROM cases c WHERE
 phase IN ('waiting','preparing','executing')
 OR (c.phase='review' AND NOT EXISTS(SELECT 1 FROM role_actions a WHERE a.case_id=c.id AND a.op='restore' AND a.state='unknown'))
 OR EXISTS(SELECT 1 FROM role_actions a WHERE a.case_id=c.id AND a.op='remove' AND a.state IN ('planned','intent','unknown'))
 OR EXISTS(SELECT 1 FROM deliveries d WHERE d.scope='case/'||c.id AND (d.kind='public' OR `+community.DMKindPredicate+`) AND d.state='queued')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var blocked []string
	for rows.Next() {
		var id int64
		var phase string
		var raw sql.NullString
		var s templates.Snapshot
		if err := rows.Scan(&id, &phase, &raw); err != nil {
			return err
		}
		if !raw.Valid || json.Unmarshal([]byte(raw.String), &s) != nil ||
			strings.TrimSpace(s.Body) == "" || strings.TrimSpace(s.Verify) == "" || strings.TrimSpace(s.Appeal) == "" {
			blocked = append(blocked, fmt.Sprintf("#%d (%s)", id, phase))
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(blocked) > 0 {
		return fmt.Errorf("切换前请核对旧预约或待投递文案：%s", strings.Join(blocked, "、"))
	}
	return nil
}
