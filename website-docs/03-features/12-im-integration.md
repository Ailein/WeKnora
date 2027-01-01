# IM 集成（IM Integration）

IM 集成将智能体接入企业微信、飞书、钉钉、Slack、Telegram 等聊天平台。用户可在平台中向机器人提问，由 WeKnora 根据绑定的智能体配置执行检索和回答。

在「设置 → IM 集成」新建渠道，选择平台、填写应用凭据并绑定智能体后启用。Webhook 模式需要在平台后台填写回调地址；长连接模式无需为接收消息配置公网回调地址。每个渠道可单独设置「回复语言」，固定智能体在该渠道的回复语言；留空时使用部署默认语言。

<Screenshot
  src="/screenshots/im-channels.png"
  caption="IM 渠道配置：平台、凭据与绑定的 Agent"
  hint="展示渠道列表与某个渠道的配置表单（平台类型、凭据、绑定 Agent、回调地址）。" />

支持的平台还可将收到的文件导入知识库，并提供 `/help` 等内置命令。具体行为取决于平台能力和渠道配置。

## 支持的平台与能力对比

`internal/handler/im.go` 中 `validIMPlatforms` 定义了 11 个合法平台。各平台能力（以各 `factory.go` 与 adapter 编译期断言为准）：

| 平台 | 接入模式（默认加粗） | 流式回复 StreamSender | 文件下载 FileDownloader | 线程/话题 ThreadID | 主要凭据字段（credentials JSON） |
| --- | --- | --- | --- | --- | --- |
| 企业微信 `wecom` | **websocket**（智能机器人长连接）/ webhook（自建应用回调） | 仅 websocket 模式 | 两种模式均支持 | 否 | websocket：`bot_id`、`bot_secret`、`ws_endpoint`、`bot_name`；webhook：`corp_id`、`agent_secret`、`token`、`encoding_aes_key`、`corp_agent_id`、`api_base_url` |
| 飞书 `feishu` | **websocket**（长连接事件流）/ webhook | 是（流式卡片） | 是 | 是（`root_id`，顶层消息用自身 `message_id`） | `app_id`、`app_secret`、`verification_token`、`encrypt_key` |
| Lark `lark` | 同飞书（同一适配器，`RegionLark` 指向 open.larksuite.com） | 是 | 是 | 是 | 同飞书 |
| Slack `slack` | **websocket**（Socket Mode）/ webhook（Events API） | 是 | 是 | 是（`thread_ts`） | websocket：`app_token` + `bot_token`；webhook：`bot_token` + `signing_secret` |
| Telegram `telegram` | **websocket**（长轮询 getUpdates）/ webhook | 是（消息编辑） | 是 | 是（Forum Topics 的 `message_thread_id`） | `bot_token`；webhook 另有 `secret_token`；`allow_from`（允许的发送人，Telegram 数字用户 ID，逗号分隔，留空所有人可用，群里同样有效）、`allow_groups`（允许的群，群编号如 `-1001234567890`，`*` 放行所有群，留空不在任何群里回答） |
| 钉钉 `dingtalk` | **websocket**（Stream 模式，v0.8.2 起仅支持此模式；升级迁移 000096 会把 webhook 渠道改为 websocket，需在钉钉开发者后台开启 Stream） | 是（AI 卡片） | 是 | 否 | `client_id`、`client_secret`、`card_template_id` |
| Mattermost `mattermost` | **webhook**（仅支持 Outgoing Webhook + REST API） | 是 | 是 | 是（`root_id`） | `site_url`、`bot_token`、`outgoing_token`（必填）、`bot_user_id`、`post_to_main` |
| 微信 `wechat`（iLink 机器人） | **longpoll**（强制；创建时后端强制 `mode=longpoll`、`output_mode=full`） | 否（仅整段输出） | 是 | 否 | `bot_token`、`ilink_bot_id`（均必填） |
| QQ 机器人 `qqbot` | **websocket**（仅支持） | 否 | 否 | 否 | `app_id`、`client_secret`、`api_base_url`、`gateway_url` |
| 云之家 `yunzhijia` | **webhook** / websocket（从 `send_msg_url` 推导 WS 地址） | 否 | 是 | 是（顶层 msgId / 回复 replyRootMsgId） | `send_msg_url`（必填）、`secret`、`app_id`、`app_secret`、`allowed_webhook_host_suffix`、`timeout_seconds` |
| WhatsApp `whatsapp` | **websocket**（强制；whatsmeow 长连接，WhatsApp Web 多设备协议扫码配对，创建时后端强制 `output_mode=full`） | 否（消息高频编辑在非官方客户端上过于显眼） | 是（图片/文档/语音，语音经 ASR 转写后进入 QA；定位和联系人名片写成文字进入 QA） | 否 | `device_jid`（扫码配对后回填，必填；只能绑定本工作区扫码配对得到的设备，或本工作区渠道曾绑定过的号码，其他工作区的设备会被拒绝）、`allow_from`（私聊白名单，逗号分隔号码，`*` 放行所有，留空拒绝全部私聊；不管群聊）、`allow_groups`（群白名单，群编号如 `120363012345678901@g.us`，`*` 放行所有群，留空不在任何群里回答；名单里的群也要 @机器人或回复机器人消息） |

## 内置命令系统

