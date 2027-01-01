package fox

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/sim"
)

type bookingLabelPlatform struct{ *sim.Discord }

func (bookingLabelPlatform) Labels(_ context.Context, guild community.ID) map[community.ID]string {
	if guild == 10 {
		return map[community.ID]string{10: "青狐社区", 17: "已验证"}
	}
	return nil
}

func panelCount(h *harness) int {
	h.app.panels.mu.Lock()
	defer h.app.panels.mu.Unlock()
	return len(h.app.panels.entries)
}

func testPanelID(custom string) string {
	parts := strings.Split(custom, ":")
	if len(parts) != 4 {
		return ""
	}
	return parts[1]
}

func addBookingMember(d *sim.Discord, id community.ID) {
	d.Members[sim.Pair{Guild: 10, User: id}] = community.Member{Present: true, Roles: []community.ID{17}, Name: "模拟成员"}
}

func bookFor(t *testing.T, h *harness, who actorInfo, target community.ID, delay string) wire {
	t.Helper()
	h.call(who, targetMessage("预约送走", fmt.Sprint(target), false))
	r := h.call(who, form(h.form.CustomID, choice("third"), input("delay", delay)))
	expect(t, r, "等待执行")
	return r
}

func TestBookingDetailLifecycleAndCapacity(t *testing.T) {
	h, d := workflowsFixture(t)
	book := bookFor(t, h, trusted, 44, "1m")
	if book.button("关闭") == "" || book.button("取消预约") == "" {
		t.Fatalf("receipt missing its lifecycle controls: %+v", book)
	}
	expect(t, h.call(trusted, click(book.button("关闭"))), "已关闭")
	if got := panelCount(h); got != 0 {
		t.Fatalf("closing receipt kept %d panels", got)
	}

	listCmd := subCommand("快速处罚", "预约列表")
	list := h.call(trusted, listCmd)
	if got := panelCount(h); got != 1 {
		t.Fatalf("list opened %d panels", got)
	}
	for i := range maxPanels + 2 {
		detail := h.call(trusted, click(list.button("详情 #1")))
		if detail.button("取消预约") == "" {
			t.Fatalf("detail lost cancellation on round %d", i+1)
		}
		list = h.call(trusted, click(detail.button("返回列表")))
		if strings.Contains(list.Content, "当前请求较多") {
			t.Fatalf("booking detail/list exhausted capacity on round %d", i+1)
		}
		expect(t, list, "记录 #1")
	}
	if got := panelCount(h); got != 1 {
		t.Fatalf("detail/list round trips leaked panels: %d", got)
	}

	detail := h.call(trusted, click(list.button("详情 #1")))
	staleCancel := detail.button("取消预约")
	if staleCancel == "" {
		t.Fatal("detail did not offer cancellation")
	}
	list = h.call(trusted, click(detail.button("返回列表")))
	expect(t, list, "记录 #1")
	expect(t, h.call(trusted, click(staleCancel)), expired)

	detail = h.call(trusted, click(list.button("详情 #1")))
	staleCancel = detail.button("取消预约")
	expect(t, h.call(trusted, click(detail.button("关闭"))), "已关闭")
	expect(t, h.call(trusted, click(staleCancel)), expired)
	if got := panelCount(h); got != 0 {
		t.Fatalf("closing detail kept %d panels", got)
	}

	roleList := h.call(role, listCmd)
	roleDetail := h.call(role, click(roleList.button("详情 #1")))
	if roleDetail.button("取消预约") != "" {
		t.Fatal("cancellation offered to a viewer without permission")
	}
	panelID := testPanelID(roleDetail.button("关闭"))
	if panelID == "" {
		t.Fatal("detail close button missing")
	}
	expect(t, h.call(role, click(buttonID(panelID, "cancelOne", 0))), expired)
	expect(t, h.call(role, click(roleDetail.button("关闭"))), "已关闭")

	conflict := h.call(owner, targetMessage("愉悦送走", "44", false))
	expect(t, conflict, "已被预约")
	if conflict.button("取消预约") == "" {
		t.Fatal("conflict did not offer cancellation to the owner")
	}
	conflictID := testPanelID(conflict.button("取消预约"))
	if conflictID == "" {
		t.Fatal("conflict cancel button missing")
	}
	expect(t, h.call(owner, click(buttonID(conflictID, "cancelOne", 1))), expired)
	expect(t, h.call(owner, click(buttonID(conflictID, "confirm", 0))), expired)

	list = h.call(trusted, listCmd)
	detail = h.call(trusted, click(list.button("详情 #1")))
	staleCancel = detail.button("取消预约")
	ownerCancel := h.call(owner, subCommand("快速处罚", "取消预约", str("编号", "1")))
	expect(t, h.call(owner, click(ownerCancel.button("确认执行"))), "已取消")
	r := h.call(trusted, click(staleCancel))
	expect(t, r, "找不到可取消的预约。")
	if r.button("确认执行") != "" {
		t.Fatal("stale cancellation opened a confirmation")
	}
	if len(d.Changes) != 0 {
		t.Fatal(d.Changes)
	}
}

