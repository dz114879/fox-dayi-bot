package moderation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/templates"
)

func TestNoticeChangeDuringBooking(t *testing.T) {
	f := setup(t)
	f.start(appt("old", 44))
	c, err := templates.Load(f.ctx, f.DB)
	must(t, err)
	stale := req("stale", 45)
	stale.Revision = c.Revision
	stale.Choice, err = c.Resolve("third", "", "auto")
	must(t, err)
	for i := range c.Reasons {
		c.Reasons[i].Essay = "cloud"
	}
	c.Reasons[0].Name = "改名"
	c.Reasons[0].Public = "专属"
	c.Public = "公告"
	c.Verify = "验证"
	c.Essays[0].Disabled = true
	c.Essays[1].Body = "新正文"
	_, err = f.SaveNotices(f.ctx, trusted, c, NoticeChange{Action: "调整", Object: "测试", Summary: "改绑"})
	must(t, err)
	_, err = f.Start(f.ctx, stale)
	check(t, errors.Is(err, storage.ErrChanged), err)
	f.restart()
	f.now = f.now.Add(time.Minute * 2)
	work, err := f.Claim(f.ctx, f.now)
	must(t, err)
	must(t, work(f.ctx))
	f.start(req("new", 45))
	dm, pub := f.sent("dm"), f.sent("public")
	check(t, len(dm) == 2 && len(pub) == 2, dm, pub)
	check(t, strings.Contains(dm[0].Text, "第三方 API演练正文") && strings.Contains(dm[0].Text, "模拟重新验证指引") && !strings.Contains(pub[0].Text, "专属") && strings.Contains(pub[0].Text, "预约编号：#1"), dm[0], pub[0])
	check(t, strings.Contains(dm[1].Text, "新正文") && strings.Contains(pub[1].Text, "改名") && strings.Contains(pub[1].Text, "专属\n\n公告"), dm[1], pub[1])
}

type noticeLogPlatform struct{ community.Platform }

func (noticeLogPlatform) Labels(_ context.Context, guild ID) map[ID]string {
	return map[ID]string{guild: "甲服"}
}

func TestNoticeLogSourceAndInterruptedCleanup(t *testing.T) {
	f := setup(t)
	f.Platform = noticeLogPlatform{f.d}
	c, err := f.NoticeCatalog(f.ctx)
	must(t, err)
	c.Public = "新的说明"
	f.sql(`CREATE TEMP TRIGGER fail_cleanup BEFORE UPDATE OF payload ON notice_audit
		BEGIN SELECT RAISE(ABORT,'cleanup failed'); END`)
	msg, err := f.SaveNotices(f.ctx, trusted, c, NoticeChange{Action: "编辑", Object: "公开说明"})
	check(t, err != nil && strings.Contains(err.Error(), "cleanup failed"), err)
	check(t, strings.Contains(msg, "已保存") && strings.Contains(msg, "#2") && !strings.Contains(msg, "未送达"), msg)
	logs := f.sent("notice_log")
	check(t, len(logs) == 2 && strings.Contains(logs[0].Text, "来源服 甲服"), logs)
	f.sql(`DROP TRIGGER fail_cleanup`)
	must(t, f.ResumePending(f.ctx))
	check(t, len(f.sent("notice_log")) == 2 && f.count("SELECT count(*) FROM notice_audit WHERE payload IS NULL") == 1, "cleanup resent a confirmed log")
}

func TestNoticeAuditRestart(t *testing.T) {
	f := setup(t)
	c, err := templates.Load(f.ctx, f.DB)
	must(t, err)
	c.Public = "新版"
	change := NoticeChange{Object: "公开说明", Action: "编辑", Files: []community.TextFile{{Name: "test.txt", Text: c.Public}}}
	f.d.OnSend = func(d community.Delivery) community.Receipt { panic(simulatedCrash{}) }
	crash(t, func() { f.SaveNotices(f.ctx, trusted, c, change) })
	f.d.OnSend = nil
	f.restart()
	must(t, f.ResumePending(f.ctx))
	f.restart()
	must(t, f.ResumePending(f.ctx))
	logs := f.sent("notice_log")
	check(t, len(logs) == 2 && logs[0].Channel != logs[1].Channel && logs[1].Files[0].Text == "新版", logs)
	check(t, f.count("SELECT count(*) FROM notice_audit WHERE payload IS NULL") == 1 && f.count("SELECT count(*) FROM deliveries WHERE state='unknown'") == 1, "audit replay")
	c, err = templates.Load(f.ctx, f.DB)
	must(t, err)
	c.Public = "再改"
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Channel == 71 {
			return community.Receipt{Outcome: community.Failed}
		}
		return good(d)
	}
	msg, err := f.SaveNotices(f.ctx, trusted, c, change)
	must(t, err)
	check(t, strings.Contains(msg, "已保存") && strings.Contains(msg, "71（失败）") && !strings.Contains(msg, "72"), msg)
}
func TestDirectResumeBetweenParts(t *testing.T) {
	f := setup(t)
	body := strings.Repeat("文", 4000)
	_, err := f.DB.Exec(`UPDATE notice_settings SET document=json_set(document,'$.Essays[0].Body',?)`, body)
	must(t, err)
	f.Platform = interruptedPlatform{f.d}
	crash(t, func() { f.Start(f.ctx, req("interrupted", 44)) })
	f.Platform = f.d
	r, err := f.report(f.ctx, 1)
	must(t, err)
	parts := r.Notice.Parts
	check(t, len(parts) >= 3, "too short")
	for _, item := range r.Deliveries {
		if item.Kind == "dm" {
			must(t, f.deliverOne(f.ctx, r, item))
		}
	}
	f.sql(`UPDATE notice_settings SET document=json_set(document,'$.Essays[0].Body','changed')`)
	f.restart()
	must(t, f.ResumePending(f.ctx))
	f.restart()
	must(t, f.ResumePending(f.ctx))
	for i, want := range parts {
		kind, ok := community.DMPartKind(i + 1)
		check(t, ok, i)
		sent := f.sent(kind)
		check(t, len(sent) == 1 && sent[0].Text == want, i, sent)
	}
}