命令框架在 `command.go` / `command_registry.go`：命令只声明意图（`CommandResult.Action`），副作用由 Service 执行；`LooksLikeCommand` 区分"命令尝试"（`/help`）与应透传给 QA 的路径文本（`/api/v2/users`）——前者未注册时回复"未知指令"，后者正常进入问答。

`NewService` 中注册的全部命令：

| 命令 | 实现文件 | 功能 | 副作用 |
| --- | --- | --- | --- |
| `/help [命令名]` | `cmd_help.go` | 列出全部可用指令，或查看某条指令的详细用法 | 无 |
| `/info` | `cmd_info.go` | 展示当前绑定 Agent 的信息与能力：Agent/RAG 模式、启用的知识库清单（`KBSelectionMode` all/selected/none）、Skills、MCP 服务、联网搜索开关、输出模式 | 无 |
| `/search <关键词>` | `cmd_search.go` | 直接对 Agent 可达的知识库做混合检索（向量+关键词），返回原文片段（**不经 AI 总结**）；最多显示 5 条、每条 200 rune，附匹配度百分比。知识库范围与 QA 流水线的 `resolveKnowledgeBasesFromAgent` 一致（含 Agent 模式能力过滤） | 无 |
| `/stop` | `cmd_stop.go` | 中止当前正在进行的回答（可打断长 ReAct 推理链） | `ActionStop`：先移出队列或取消本机 in-flight；再向 StreamManager 写 stop 事件（与 Web 端 StopSession 同机制，支持**跨实例**停止——通过 `im:inflight:` 映射查到 sessionID/messageID）；最后写 Redis `im:stop:` 标记兜底"已排队未执行"的请求 |
| `/clear` | `cmd_clear.go` | 清空对话记忆 | `ActionClear`：软删当前 `ChannelSession`，下一条消息创建全新 WeKnora 会话 |

## 群聊与私聊行为

- `ChatType` 由适配器判定：`direct`（私聊，`ChatID` 为空）或 `group`。
- **飞书/Lark**：群聊中通常需要 @机器人（长连接订阅到的群消息文本带 `@_user_N` 前缀，适配器循环剥除后再处理）；回复时群聊优先走 reply-in-thread（话题回复），若群不支持话题（错误码 230071 等）自动回退普通发消息（`adapter.go` 的 fallback 逻辑）。
- **Slack**：群聊消息来自 `AppMentionEvent`（@机器人）以及 channel/group 的 `MessageEvent`（过滤 `BotID` 非空的机器人消息、非 `file_share` 的 subtype）；回复固定发在 thread 中（`thread_ts` 顶层消息用自身时间戳）。
- **Telegram**：`group`/`supergroup` 判定为群聊，剥除 `@botname` 提及前缀；回复带 `reply_to_message_id`。
- **WhatsApp 与 Telegram 的群白名单（`allow_groups`）**：只在名单里的群回答；留空在任何群里都不回答（谁把号码或 bot 拉进群都一样），`*` 放行所有群。不在名单的群里有人找机器人时，消息在进入问答之前丢弃（不回复、不建会话），每个群第一次时记一条 warn 日志，写出群编号（Telegram 还有群名），搜 `allow_groups` 就能找到，填进名单即可。WhatsApp 在名单里的群也要 @机器人或回复机器人消息才回答；Telegram 收到哪些群消息由 Telegram 决定：默认的隐私模式下只收到发给 bot 的命令和回复 bot 的消息，bot 是群管理员或关掉隐私模式（BotFather `/setprivacy`）就收到群里每一条。只想私聊的 Telegram bot，还可以在 BotFather 用 `/setjoingroups` 禁止别人把它拉进群。
- **Mattermost**：Outgoing Webhook 触发词必须是消息**第一个词**，否则回调解析为空消息（`handler/im.go` 中有针对性的排查日志）；`post_to_main` 凭据控制回帖发主频道还是线程。
- 会话隔离：`user` 模式下同一用户在"私聊"与"群 A""群 B"分别是不同 `ChannelSession`（key 含 `chat_id`）；`thread` 模式下同一线程内所有用户共享会话。

## 文件消息处理

文件和图片会作为 QA 附件处理：文档内容会提供给模型，图片会在模型支持时直接识别。因此，即使渠道未配置文件知识库，机器人也会基于附件内容正常回复。

`knowledge_base_id` 只决定是否将附件额外保存到知识库，必须是渠道所在空间的知识库（受限 API key 还要求在其知识库白名单内），否则创建或更新渠道时返回 400。配置后，保存任务在后台执行，不影响当前 QA 回复，也不会额外发送“已入库”或“解析完成”消息。解析文本最多保留前 500 行且不超过 32 KiB，触及任一限制时模型会得到通用截断提示。附件无法读取、平台不支持下载或文件超过 32 MiB 时，机器人会提示用户改用文字描述或重新发送。

平台送来的富消息若既没有正文也没有附件（视频、贴纸、未支持的卡片等），不会进入 QA——空提问会让改写/意图识别凭空编出一个话题。机器人改为回一句提示，按 `raw_msgtype` 区分「语音」「视频」和通用文案。**人工接管期间这条提示同样不发**：接管的承诺是机器人完全静默（`emptyIncomingMessageReply` 的调用位置排在 `takeoverGate` 之后）。WhatsApp 的语音条带媒体附件，不受这条拦截影响，仍照常走 ASR。