func TestCancellationPaginationKeepsAction(t *testing.T) {
	h, d := workflowsFixture(t)
	g := h.app.cfg.Guilds[10]
	g.Logs = []community.ID{111}
	for i := range 50 {
		id := community.ID(120 + i)
		g.Logs = append(g.Logs, id)
		d.Channels[id] = community.Channel{ID: id, Guild: 10}
	}
	h.app.cfg.Guilds[10] = g

	receipt := bookFor(t, h, trusted, 44, "1m")
	next := receipt.button("下一页")
	firstCancel := receipt.button("取消预约")
	if next == "" || firstCancel == "" || receipt.button("关闭") == "" {
		t.Fatalf("receipt pages missing controls: %+v", receipt)
	}
	page := h.call(trusted, click(next))
	if page.button("取消预约") == "" {
		t.Fatal("receipt pagination dropped cancellation")
	}
	expect(t, h.call(trusted, click(firstCancel)), expired)
	review := h.call(trusted, click(page.button("取消预约")))
	expect(t, review, "取消预约 #1")
	expect(t, h.call(trusted, click(review.button("确认执行"))), "预约 #1 · 已取消")

	second := bookFor(t, h, trusted, 45, "1m")
	expect(t, h.call(trusted, click(second.button("关闭"))), "已关闭")
	list := h.call(trusted, subCommand("快速处罚", "预约列表"))
	detail := h.call(trusted, click(list.button("详情 #2")))
	next = detail.button("下一页")
	firstCancel = detail.button("取消预约")
	if next == "" || firstCancel == "" {
		t.Fatalf("detail pages missing controls: %+v", detail)
	}
	page = h.call(trusted, click(next))
	if page.button("取消预约") == "" {
		t.Fatal("detail pagination dropped cancellation")
	}
	expect(t, h.call(trusted, click(firstCancel)), expired)
	review = h.call(trusted, click(page.button("取消预约")))
	expect(t, review, "取消预约 #2")
	expect(t, h.call(trusted, click(review.button("确认执行"))), "预约 #2 · 已取消")
}

func TestBulkCancelPreviewAndBinding(t *testing.T) {
	h, d := workflowsFixture(t)
	const count = 30
	for i := range count {
		addBookingMember(d, community.ID(1000+i))
		bookFor(t, h, trusted, community.ID(1000+i), "1h")
	}
	addBookingMember(d, 2001)
	d.Permissions[sim.Pair{Guild: 100, User: 3}] = community.Access{View: true, History: true}
	bookFor(t, h, role, 2001, "1h")
	expect(t, h.call(owner, subCommand("快速处罚", "取消我的预约")), "找不到可取消的预约。")

	preview := h.call(trusted, subCommand("快速处罚", "取消我的预约"))
	if strings.Contains(preview.Content, "服务器 服务器") {
		t.Fatal(preview.Content)
	}
	var pages []wire
	for current := preview; ; {
		pages = append(pages, current)
		next := current.button("下一页")
		if next == "" {
			break
		}
		if len(pages) > 10 {
			t.Fatal("bulk preview did not terminate")
		}
		current = h.call(trusted, click(next))
	}
	if len(pages) < 2 {
		t.Fatalf("expected a multi-page bulk preview, got %d page(s)", len(pages))
	}
	var text strings.Builder
	for _, page := range pages {
		text.WriteString(page.Content)
		text.WriteByte('\n')
	}
	all := text.String()
	for i := range count {
		id := i + 1
		uid := 1000 + i
		for _, want := range []string{
			fmt.Sprintf("#%d · 目标 <@%d>（模拟成员）", id, uid),
			"来源 服务器 10",
		} {
			if !strings.Contains(all, want) {
				t.Fatalf("bulk preview missing %q", want)
			}
		}
	}
	if got := strings.Count(all, "执行 <t:"); got != count {
		t.Fatalf("bulk preview has %d time labels, want %d", got, count)
	}
	if strings.Contains(all, fmt.Sprintf("#%d · 目标", count+1)) || strings.Contains(all, "目标 <@2001>") {
		t.Fatalf("bulk preview included another actor's appointment: %s", all)
	}

	addBookingMember(d, 1030)
	bookFor(t, h, trusted, 1030, "1h")
	last := pages[len(pages)-1]
	expect(t, h.call(trusted, click(last.button("确认执行"))), "操作状态已变化")
	principal := community.Principal{Guild: 10, User: 2, Name: "测试员"}
	mine, err := h.app.jobs.mod.Mine(t.Context(), principal)
	if err != nil || len(mine) != count+1 {
		t.Fatalf("stale bulk confirmation changed bookings: %v %d", err, len(mine))
	}

	fresh := h.call(trusted, subCommand("快速处罚", "取消我的预约"))
	expect(t, fresh, "#1 · 目标 <@1000>（模拟成员）")
	expect(t, h.call(trusted, click(fresh.button("确认执行"))), "预约取消结果")
	mine, err = h.app.jobs.mod.Mine(t.Context(), principal)
	if err != nil || len(mine) != 0 {
		t.Fatalf("bulk confirmation left own bookings: %v %d", err, len(mine))
	}
	waiting, err := h.app.jobs.mod.Appointments(t.Context(), principal)
	if err != nil || len(waiting) != 1 || waiting[0].Source.Author != 2001 {
		t.Fatalf("bulk confirmation touched another actor's booking: %v %+v", err, waiting)
	}
}

