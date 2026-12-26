package fox

import (
	"fox-dayi-bot/internal/catalog"
	"github.com/disgoorg/disgo/discord"
)

func stringOption(name, desc string, maxLen int, required bool) discord.ApplicationCommandOptionString {
	return discord.ApplicationCommandOptionString{Name: name, Description: desc, Required: required, MaxLength: &maxLen}
}

func Commands() []discord.ApplicationCommandCreate {
	link := stringOption("消息链接", "Discord 消息链接，可指向已授权服务器中的频道或子区", 300, false)
	host := stringOption("地址", "域名、IP 或 HTTP(S) 地址，只使用主机部分", 500, true)
	host.Autocomplete = true
	verdict := discord.ApplicationCommandOptionString{
		Name: "结论", Description: "选择这台主机的合规结论", Required: true,
		Choices: []discord.ApplicationCommandOptionChoiceString{{Name: "合规", Value: catalog.Good}, {Name: "违规", Value: catalog.Bad}},
	}
	details := []discord.ApplicationCommandOption{host, verdict, stringOption("名称", "站点名称", 80, true), stringOption("说明", "规则说明，修改时留空会清除旧说明", 300, false)}
	base := []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{Name: "ping", Description: "查看运行时长、Gateway 状态与延迟（Owner）"},
		discord.SlashCommandCreate{Name: "问题搜索", Description: "在脑类 Wiki 中查找答案", Options: []discord.ApplicationCommandOption{
			stringOption("关键词", "输入想查的问题", 200, true),
			discord.ApplicationCommandOptionBool{Name: "包含作品", Description: "同时搜索作品，默认关闭"},
		}},
		discord.SlashCommandCreate{Name: "说话", Description: "发送文字或按链接回复消息（Owner）", Options: []discord.ApplicationCommandOption{
			stringOption("正文", "要发送的文字，允许提及通知", 2000, true), link,
		}},
		discord.SlashCommandCreate{Name: "撤回", Description: "撤回链接指向的 Bot 消息，留空查本频道最近 100 条（Owner）", Options: []discord.ApplicationCommandOption{link}},
		discord.SlashCommandCreate{Name: "api速查表", Description: "维护各服共享的 API 速查表（答疑组）", Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionSubCommand{Name: "查询", Description: "查询地址和实际命中规则", Options: []discord.ApplicationCommandOption{host}},
			discord.ApplicationCommandOptionSubCommand{Name: "添加", Description: "添加一条全服生效的主机规则", Options: details},
			discord.ApplicationCommandOptionSubCommand{Name: "修改", Description: "修改指定主机的规则，替换名称和说明", Options: details},
			discord.ApplicationCommandOptionSubCommand{Name: "删除", Description: "查看并确认删除指定主机的规则", Options: []discord.ApplicationCommandOption{host}},
			discord.ApplicationCommandOptionSubCommand{Name: "搜索", Description: "搜索域名或站点名称", Options: []discord.ApplicationCommandOption{stringOption("关键词", "域名或站点名称", 120, true)}},
			discord.ApplicationCommandOptionSubCommand{Name: "导入", Description: "预览 JSON 名单，选择冲突处理方式并确认（Owner）", Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionAttachment{Name: "名单", Description: "全服 API 速查表 JSON 数组", Required: true}}},
			discord.ApplicationCommandOptionSubCommand{Name: "导出", Description: "私下导出全服 API 速查表（Owner）"},
			discord.ApplicationCommandOptionSubCommand{Name: "统计", Description: "查看合规和违规记录数"},
		}},
		discord.MessageCommandCreate{Name: "查成分"},
	}
	return append(base, operationCommands()...)
}