WhatsApp 的定位和联系人名片没有正文，适配器把它们写成文字再进入 QA，控制台里看到的也是这段文字：定位是 `Shared location: 纬度,经度 (名称, 地址)`；名片是 `Shared name card: 名字, 号码`，一次分享几张就有几行，号码没带国家码时后面补上它的 WhatsApp 国际号码。引用一张名片来回复时，被引用的名片同样写成文字。这些不是用户打的字（`isRenderedShare`）：不参与转人工关键词的匹配，也不算进机器人互相对聊的判断。

## 语音消息识别（ASR）

对支持的平台（当前为 WhatsApp，语音条与音频文件均可），用户发来的语音会先经 ASR 转写为文字，再以转写文本作为提问进入正常 QA 流程（`internal/im/voice.go`）：

- **开关复用 Agent 配置**：转写使用渠道所绑定 Agent 的「音频上传 + ASR 模型」设置（`audio_upload_enabled` + `asr_model_id`，即 Web 控制台对话附件语音转写用的同一组配置）。未开启时机器人会回复"当前渠道暂未开启语音识别，请发送文字消息"。
- **转写文本即消息**：会话历史中记录的用户消息就是转写文本，控制台按普通文字消息展示；机器人直接基于转写内容回答，不会复述"我听到了……"。会话标题也会用转写文本生成。
- **限制**：语音大小上限 16 MiB（多数 ASR 服务商限约 25 MB），转写结果超过 4096 字符会截断；识别为空（静音/噪声）或转写失败时提示用户重发或改用文字。
- **格式与时长**：WhatsApp 语音条是 Ogg/Opus。ASR 模型不收这种格式（如智谱 `glm-asr-2512` 只收 wav/mp3）或语音超过模型的单次时长（智谱 30 秒）时，会先转成 WAV、在停顿处分段识别再拼接，见[模型管理](06-models.md)中的语音模型说明。
- **接管期间不转写**：人工接管时机器人静默，语音不会消耗 ASR 调用，只在会话历史里记一条 `[语音消息]` 占位（操作者在 IM 客户端可直接听原语音）。
- **引用语音不转写**：只转写直接发送的语音；引用一条语音再提问时，机器人会按"无法查看语音内容"引导用户文字描述。

## 分析看板

「设置 → 集成 → IM 渠道」页面底部内置一个分析看板（`GET /api/v1/im-analytics`，Viewer 权限即可查看，仅返回聚合计数、不含消息内容），帮助运营者了解客服机器人的使用情况：

- **总览指标**：活跃会话、新增会话、活跃用户、用户消息、机器人回复、人工回复、被接管过的会话（含当前正由人工处理的会话数）、平均响应时长（取 `agent_duration_ms` 的均值）。
- **每日消息量趋势**：按查看者时区的自然日分桶（前端自动传 `tz_offset_minutes`），双色柱状对比用户消息与机器人+人工回复。
- **渠道分布与 Top 用户**：按 IM 渠道统计会话/消息量（渠道删除后历史仍保留标注）；列出发消息最多的前 10 位 IM 用户及其最近活跃日期。
- **口径**：只统计 IM 渠道消息（`messages.channel` 为 `im` / `im_takeover` / `im_manual`），控制台/网页端流量不计入；支持近 7/30/90 天切换与按单个渠道过滤。

实现：聚合 SQL 在 `internal/im/analytics.go`（PostgreSQL 与 SQLite 双方言），前端组件为 `frontend/src/components/IMAnalyticsPanel.vue`。

## 回复中的图片外链（resource:// 改写）

答案里引用知识库图片时，正文中是 `resource://` 或 `local://` / `minio://` 等内部引用，IM 客户端无法直接拉取。`rewriteStorageURLs`（`internal/im/service.go`）在发送前把它们换成可访问的 http(s) URL：

- 各 IM 渠道共用这条转换链路。`resource://` 按资源记录中的所属空间和存储实例生成链接；同一回答可引用多个实例，共享知识库图片使用资源所属空间的实例，无需把全局 `STORAGE_TYPE` 改成相同类型。绑定实例缺失、停用或解析失败时保留原引用并记录 WARN，不回退到全局存储；
- 跨空间图片在签名前检查实际知识库绑定、当前共享权限和智能体知识库范围；仅在答案中出现引用不会获得访问权。共享撤销后不再签发新链接；已签发链接仍按原有效期过期；
- 聊天附件和生成文件在写入时记录实际使用的全局存储实例。历史未绑定资源仅在物理路径能唯一匹配存储位置时补齐绑定，不使用空间默认存储猜测；
- 解析结果**不是** http(s) 时（例如仍是内部 `storage://` 路径），保留原引用并打一条可操作的 WARN，而不是把 IM 端注定加载失败的链接发出去；
- 成功改写的 INFO 日志只记录原引用；签名 URL 仅在 DEBUG 日志中输出。

要让图片正常显示，二选一：

1. **存储后端公网可达**：对象存储使用公网 endpoint（或把 `MINIO_ENDPOINT` 设为公网 host），`resource://` 会回退到后端预签名 URL；
2. **配置 `APP_EXTERNAL_URL`**：`resource://` 改写成 `<APP_EXTERNAL_URL>/r/<token>`，请求经 nginx 的 `location ^~ /r/` 反代回 app。官方前端镜像已内置该 location；自建反代必须补上，否则请求落进 SPA fallback 返回空白页。

