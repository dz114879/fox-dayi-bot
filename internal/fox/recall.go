package fox

import (
	"context"
	"fmt"
	"slices"
	"time"

	"fox-dayi-bot/internal/broadcast"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/storage"
	"github.com/disgoorg/disgo/rest"
)

// Pin the newest round even when it has no confirmed or remaining messages.
func (a *App) latestDelivery(ctx context.Context, p community.Principal, id int64) (broadcast.Job, []broadcast.Record, error) {
	bc := a.jobs.bc
	j, err := bc.Get(ctx, p, id)
	if err != nil {
		return j, nil, err
	}
	records, _, err := bc.Records(ctx, p, id, 0)
	if err != nil {
		return j, nil, err
	}
	var out []broadcast.Record
	for _, r := range records {
		if r.Run != records[0].Run {
			break
		}
		if r.Status == "sending" || r.Status == "claimed" {
			return j, nil, storage.ErrChanged
		}
		if r.Outcome != community.Done || r.Remote == 0 || r.Target == 0 {
			continue
		}
		if !r.Recalled {
			out = append(out, r)
		}
	}
	return j, out, nil
}

func (a *App) askRecall(ctx context.Context, who caller, p community.Principal, id int64) reply {
	j, records, err := a.latestDelivery(ctx, p, id)
	if err != nil {
		return workflowError(err)
	}
	if len(records) == 0 {
		return plain("最近一轮没有可撤回的已确认消息。")
	}
	first := records[0]
	targets := make([]community.ID, 0, len(records))
	for _, r := range records {
		targets = append(targets, r.Target)
	}
	notice := "仅撤回这一轮的消息，任务保持" + broadcastState(j.Status) + "。"
	if j.Status == "active" {
		notice = "确认后先暂停循环，再撤回这一轮的消息。编辑后可手动恢复。"
	}
	pages := targetPages(targets)
	for i, list := range pages {
		pages[i] = fmt.Sprintf("广播 #%d · 最近一轮 #%d · %s（北京时间）\n%s\n一次确认撤回全部 %d 条 · 第 %d / %d 页%s", j.ID, first.Run, dayTime(first.TickMS), notice, len(records), i+1, len(pages), list)
	}
	return a.ask(who, draft{kind: "recallJob", job: j, recall: records}, pages...)
}

// Each target requires two reads and a delete. Keep the work sequential
// and return a partial receipt before the interaction deadline.
func recallBudget(n int) time.Duration {
	return max(time.Minute, time.Duration(n)*5*time.Second)
}

func (a *App) recallBroadcast(ctx context.Context, who caller, p community.Principal, d draft) reply {
	if !a.jobs.writes.Broadcast || len(d.recall) == 0 {
		return plain(expired)
	}
	j, records, err := a.latestDelivery(ctx, p, d.job.ID)
	if err != nil {
		return workflowError(err)
	}
	if j.Revision != d.job.Revision || !slices.Equal(d.recall, records) {
		return plain("任务或最近一轮已变化，请重新打开广播状态核对后撤回。")
	}
	if j.Status == "active" {
		if err := a.jobs.bc.Change(ctx, p, j.ID, j.Revision, "pause", broadcast.Spec{}); err != nil {
			return workflowError(err)
		}
	}
	batch, stop := context.WithTimeout(ctx, recallBudget(len(records)))
	defer stop()
	removed, unlogged := 0, 0
	for _, r := range records {
		if batch.Err() != nil {
			break
		}
		link := community.Message{Guild: who.guild, Channel: r.Target, ID: r.Remote}
		m, ok := a.resolve(batch, link)
		if !ok || m.Author.ID != a.botID {
			continue
		}
		if err := a.api.DeleteMessage(r.Target, r.Remote, rest.WithCtx(batch)); err != nil {
			continue
		}
		removed++
		if err := storage.One(a.store.DB().ExecContext(ctx, `UPDATE deliveries SET detail='broadcast-recalled',updated_ms=? WHERE scope=? AND kind='broadcast' AND target=? AND remote_id=? AND state='done'`, a.now().UnixMilli(), fmt.Sprintf("run/%d", r.Run), r.Target.String(), r.Remote.String())); err != nil {
			unlogged++
		}
	}
	summary := fmt.Sprintf("第 %d 轮已撤回 %d 条，未确认 %d 条。", records[0].Run, removed, len(records)-removed)
	if removed != len(records) {
		summary += "请在「投递」中核对剩余消息和权限。"
	}
	if unlogged > 0 {
		summary += "部分撤回结果未能写入记录。"
	}
	if j.Status != "ended" {
		summary += "编辑好内容后，请手动恢复。"
	}
	result := a.broadcastDetail(ctx, who, p, j.ID)
	result.text = summary + "\n" + result.text
	return result
}
