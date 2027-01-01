# 隐私政策 · 青丘 Go 2.1.0

本页说明 Go 版如何处理 Discord 社区数据。旧版 AI 答疑、总结和提示词归档见 [Python 1.0 隐私政策](https://github.com/dz114879/fox-dayi-bot/blob/aa901978fd6a4beef1eca827c8c7fa75059254fa/PRIVACY.md)。

## 数据用途与接收方

- **Discord 交互。** 机器人按配置的用户和身份组核对权限，处理命令、表单、按钮、选中的消息或消息链接。Gateway 只订阅 `GUILDS`，不订阅日常聊天或在线状态。执行命令时仍可读取消息正文、嵌入内容、附件、成员和频道信息，包括其他成员的消息。Owner 不指定链接撤回时，机器人可读取频道最近 100 条消息以定位自己的消息。
- **搜索与地址核查。** Wiki 搜索会把关键词和选项发给配置的 HTTPS 站点（默认 `https://naoleiwiki.pages.dev`）。结果默认私密，答疑组和 Owner 可以公开当前页。请勿在查询中输入密钥或私人信息。地址核查在本地匹配共享名单，不访问提取出的站点。启用 OCR 后，机器人可从 Discord 下载所选消息的前三张图片并在本机识别。
- **管理与留证。** 处罚可能涉及联动服的身份组变更。机器人可向管理频道发送原生消息快照、管理卡片和投票，目标可为另一个获委托的服务器。预约成立后在原频道公开目标、预约人、原因和时间。生效后可私信当事人，在原频道公开目标、执行者、原因和计次，并向预约创建者发送回执。可见范围受目标频道权限影响。答疑组按服授权，但可查询全局处罚历史和明细。
- **广播和运维。** 广播会在目标频道显示创建者署名或 ID。`/ping` 公开延迟、运行时长和版本。可选的 Discord Webhook 会接收运维事件类别、相关编号和计数。

## 保存与删除

部署端配置保存服务器、授权和频道映射。共享文案及修改审计、受理时的文案与分段进度保存在 SQLite；修改前后文本可随管理日志发送至指定频道。SQLite 保存名单和变更审计、广播正文与计划、投递结果、处罚及撤销记录、投票和每日统计。记录可包含用户名称和 ID、服务器、频道、消息和身份组 ID、操作原因、时间及证据引用。迁移的历史记录可保留旧版原始字段。开启 `FOX_PREVIEW_DRAFTS` 后，用户选择保存的私密广播草稿也会写入本地数据库。服务日志可包含操作状态、耗时和资源编号。

删除原消息不会自动删除 Discord 上的快照或本地管理记录；从面板删除广播也不会清除数据库中的正文或已投递的消息。数据库、备份及日志的保留和清理由部署者管理。机器人不出售用户数据，也不使用 Discord 数据训练模型。有关查阅、更正或删除数据的请求，请联系所在服务器管理员或机器人运营者。

# Privacy Policy · Fox Dayi Bot Go 2.1.0

This page covers the Go service. See the [Python 1.0 policy](https://github.com/dz114879/fox-dayi-bot/blob/aa901978fd6a4beef1eca827c8c7fa75059254fa/PRIVACY.md) for the earlier AI Q&A, summaries and prompt archives.

## Processing and recipients

- **Discord interactions.** The bot checks configured user and role permissions and processes commands, forms, buttons, selected messages and links. It subscribes only to `GUILDS` on the Gateway, not chat or presence events. Commands may still retrieve messages, embeds, attachments, member and channel information, including other people's messages. Owner recall without a link may read up to 100 recent messages to find the bot's own post.
- **Search and inspection.** Wiki searches send keywords and options to the configured HTTPS site (default `https://naoleiwiki.pages.dev`). Results are private by default; trusted users and the Owner can publish a page. Keep secrets and personal information out of queries. Host checks use a shared local list without visiting extracted sites. Optional OCR downloads up to the first three images from Discord for local recognition.
- **Moderation.** Role changes can span linked servers. Discord message snapshots, case cards and votes may go to management channels in another designated server. Booking notices identify the member, creator, reason and scheduled time. The bot can DM the affected member, publish the target, executor, count and reason in the original channel, and DM a scheduled action's creator. Channel permissions govern access to posted evidence. Trusted access is granted per server but includes global case history and details.
- **Broadcasts and operations.** Broadcasts show the creator's signature or ID. `/ping` publishes latency, uptime and version. An optional Discord webhook receives event categories, relevant identifiers and counts.

## Storage and deletion

Local configuration holds server, permission and channel mappings. SQLite stores shared notices, change audits, case-specific text and delivery progress. Before/after text may be attached to management logs. SQLite stores host rules and audit history, broadcast bodies and schedules, delivery results, cases, reversals, votes and daily counts. Records can include names, user, server, channel, message and role IDs, reasons, timestamps and evidence references. Migrated records may retain original legacy fields. With `FOX_PREVIEW_DRAFTS` enabled, users can save private broadcast drafts to the database. Service logs may include action status, timings and resource IDs.

Deleting a source message does not automatically delete Discord snapshots or local records. Removing a broadcast from the panel does not erase its stored body or delivered messages. The operator manages database, backup and log retention. The bot does not sell user data or train models on Discord data. Contact the server administrators or bot operator about access, correction or deletion requests.