默认的 MinIO 内网部署（`minio:9000`）和 `local` 后端只能走第二种。IM 渠道已启用但 `APP_EXTERNAL_URL` 为空时，`LoadAndStartChannels` 会打印一次启动告警（`imImageConfigWarning`）。

图片仍然不显示时，按[图片与文件的对外访问](21-file-access.md)的排查表逐项对照——那里汇总了四种 URL 形式与各渠道的取法。

## MCP OAuth 授权通知（身份绑定）

IM 场景下没有可交互的前端来完成 MCP 服务的会话内 OAuth 授权，因此：

- `withIMIdentity` 给上下文打上 `MCPOAuthNonInteractive` 标记——Agent 遇到未授权的 OAuth MCP 服务时**不阻塞等待**，而是发出一次性 `EventMCPOAuthRequired` 事件；
- `handleMessageStream` 收集这些事件（按 ServiceID 去重），回答结束后由 `buildIMMCPAuthNotice` 生成授权提示追加在回复末尾：若配置了 `APP_EXTERNAL_URL` 且 OAuthManager 可用，则为每个服务生成专属授权链接（回调地址 `<APP_EXTERNAL_URL>/api/v1/mcp-oauth/callback`，主体为 `PrincipalIMUser`，即授权与"租户+渠道+平台+IM 用户"绑定）；否则提示到 WeKnora 管理后台完成授权；
- 用户点链接完成授权后**重新发送原消息**即可使用该 MCP 服务。

```mermaid
flowchart LR
    A["IM 用户提问"] --> B["AgentQA 调用 MCP 工具"]
    B --> C{"MCP 服务已授权?"}
    C -- "是" --> D["正常调用工具并回答"]
    C -- "否 (NonInteractive)" --> E["发出 EventMCPOAuthRequired<br/>(不阻塞, 继续作答)"]
    E --> F["回复末尾追加授权链接<br/>StartAuthorizationForService<br/>(principal = tenant:channel:platform:user)"]
    F --> G["用户浏览器完成 OAuth<br/>回调 /api/v1/mcp-oauth/callback"]
    G --> H["用户重发消息 → 工具可用"]
```

## 配置与运行参考

### 渠道模型与配置（internal/im/types.go）

一个 `IMChannel`（表 `im_channels`）把某个平台机器人绑定到某个 Agent：

| 字段 | 说明 |
| --- | --- |
| `AgentID` | 绑定的自定义智能体；回答走该 Agent 的配置（模型、知识库、Skills、MCP、联网搜索） |
| `Platform` / `Mode` | 平台与接入模式。默认值：mattermost/yunzhijia → `webhook`，wechat → `longpoll`（且强制 `output_mode=full`），whatsapp → `websocket`（且强制 `output_mode=full`），其余 → `websocket` |
| `OutputMode` | `stream`（默认，流式）或 `full`（等完整答案后一次性回复） |
| `Locale` | 回复语言：`zh-CN` / `en-US` / `ja-JP` / `ko-KR` / `ru-RU`，其他值返回 400。留空（默认）使用 `WEKNORA_LANGUAGE`，未设置时为 `zh-CN`。IM 回调请求头里的 `Accept-Language` 来自平台而非提问者，因此不参与决定回复语言 |
| `KnowledgeBaseID` | 可选"文件知识库"。无论是否配置，文件/图片都会下载后供 QA 理解；配置后会额外在后台入库（见下文） |
| `SessionMode` | `user`（默认，按 平台+用户+群 维度映射会话）或 `thread`（按 平台+线程+群 维度，每个顶层消息开新会话） |
| `BotIdentity` | 由平台+模式+凭据推导的机器人唯一标识（`computeBotIdentity`，如 `feishu:<app_id>`、`telegram:<botID>`、`wecom:ws:<bot_id>`），数据库唯一索引防止同一个机器人被配置到两个渠道（`checkDuplicateBot` 返回 `duplicate_bot:` 前缀错误 → HTTP 409） |
| `Credentials` | JSONB 凭据。列表接口（`IMChannelSummary`）**从不返回凭据内容**，只返回 `credentials_configured` 布尔值 |

`ChannelSession`（表 `im_channel_sessions`）把 `(platform, user_id, chat_id, thread_id, tenant_id)` 映射到 WeKnora `session_id`，实现 IM 侧的对话连续性。若底层 Session 被从 Web UI 删除，`HandleMessage` 会检测 `ErrSessionNotFound`，软删陈旧映射并自动重建（修复 #1046、#1499 中"机器人永久失联"的问题）。

#### 渠道管理 API（internal/handler/im.go + routes_agent.go）

| 方法与路径 | 说明 |
| --- | --- |
| `POST /api/v1/agents/:id/im-channels` | 为 Agent 创建渠道（校验 platform 合法性、填充默认 mode/output_mode） |
| `GET /api/v1/agents/:id/im-channels` | 列出 Agent 的渠道（不含凭据） |
| `GET /api/v1/im-channels` | 租户内跨 Agent 渠道总览 |
| `PUT /api/v1/im-channels/:id` | 局部更新（name/mode/output_mode/locale/session_mode/knowledge_base_id/credentials/handoff_config/enabled/agent_id）；`knowledge_base_id` 传空字符串即解除文件知识库 |
| `DELETE /api/v1/im-channels/:id` | 删除 |
| `POST /api/v1/im-channels/:id/toggle` | 启用/停用 |
| `POST /api/v1/wechat/qrcode`、`POST /api/v1/wechat/qrcode/status` | 微信（iLink）扫码绑定：生成二维码并轮询状态 |
| `GET / POST /api/v1/im/callback/:channel_id` | **平台回调地址**（webhook 模式下配置到各平台后台；走平台自身签名校验，不需要 WeKnora API Key） |

