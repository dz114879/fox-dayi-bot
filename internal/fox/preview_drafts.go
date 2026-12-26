package fox

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"fox-dayi-bot/internal/broadcast"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/internal/view"
)

// Private previews are intentionally outside broadcasts and broadcast_runs.
// The scheduler cannot send them if real broadcasting is enabled later.
type previewDraft struct {
	ID                  int64
	Body, When, Targets string
}

func (a *App) saveDraft(ctx context.Context, who caller, spec broadcast.Spec, extra string) reply {
	if !a.PreviewDrafts || a.jobs.writes.Broadcast {
		return plain(expired)
	}
	var id int64
	when, targets := timing(spec), idList(spec.Targets)
	err := storage.Write(ctx, a.store.DB(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS preview_broadcast_drafts(
    id INTEGER PRIMARY KEY AUTOINCREMENT,guild TEXT NOT NULL,author TEXT NOT NULL,
    body TEXT NOT NULL,schedule TEXT NOT NULL,targets TEXT NOT NULL) STRICT`); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `INSERT INTO preview_broadcast_drafts(guild,author,body,schedule,targets)
   VALUES(?,?,?,?,?) RETURNING id`, who.guild.String(), who.user.String(), spec.Body, when, targets).Scan(&id)
	})
	if err != nil {
		return a.dbFeedback(err)
	}
	return plain(fmt.Sprintf("**已保存为私密草稿 D%d**\n目标 · %s\n时间 · %s\n正文 · %s%s\n\n可在 /定时广播 面板 搜索正文。草稿仅自己可见，不会实际发送。", id, view.Clip(targets, 400), when, view.Text(spec.Body, 1200), extra))
}

func (a *App) listDrafts(ctx context.Context, who caller, q string, page int) ([]previewDraft, bool, error) {
	db := a.store.DB()
	var exists int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='preview_broadcast_drafts'").Scan(&exists); err != nil || exists == 0 {
		return nil, false, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id,body,schedule,targets FROM preview_broadcast_drafts
 WHERE guild=? AND author=? AND instr(lower(body),lower(?))>0 ORDER BY id DESC LIMIT 6 OFFSET ?`, who.guild.String(), who.user.String(), strings.TrimSpace(q), page*5)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var list []previewDraft
	for rows.Next() {
		if len(list) == 5 {
			return list, true, nil
		}
		var d previewDraft
		if err = rows.Scan(&d.ID, &d.Body, &d.When, &d.Targets); err != nil {
			return nil, false, err
		}
		list = append(list, d)
	}
	return list, false, rows.Err()
}
func (a *App) deleteDraft(ctx context.Context, who caller, id int64) reply {
	if !a.PreviewDrafts {
		return plain(expired)
	}
	if err := storage.One(a.store.DB().ExecContext(ctx, `DELETE FROM preview_broadcast_drafts WHERE id=? AND guild=? AND author=?`, id, who.guild.String(), who.user.String())); err != nil {
		return workflowError(err)
	}
	return plain(fmt.Sprintf("已删除私密草稿 D%d。", id))
}
