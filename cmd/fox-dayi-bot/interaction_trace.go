package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
)

// Only fixed action names are allowed in the operator's test journal. Never
// include free text, the full custom_id, a message link or an attachment name.
func testAction(i discord.Interaction) string {
	switch v := i.(type) {
	case discord.AutocompleteInteraction:
		if v.Data.CommandName == "定时广播" {
			return "广播编号候选"
		}
		return "地址候选"
	case discord.ApplicationCommandInteraction:
		switch d := v.Data.(type) {
		case discord.SlashCommandInteractionData:
			cmd := d.CommandName()
			switch cmd {
			case "ping", "问题搜索", "说话", "撤回":
				return "/" + cmd
			case "api速查表", "定时广播", "快速处罚", "处罚核实":
				known := strings.Fields("统计 查询 添加 修改 搜索 导出 导入 删除 面板 创建 取消 状态 投递 白名单 消息 历史 详情 撤销 例外撤销 预约列表 取消预约 取消我的预约 待核实 异常 确认")
				if d.SubCommandName != nil && slices.Contains(known, *d.SubCommandName) {
					return "/" + cmd + " " + *d.SubCommandName
				}
			}
		case discord.MessageCommandInteractionData:
			switch d.CommandName() {
			case "查成分", "愉悦送走", "远距送走", "预约送走":
				return "右键 " + d.CommandName()
			}
		}
	case discord.ComponentInteraction:
		if b, ok := v.Data.(discord.ButtonInteractionData); ok {
			return testButton(b.CustomID())
		}
	case discord.ModalSubmitInteraction:
		if _, ok := v.Data.Component("when"); ok {
			return "提交广播表单"
		}
		if _, ok := v.Data.Component("reason"); ok {
			return "提交处罚表单"
		}
		return "提交表单"
	}
	return "其他交互"
}

func testButton(id string) string {
	p := strings.Split(id, ":")
	if len(p) == 4 && p[0] == "fox" {
		if p[2] == "status" {
			switch p[3] {
			case "0":
				return "按钮 概览"
			case "1":
				return "按钮 系统环境"
			case "2":
				return "按钮 运行时"
			case "3":
				return "按钮 业务统计"
			}
		}
		labels := map[string]string{
			"cancelJob": "取消广播", "view": "广播内容或撤回翻页", "back": "返回广播详情",
			"draft": "查看广播草稿", "manual": "手动处理冲突", "review": "查看冲突",
			"pause": "暂停广播", "resume": "恢复广播", "recallJob": "撤回广播消息", "edit": "编辑广播", "open": "广播详情",
			"keepAll": "全部保留旧结论", "replaceAll": "全部使用新结论", "pickOld": "保留旧结论", "pickNew": "使用新结论",
			"refresh": "刷新", "close": "关闭或取消", "page": "翻页", "jobs": "广播翻页",
			"share": "公开本页", "new": "新增广播", "delete": "确认删除规则",
			"import": "确认导入", "confirm": "确认操作", "history": "历史翻页",
		}
		if label, ok := labels[p[2]]; ok {
			return "按钮 " + label
		}
	}
	return "其他按钮"
}

// Only time the first HTTP exchange. URLs, request bodies and error strings
// can contain credentials, interaction tokens or private message content.
func traceInteraction(ctx context.Context, created time.Time, label string) (context.Context, func(error)) {
	start := time.Now()
	var connected, sent, first atomic.Int64
	var reused atomic.Bool
	trace := &httptrace.ClientTrace{
		GotConn: func(c httptrace.GotConnInfo) {
			if connected.CompareAndSwap(0, time.Since(start).Nanoseconds()) {
				reused.Store(c.Reused)
			}
		},
		WroteRequest: func(v httptrace.WroteRequestInfo) {
			if v.Err == nil {
				sent.CompareAndSwap(0, time.Since(start).Nanoseconds())
			}
		},
		GotFirstResponseByte: func() { first.CompareAndSwap(0, time.Since(start).Nanoseconds()) },
	}
	return httptrace.WithClientTrace(ctx, trace), func(err error) {
		var api *rest.Error
		var status, code int
		result := "ok"
		switch {
		case err == nil:
		case errors.As(err, &api):
			result, code = "api", int(api.Code)
			if api.Response != nil {
				status = api.Response.StatusCode
			}
		case errors.Is(err, context.DeadlineExceeded):
			result = "timeout"
		case errors.Is(err, context.Canceled):
			result = "cancelled"
		default:
			result = "transport_or_local"
		}
		slog.Info("交互耗时", "action", label, "result", result, "http", status, "code", code,
			"arrival_ms", start.Sub(created).Milliseconds(), "reused", reused.Load(),
			"connect_us", connected.Load()/1000, "sent_us", sent.Load()/1000,
			"first_us", first.Load()/1000, "total_ms", time.Since(start).Milliseconds())
	}
}