Webhook 模式的接入方式就是把 `https://<你的域名>/api/v1/im/callback/<channel_id>` 填到平台的事件订阅/回调地址处；WeKnora 会先响应平台的 URL 验证挑战（`HandleURLVerification`，如飞书的 challenge 回显、企微的 echostr 解密），之后每个回调都过 `VerifyCallback` 签名校验。WebSocket/长连接模式则无需公网回调地址，由 WeKnora 主动连接平台网关。

#### 飞书/Lark 反向代理

credentials.api_base_url 可覆盖 API origin，并同时用作长连接 SDK 的 bootstrap domain。留空分别使用飞书/Lark 默认云地址；私有网络可填 `https://feishu-proxy.example.com`，不在结尾附加具体 API 路径。代理应转发平台 API 与长连接启动请求，启动响应返回的 WebSocket 地址也必须能从 WeKnora 服务器访问。只代理网页控制台不能解决服务器到飞书的网络问题。

```json
{"platform":"feishu","mode":"websocket","credentials":{"app_id":"<app-id>","app_secret":"<app-secret>","api_base_url":"https://feishu-proxy.example.com"}}
```

云之家选择 session_mode=thread 后按话题复用会话，顶层消息启动新线程，回复沿根消息线程继续。钉钉富文本消息会提取可读内容；飞书 post 消息中的图片进入图片处理。output_mode=full 可显示中间过程与输出进度，answer_only 保留最终答案。

#### 长连接的可靠性：leader 选举与 Supervisor

- **多实例 leader 选举**（`service.go`）：websocket/longpoll 渠道在多实例部署（有 Redis）时，通过 `SETNX im:ws:leader:<channelID>`（TTL 15s，每 5s 续期）保证**只有一个实例**维持长连接；非 leader 实例每 10s 重试抢锁，leader 宕机后自动接管。longpoll 渠道停止后保留锁至过期，等 TTL 自然过期，避免新旧实例短暂双写。续期失败（丢失 leader 身份）时走 `handleWSLeadershipLoss`：先停掉本实例的适配器，再把渠道放回抢锁重试循环——重试前会重新读一次数据库中的渠道行，因此期间被删除、禁用或改配置的渠道不会被旧运行时复活。
- **连接保活**（`supervisor.go` 的 `RunSupervised`）：部分 SDK（钉钉、飞书）的内部重连可能出现连接对象存在但无法接收消息的状态，Supervisor 每 6 小时（`defaultRecycleInterval`）主动重建连接，连接失败按 5s 退避重试，把最坏停摆时间限制在回收间隔内。
- **云之家长连接**（`yunzhijia/websocket.go`）：每 15s 发送心跳，45s 内收不到任何数据即判定连接失效并重连；单条连接最长保持 6 小时后主动重建。重连按 1s、2s、5s、10s、30s、60s 退避。

### 人工回复与人工接管（internal/im/manual_reply.go + takeover.go）

对支持的平台（当前为 WhatsApp），管理员可以在 Web 控制台里直接参与 IM 对话：

| 方法与路径 | 说明 |
| --- | --- |
| `POST /api/v1/im-sessions/:session_id/messages` | **人工回复**（Admin+）：以机器人身份把操作者输入的文本/图片/文档直接发给 IM 对方，不触发 AI 回答；成功投递后记录为 `channel=im_manual` 的 assistant 消息 |
| `GET /api/v1/im-sessions/:session_id/handling` | 查询会话当前由谁应答（`bot` / `human`）及自动恢复时间 |
| `PUT /api/v1/im-sessions/:session_id/handling` | **人工接管**（Admin+）：`{"mode":"human","timeout_minutes":60}` 让机器人对该对话静默；`{"mode":"bot"}` 立即交还 |

**WhatsApp 没给号码的人也能回复**：有的私聊只带隐藏编号（LID，看起来像外国号码）。会话的 `metadata.reply_address` 记下这个聊天自己的地址，人工回复和主动发送（`/outbound`，`phone` 填这个编号）都发到那里；记录之前的旧会话，从 whatsmeow 自己的存储里认（`knownHiddenUser`）。

接管期间：

- 机器人完全静默 —— 不回答、不发排队提示；用户消息仍会记录进会话历史（`channel=im_takeover`），供操作者在控制台查看。
- 斜杠指令（`/help`、`/clear` 等）仍然生效；注意用户发 `/clear` 会重建映射并回到 bot 模式。
- `timeout_minutes` 为自动恢复窗口（0 = 直到手动交还，默认 60，范围 5–1440）：窗口内每次人工回复都会把到期时间刷新为「现在 + 窗口」，避免机器人在人工对话中途插话。
- 机器人恢复后，两条历史管线会把接管期间的用户消息与人工回复按时间顺序折叠进上一轮回答（前缀 `[用户消息（人工接管期间）]` / `[人工客服回复]`），保证后续 AI 回答知道人工阶段聊了什么。
- 接管状态存在**当前存活**的 `ChannelSession` 上：即使操作者是在被 `/clear` 归档的历史会话里点的接管，也会自动落到该用户当前活跃的对话上。