func TestReadableLabels(t *testing.T) {
	h, d := workflowsFixture(t)
	h.app.jobs.mod.Platform = bookingLabelPlatform{d}

	h.call(trusted, targetMessage("愉悦送走", "44", false))
	preview := h.call(trusted, form(h.form.CustomID, choice("third")))
	for _, want := range []string{"<@44>（模拟成员）", "青狐社区", "@已验证"} {
		expect(t, preview, want)
	}
	if strings.Contains(preview.Content, "服务器 10") || strings.Contains(preview.Content, "<@&17>") {
		t.Fatalf("confirmation leaked raw ids: %s", preview.Content)
	}
	expect(t, h.call(trusted, click(preview.button("确认执行"))), "有效 1 次")
	detail := h.call(trusted, subCommand("快速处罚", "详情", str("编号", "1")))
	for _, want := range []string{"青狐社区", "@已验证", "接收人 <@44>（模拟成员）", "频道 <#111>"} {
		expect(t, detail, want)
	}
	if strings.Contains(detail.Content, "接收人 44") || strings.Contains(detail.Content, "频道 111") {
		t.Fatalf("detail leaked raw ids: %s", detail.Content)
	}

	d.OnChange = func(community.Change) community.Outcome { return community.Unknown }
	h.call(trusted, targetMessage("远距送走", "45", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("third"))), "结果待核实")
	pending := h.call(owner, subCommand("处罚核实", "待核实"))
	for _, want := range []string{"目标 <@45>（模拟成员）", "青狐社区", "@已验证", "@已验证 待核实"} {
		expect(t, pending, want)
	}
	items, err := h.app.jobs.mod.Pending(t.Context(), community.Principal{Guild: 10, User: 1})
	if err != nil || len(items) != 1 {
		t.Fatal(err, items)
	}
	review := h.call(owner, subCommand("处罚核实", "确认", str("编号", fmt.Sprint(items[0].ID)), str("结果", "已生效"), str("依据", "已核对")))
	for _, want := range []string{"目标 <@45>（模拟成员）", "青狐社区", "@已验证"} {
		expect(t, review, want)
	}
	if strings.Contains(review.Content, "服 服务器") {
		t.Fatalf("resolve display repeated the guild prefix: %s", review.Content)
	}
	expect(t, h.call(owner, click(review.button("确认执行"))), "有效 1 次")

	book := bookFor(t, h, trusted, 46, "1m")
	bulk := h.call(trusted, subCommand("快速处罚", "取消我的预约"))
	expect(t, bulk, "来源 青狐社区")
	expect(t, bulk, "目标 <@46>（模拟成员）")
	expect(t, h.call(trusted, click(book.button("关闭"))), "已关闭")
	expect(t, h.call(trusted, click(bulk.button("取消"))), "已关闭")
}
