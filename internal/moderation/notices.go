package moderation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/schedule"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/templates"
)

type NoticeChange struct {
	Action, Object, Summary string
	Files                   []community.TextFile
}

func noticeScope(rev int64) string { return fmt.Sprintf("notice/%d", rev) }

// A revision covers the entire catalog: a concurrent rename, disable or rebind
// invalidates the preview, even if the edited text itself did not change.
func (e *Engine) SaveNotices(ctx context.Context, p Principal, next templates.Set, change NoticeChange) (string, error) {
	if p.Tier(e.Config) < config.Trusted {
		return "", community.ErrDenied
	}
	current, err := templates.Load(ctx, e.DB)
	if err != nil {
		return "", err
	}
	if current.Revision != next.Revision {
		return "", storage.ErrChanged
	}
	if err = next.Validate(); err != nil {
		return "", err
	}
	if reflect.DeepEqual(current, next) {
		return "没有实际变化，未保存。", nil
	}
	mg, g := e.Config.Management(p.Guild)
	rev := next.Revision + 1
	at := e.Now().UnixMilli()
	document, err := json.Marshal(next)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(change.Files)
	if err != nil {
		return "", err
	}
	err = storage.Write(ctx, e.DB, func(tx *sql.Tx) error {
		if err := storage.One(tx.ExecContext(ctx, "UPDATE notice_settings SET revision=?,document=? WHERE id=1 AND revision=?", rev, string(document), next.Revision)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO notice_audit(revision,actor,guild,at_ms,action,object,summary,management_guild,payload) VALUES(?,?,?,?,?,?,?,?,?)`, rev, p.User.String(), p.Guild.String(), at, change.Action, change.Object, change.Summary, mg.String(), string(payload)); err != nil {
			return err
		}
		for _, ch := range g.Logs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES(?,'notice_log',?,'queued',?)`, noticeScope(rev), ch.String(), at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	const saved = "已保存，全服新提交立即生效。"
	err = e.publishNotice(ctx, rev)
	if err != nil && e.WakeQueue != nil {
		e.WakeQueue()
	}
	if len(g.Logs) == 0 {
		return saved + "日志未送达：未配置管理日志目标。", nil
	}
	var missed []string
	for _, ch := range g.Logs {
		r, readErr := e.journal().Record(ctx, noticeScope(rev), "notice_log", ch)
		switch {
		case readErr != nil || r.Outcome == community.Unknown:
			missed = append(missed, ch.String()+"（结果未知）")
		case r.Outcome == community.Queued:
			missed = append(missed, ch.String()+"（待投递）")
		case r.Outcome != community.Done:
			missed = append(missed, ch.String()+"（失败）")
		}
	}
	if len(missed) > 0 {
		return saved + "日志未送达或待核对：" + strings.Join(missed, "、"), nil
	}
	return saved, nil
}

func (e *Engine) publishNotice(ctx context.Context, rev int64) error {
	var actor, guild, mg ID
	var at int64
	var change NoticeChange
	var raw string
	err := e.DB.QueryRowContext(ctx, `SELECT actor,guild,management_guild,at_ms,action,object,summary,payload FROM notice_audit WHERE revision=? AND payload IS NOT NULL`, rev).Scan(&actor, &guild, &mg, &at, &change.Action, &change.Object, &change.Summary, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal([]byte(raw), &change.Files); err != nil {
		return err
	}
	scope := noticeScope(rev)
	rows, err := e.DB.QueryContext(ctx, `SELECT target FROM deliveries WHERE scope=? AND kind='notice_log' AND state='queued' ORDER BY target`, scope)
	if err != nil {
		return err
	}
	var targets []ID
	for rows.Next() {
		var ch ID
		if err = rows.Scan(&ch); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, ch)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	host, g := e.Config.Management(guild)
	text := fmt.Sprintf("操作者 <@%d> · 来源服 %d · <t:%d:F>\n**%s · %s**\n%s\n范围：全服新提交", actor, guild, at/1000, change.Action, change.Object, change.Summary)
	for _, ch := range targets {
		if host != mg || !slices.Contains(g.Logs, ch) || !e.destination(ctx, mg, ch) {
			_, err = e.DB.ExecContext(ctx, `UPDATE deliveries SET state='failed',detail='无法确认管理日志目标',updated_ms=? WHERE scope=? AND target=? AND state='queued'`, e.Now().UnixMilli(), scope, ch.String())
		} else {
			_, err = e.journal().SendQueued(ctx, scope, ch, community.Delivery{Kind: "notice_log", Guild: mg, Channel: ch, Title: "处罚配置变更", Text: text, Files: change.Files})
		}
		if err != nil {
			return err
		}
	}
	_, err = e.DB.ExecContext(ctx, `UPDATE notice_audit SET payload=NULL WHERE revision=? AND NOT EXISTS(SELECT 1 FROM deliveries WHERE scope=? AND state='queued')`, rev, scope)
	return err
}

func (e *Engine) resumeNotices(admission, ctx context.Context) error {
	rows, err := e.DB.QueryContext(admission, `SELECT revision FROM notice_audit WHERE payload IS NOT NULL`+schedule.ActiveGuild+"ORDER BY revision", e.Guilds.JSON())
	if err != nil {
		return err
	}
	var revisions []int64
	for rows.Next() {
		var n int64
		if err = rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		revisions = append(revisions, n)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, n := range revisions {
		if admission.Err() != nil {
			return admission.Err()
		}
		work, cancel := context.WithTimeout(ctx, 90*time.Second)
		err = e.publishNotice(work, n)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}