### 转人工触发器与通知（internal/im/handoff.go）

在渠道编辑抽屉「连接设置」步骤中可以开启**自动转人工**，配置存放在 `im_channels.handoff_config`（`PUT /api/v1/im-channels/:id` 的 `handoff_config` 字段，Admin+）。两种触发方式，可同时启用：

- **关键词触发**：用户消息包含任一配置关键词（不区分大小写的包含匹配）时立即触发，该消息不再进入 QA 管线，而是记录为 `channel=im_takeover` 的用户消息。注意选择足够具体的关键词（「人工」会误命中「人工智能」）。用户分享的定位和名片不参与匹配：名字里的「Stop」不是要求停止。
- **连续未答触发**：机器人连续 N 条消息未能回答（QA 出错或产出空结果、用户收到兜底致歉语）时触发。计数存放在 `im_channel_sessions.consecutive_failures`，每次成功回答即清零；阈值 0 表示关闭，上限 10。

触发后的动作：

1. **切换人工接管**（仅支持人工回复的平台，当前为 WhatsApp）：会话进入 `handling_mode=human`，窗口时长取配置的 `timeout_minutes`（默认 60，范围 5–1440），到期机器人自动恢复——与手动接管完全同一套状态机，操作者可直接在控制台人工回复。不支持控制台回复的平台只发提示与通知，不静默机器人（否则用户会被晾在原地）。
2. **发送转接提示语**给用户（可配置，留空用内置默认文案），并记录为 assistant 消息供控制台查看。
3. **Webhook 通知**（可选）：异步 POST 到配置地址，8 秒超时、失败仅记日志。`webhook_format` 支持 `generic`（完整 JSON 事件，含 reason/keyword/fallback_count/channel/session/user/消息摘录）以及企业微信 / 钉钉 / 飞书群机器人和 Slack 的文本格式，可直接填对应平台的群机器人 Webhook 地址。

同一会话 10 分钟冷却期内重复触发只切状态、不重复打扰（不再发提示语与通知），防止用户刷关键词轰炸运营群。表单校验要求开启时至少配置一种触发方式，Webhook 必须为 http(s) 地址。

### 运营者收件箱（internal/im/inbox.go）

侧栏「收件箱」是面向客服运营的工作台（入口仅对 admin 显示，接口与人工回复同为 Admin+）：左栏列出当前工作空间的全部 IM 对话，**人工接管中的置顶**、其余按最近消息倒序，可按「待人工 / 未读」过滤；右栏展示对话消息流（接管期消息与人工回复带标签），并内置回复框、接管控制与快捷短语。

- **未读与预览**：`im_channel_sessions` 上的 `operator_unread_count`、`last_message_preview/role/at`、`peer_name`（IM 昵称，来自入站消息的 push name）由 `noteInboxActivity` 在每条消息落库后维护，收件箱列表因此是纯单表查询，不触碰 messages 表。运营者打开会话（`POST /api/v1/im-inbox/sessions/:session_id/read`）或发送人工回复即清零未读。
- **实时推送**：`GET /api/v1/im-inbox/stream` 是 SSE 流——连接先收到 `type=ready`（未读总数），此后每条入站/出站消息、已读操作与接管切换都会推送 `type=session` 事件（更新后的会话条目 + 未读总数）。事件经 Redis Pub/Sub（`im:inbox:event`）跨实例转发，无 Redis 时走进程内 hub；前端据此实时更新列表与角标，打开中的会话自动刷新消息流。侧栏菜单角标在页面外为一次性拉取（有滞后），页面内由 SSE 持续刷新。
- **快捷短语**：按工作空间存放在 `im_quick_replies` 表（每空间一行 JSON），`GET/PUT /api/v1/im-inbox/quick-replies` 整体读写，最多 50 条、每条 500 字。回复框的下拉选择会把短语插入草稿。
- **回复与接管**：复用既有的手动回复（`POST /api/v1/im-sessions/:session_id/messages`）与接管（`PUT .../handling`）接口，因此平台能力一致——当前仅 WhatsApp 支持控制台回复，其他平台的回复框显示提示文案。列表条目的 `manual_reply_supported` 字段即该判断。

列表接口 `GET /api/v1/im-inbox` 支持 `filter=human|unread`、`im_channel_id`、`page/page_size`（默认 100、上限 200），响应含 `items/total/unread_total`。过期的人工接管在列表与事件中一律按 bot 呈现（真实翻转发生在下一条入站消息）。

### 多实例部署要点

所有分布式状态集中定义在 `service.go` 的 Redis key 前缀常量：

| Redis Key | 用途 |
| --- | --- |
| `im:ws:leader:<channelID>` | WebSocket/长轮询渠道 leader 选举（TTL 15s，5s 续期，10s 抢锁重试） |
| `im:dedup:<messageID>` | 跨实例消息去重（TTL 5min） |
| `im:stop:<userKey>` | 跨实例 /stop 预执行标记（TTL 30s） |
| `im:inflight:<userKey>` | userKey → `sessionID:messageID` 映射，供跨实例 /stop 写 StreamManager 停止事件 |
| `im:queue:user:<userKey>` | 全局单用户排队计数 |
| `im:ratelimit:<key>` | 滑动窗口限流（ZSET） |
| `im:global:active` | 全局并发 QA worker 计数（Lua 原子 INCR+校验，TTL 5min 自愈） |

