package moderation

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
)

func TestReviewCardRace(t *testing.T) {
	for _, scenario := range []string{"live", "restart", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			f.d.OnChange = func(a community.Change) community.Outcome {
				if a.Guild == 6 {
					return community.Unknown
				}
				return community.Done
			}
			if scenario == "restart" {
				f.sql(`CREATE TEMP TRIGGER stop_link BEFORE INSERT ON evidence WHEN NEW.card<>'0'
 BEGIN SELECT RAISE(ABORT,'link interrupted'); END`)
			}
			ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
			defer cancel()
			resolved := make(chan error, 1)
			f.d.OnSend = func(d community.Delivery) community.Receipt {
				if d.Kind != "card" || d.Channel != 71 {
					return good(d)
				}
				check(t, strings.Contains(d.Text, "待核实"), d.Text)
				pending, err := f.Pending(ctx, owner)
				must(t, err)
				check(t, len(pending) == 1, pending)
				go func() {
					_, err := f.Resolve(ctx, owner, pending[0], true, "审计记录")
					resolved <- err
				}()
				// Hold the Discord ACK until resolution commits. Its flush must
				// wait for the original card, without holding a DB connection.
				for {
					var phase string
					must(t, f.DB.QueryRowContext(ctx, "SELECT phase FROM cases WHERE id=?", d.CaseID).Scan(&phase))
					if phase == "active" {
						break
					}
					runtime.Gosched()
				}
				if scenario == "restart" {
					cancel()
					check(t, errors.Is(<-resolved, context.Canceled), "expected interrupted flush")
				}
				if scenario == "unknown" {
					return community.Receipt{Outcome: community.Unknown}
				}
				return good(d)
			}
			r, err := f.Start(f.ctx, req("race", 44))
			if scenario == "restart" {
				check(t, err != nil && len(f.sent("edit_card_active")) == 0, err, f.d.Sent)
			} else {
				must(t, err)
				select {
				case err := <-resolved:
					must(t, err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			f.restart()
			must(t, f.ResumePending(f.ctx))
			r, err = f.Detail(f.ctx, owner, r.ID)
			must(t, err)
			check(t, r.Phase == "active" && r.Count == 1 && len(f.d.Changes) == 2, r)
			check(t, len(f.sent("dm")) == 1 && len(f.sent("public")) == 1 && len(f.sent("vote")) == 1, f.d.Sent)
			cards, edits := f.sent("card"), f.sent("edit_card_active")
			check(t, len(f.sent("snapshot")) == 2 && len(cards) == 2 && cards[1].Channel == 72 && strings.Contains(cards[1].Text, "<@&61> 已完成"), cards)
			if scenario == "unknown" {
				check(t, len(edits) == 0, edits)
			} else {
				check(t, len(edits) == 1 && edits[0].Channel == 71 && edits[0].Message == good(cards[0]).ID && strings.Contains(edits[0].Text, "<@&61> 已完成") && !strings.Contains(edits[0].Text, "待核实"), edits)
			}
		})
	}
}

func TestAppointmentReceiptAfterDeliveries(t *testing.T) {
	for _, scenario := range []string{"live", "restart"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			v := f.start(appt("receipt", 44))
			f.now = f.now.Add(2 * time.Minute)
			f.d.OnSend = func(d community.Delivery) community.Receipt {
				switch d.Kind {
				case "dm", "edit_card_active", "vote":
					return community.Receipt{Outcome: community.Failed}
				case "public":
					if scenario == "restart" {
						panic(simulatedCrash{})
					}
					return community.Receipt{Outcome: community.Unknown}
				}
				return good(d)
			}
			work, err := f.Claim(f.ctx, f.now)
			must(t, err)
			if scenario == "restart" {
				crash(t, func() { work(f.ctx) })
				check(t, len(f.sent("receipt_active")) == 0, "premature receipt")
			} else {
				must(t, work(f.ctx))
			}
			f.restart()
			must(t, f.ResumePending(f.ctx))
			r, err := f.Detail(f.ctx, trusted, v.ID)
			must(t, err)
			check(t, r.Phase == "active" && r.Count == 1 && len(f.d.Changes) == 2, r)
			check(t, len(f.sent("dm")) == 1 && len(f.sent("public")) == 1 && len(f.sent("vote")) == 1 && len(f.sent("edit_card_active")) == 2, f.d.Sent)
			receipts := f.sent("receipt_active")
			check(t, len(receipts) == 1 && receipts[0].User == trusted.User, receipts)
			text := receipts[0].Text
			for _, want := range []string{"<@&11> 已完成", "<@&61> 已完成", "成员私信 · 失败", "公告 · 结果未知", "更新卡片", "频道 71 · 失败", "频道 72 · 失败", "投票面板"} {
				check(t, strings.Contains(text, want), want, text)
			}
			check(t, !strings.Contains(text, "/channels/1/71/") && !strings.Contains(text, "/channels/1/72/"), text)
		})
	}
}