无 Redis（Lite/单实例模式）时全部回退为本地内存实现，功能不变，仅失去跨实例语义。

### 消息处理流程

`IMCallback`（webhook）或长连接回调最终都进入 `Service.HandleMessage`，随后经队列进入 QA 执行：

```mermaid
sequenceDiagram
    autonumber
    participant P as "IM 平台"
    participant H as "IMHandler / 长连接客户端"
    participant A as "Adapter"
    participant S as "im.Service"
    participant Q as "qaQueue (worker 池)"
    participant QA as "SessionService (KnowledgeQA / AgentQA)"
    participant DB as "PostgreSQL / Redis"

    P->>H: 回调 POST /api/v1/im/callback/:channel_id (或 WS 推送)
    H->>A: HandleURLVerification / VerifyCallback (签名校验)
    H->>A: ParseCallback → IncomingMessage
    H-->>P: 立即 ACK（避免平台超时重推）
    H->>S: 异步 HandleMessage(msg, channelID)
    S->>DB: 消息去重 (im:dedup:messageID, TTL 5min)
    S->>S: 超长截断 (4096 rune) / 速率限制 (滑动窗口 10次/60s, 命令豁免)
    alt "斜杠命令 (/help /info /search /stop /clear)"
        S->>S: CommandRegistry.Parse → cmd.Execute → 副作用 (ActionClear / ActionStop)
        S->>A: SendReply / 流式回复命令结果
    else "普通消息（含文件/图片）"
        S->>DB: resolveSession — (platform,user,chat[,thread]) → ChannelSession → WeKnora Session
        S->>Q: Enqueue(qaRequest)（队列满/超限则回复"排队人数较多"）
        Q-->>S: worker 执行 executeQARequest
        S->>DB: 创建 user message + assistant 占位 message
        S->>QA: AgentQA (Agent 模式) 或 KnowledgeQA (RAG 模式) + EventBus
        loop "每 300ms 刷新 (streamFlushInterval)"
            QA-->>S: 思考/工具调用/答案分片 事件
            S->>A: UpdateStreamContent(思考块 + 工具状态行 + 已生成答案)
            A->>P: 更新流式卡片 / 编辑消息
        end
        QA-->>S: EventAgentComplete (最终答案 + 引用)，或 AgentQA 返回
        S->>A: FinalizeStream(仅保留答案, 剥离 think/工具过程) → EndStream
        S->>DB: 回填 assistant message (内容/引用/AgentSteps)
    end
```

关键细节（均见 `service.go`）：

- **去重**：`MessageID` 写入 Redis `im:dedup:`（TTL 5 分钟）或本地 `sync.Map`（单实例模式），IM 平台重推的回调直接跳过。
- **限流**：按 `channelID:userID:chatID[:threadID]` 做滑动窗口限流（默认 60s 内 10 条，可经 `config.IM` 覆盖）；**斜杠命令绕过限流**，保证用户在风暴中仍能 `/stop`。
- **QA 队列**（`qaqueue.go`）：有界队列 + 固定 worker 池（默认 workers=5、队列上限 50、单用户排队上限 3、排队超时 60s），多实例下通过 Redis 计数实现**全局单用户上限**（`im:queue:user:`）与可选的**全局并发闸门**（`im:global:active` + Lua 脚本，`GlobalMaxWorkers` 配置），对下游 LLM 形成背压。排队位置 > 0 时先回一条"排队中"提示。
- **会话解析**：`user` 模式按用户维度共享会话，标题形如"张三 · 群聊 1a2b3c4d"；`thread` 模式每个顶层消息/话题一个会话（Slack thread、飞书话题群、Telegram Forum Topic、Mattermost root_id）。首条消息会异步生成会话标题（`GenerateTitleAsync`）。
- **身份注入**（`withIMIdentity`）：IM 回调走平台签名而非 WeKnora 登录态，因此注入合成身份 `system-<tenantID>` + `PrincipalIMUser`（`tenantID:channelID:platform:userID`）+ Viewer 角色，使组织共享知识库等依赖 UserID 的逻辑正常工作；同时标记 `MCPOAuthNonInteractive`（见[MCP OAuth 授权通知](#mcp-oauth-授权通知-身份绑定)）。
- **流式渲染**（`handleMessageStream` + `think.go` + `tool_display.go`）：订阅 EventBus 的 `EventAgentThought`（思考）、`EventAgentToolCall`/`EventAgentToolResult`（工具状态行，内部工具经 `isToolVisibleToUser` 过滤；快速问答只显示 `query_understand`/`knowledge_search` 两个 RAG 流水线工具）、`EventAgentFinalAnswer`（答案分片）、`EventAgentReferences`（引用）、`EventAgentComplete`。Agent 模式下"乐观答案"在后续又发起工具调用时会被**撤回**进思考块（`retractAgentLiveAnswer`，与 Web 端 superseded preamble 一致）。每 300ms 把缓冲内容整段推送（`UpdateStreamContent` 为替换语义）；`holdbackCutoff` 会扣住跨分片边界的不完整 `provider://` URL、Markdown 图片、XML 标签，避免闪烁半截内容。最终 `FinalizeStream` 只保留答案文本（`StripThinkBlocks`），并把 `<kb/>`、`<web/>` 引用标签与 `<image>` XML 清洗掉、`provider://` 存储 URL 重写为可访问链接（`cleanIMContent` / `rewriteStorageURLs`）。
- **流式收尾**：Agent 模式下，收到 `EventAgentComplete` 或 AgentQA 调用返回（以先到者为准）都会结束流式回复，避免卡片停在「生成中」；完成事件之后产生的错误仍会收集并附在最终回复中。快速问答（KnowledgeQA）的答案流是异步的，以流结束为准。飞书流式卡片在长时间问答期间保持活跃，不会被过期清理提前回收。
- **非流式路径**：渠道 `output_mode=full`、适配器不支持 `StreamSender`、或 `StartStream` 失败时，走 `runQA` 聚合完整答案后 `SendReply` 一次性发送。
- **引用消息**（`Quote`，目前由 WeCom 长连接适配器等填充）：文本引用以 `<quoted_message>` 包裹注入 LLM 上下文（上限 500 rune，区分"引用了机器人自己的回复"）；引用图片/文件/视频等非文本消息时，注入的是"明确告知用户无法查看该内容"的指令，避免模型猜测无法读取的内容。

### 架构总览

#### Adapter 接口（internal/im/adapter.go）

每个平台适配器实现统一的 `Adapter` 接口，把平台差异收敛到四个方法：

```go
type Adapter interface {
    Platform() Platform
    // VerifyCallback 校验回调请求的签名/Token
    VerifyCallback(c *gin.Context) error
    // ParseCallback 把平台原始回调解析为统一的 IncomingMessage（非消息事件返回 nil）
    ParseCallback(c *gin.Context) (*IncomingMessage, error)
    // SendReply 把回复发回 IM 平台
    SendReply(ctx context.Context, incoming *IncomingMessage, reply *ReplyMessage) error
    // HandleURLVerification 处理平台的 URL 验证挑战
    HandleURLVerification(c *gin.Context) bool
}
```

两个**可选**扩展接口决定了平台能力差异：

- `StreamSender` —— 流式回复（`StartStream` → `UpdateStreamContent`（整段替换语义）→ `FinalizeStream`（最终只保留答案，剥离思考/工具过程）→ `EndStream`）。实现者：Feishu/Lark（流式卡片）、DingTalk（AI 卡片，需 `card_template_id`）、Slack、Telegram（消息编辑）、Mattermost、WeCom WebSocket 模式。
- `FileDownloader` —— 从平台下载用户发送的文件/图片（`DownloadFile`）。实现者：除 QQ 机器人外的全部平台（WeCom 两种模式均支持）。

统一消息模型 `IncomingMessage` 携带 `Platform`、`MessageType`（`text`/`file`/`image`）、`UserID`、`ChatID`、`ChatType`（`direct`/`group`）、`Content`、`MessageID`（用于去重）、`FileKey`/`FileName`/`FileSize`、`ThreadID`（话题/线程 ID）、`Quote`（引用消息）等字段。

#### Service 编排（internal/im/service.go）

`im.Service` 是消息处理中枢，职责（见源码注释）：

1. 从 Adapter 接收统一的 `IncomingMessage`；
2. 为该 IM 渠道解析或创建 WeKnora 会话（Session）；
3. 优先分发斜杠命令（不进入 QA 流水线）；
4. 普通消息调用 WeKnora QA 流水线（`KnowledgeQA` / `AgentQA`）；
5. 收集流式回答并通过 Adapter 回发。

平台适配器通过 `AdapterFactory` 注册（`internal/container/container.go` 的 `registerIMAdapterFactories`）：

```go
imService.RegisterAdapterFactory("wecom", wecom.NewFactory())
imService.RegisterAdapterFactory("feishu", feishu.NewFactory(feishu.RegionFeishu))
imService.RegisterAdapterFactory("lark", feishu.NewFactory(feishu.RegionLark)) // Lark 与飞书同一适配器，仅 API 域名不同
imService.RegisterAdapterFactory("slack", slack.NewFactory())
imService.RegisterAdapterFactory("telegram", telegram.NewFactory())
imService.RegisterAdapterFactory("dingtalk", dingtalk.NewFactory())
imService.RegisterAdapterFactory("mattermost", mattermost.NewFactory())
imService.RegisterAdapterFactory("wechat", wechat.NewFactory())
imService.RegisterAdapterFactory("qqbot", qqbot.NewFactory())
imService.RegisterAdapterFactory("yunzhijia", yunzhijia.NewFactory())
imService.RegisterAdapterFactory("whatsapp", whatsapp.NewFactory(db)) // 需要 DB：whatsmeow 会话存主库 whatsmeow_* 表
```

## 实现参考

- 核心框架与编排：`internal/im/`（`adapter.go`、`service.go`、`supervisor.go`、`command*.go`、`qaqueue.go`、`session/stream/think/tool_display` 等）
- 各平台适配器：`internal/im/{wecom,feishu,dingtalk,slack,telegram,mattermost,wechat,qqbot,yunzhijia,whatsapp}/`
- HTTP 接口层：`internal/handler/im.go`
- 路由：`internal/router/routes_agent.go` 的 `RegisterIMRoutes` / `RegisterIMChannelRoutes`
