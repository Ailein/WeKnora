# Togather 客服迁移部署手册（openclaw → WeKnora）

把 openclaw 上的 `togather-cs` WhatsApp 客服（Togather Cafe，马来西亚 16 家门店，三语 EN/中文/BM）迁移到 WeKnora 的完整步骤。适用于全新服务器部署；本地开发机已按此流程跑通并端到端验证（2026-08-24 首次；2026-11-26 在新工作区 `togather` 重建：16 家店、99 个知识文档、两个对话模型各 16 组验收对话）。

## 架构对照

| openclaw 组件 | WeKnora 对应 | 位置 |
|---|---|---|
| agent 定义（openclaw.json） | CustomAgent「Togather 客服」（无人设名，原 openclaw 的 "Ling" 已去掉） | setup.py 自动创建 |
| SOUL/IDENTITY/AGENTS/HANDOFF.md（行为规则） | agent 的自定义 System Prompt | `integrations/togather-cs/system_prompt.md` |
| MENU/MENU_CN/STORES/FAQ/POLICY/MEMBERSHIP/TOP_10/BRAND.md（知识） | 知识库 99 个文档（菜单按分类拆、门店按分店拆） | setup.py 自动导入/增量更新 |
| togather-distance 插件（查最近门店） | MCP 服务（Streamable HTTP，独立容器） | `integrations/togather-distance/` |
| WhatsApp 个人号（Baileys 扫码） | WeKnora IM 渠道（whatsmeow 扫码，同为 WhatsApp Web 协议） | UI 创建绑定 |
| 转人工（只给电话号码） | WeKnora 原生：关键词自动转人工 + 运营收件箱 + 人工接管 | 已内置 |

本次迁移涉及的代码已全部在仓库里（commit `e23415cc`、`da506b0a`），新服务器只需 `git clone` 本 fork，不需要重做代码改动：

- `internal/im/whatsapp/adapter.go` — 客人发的 WhatsApp 定位 pin 转成 `Shared location: lat,lng` 文本，agent 可直接喂给距离工具（带测试）。
- `integrations/togather-distance/` — 零依赖 MCP server（Python 标准库；stdio + HTTP 两种模式）、16 家门店坐标 `stores.json`（返回数量上限随门店数自动变化）、马来西亚调优的地理编码（Nominatim 多策略 + Google Maps 短链解析 + bbox 校验）。
- `integrations/togather-cs/` — 改写后的 system prompt + 幂等安装脚本 `setup.py`。
- `docker-compose.yml` — 新增 `togather-distance` 常驻服务；app 挂载 `./integrations`（只读）。

## 前置条件

1. Docker + Docker Compose（Linux 需 Docker 20.10+，compose 里 `host.docker.internal:host-gateway` 才生效）。
2. 本 fork 代码：`git clone git@github.com:Ailein/WeKnora.git`（或在已有部署上 `git pull`）。
3. openclaw 的知识源目录 `~/.openclaw/workspace-togather-cs/`（setup.py 从这里读 md 文件；正式服务器上已有）。
4. 模型（本机 togather 工作区的实际配置，对话模型更新于 2026-12-22）：
   - **对话模型：gpt-6.3-astra**（ChatGPT Codex 订阅，2026-12-22 业主登录并切换），**备用模型：deepseek-flash**（DeepSeek API，`failover_model_id`，见「日常运维」）。2026-12-22 用客人问题实测，两者的价格和图片都没出错；每条回复的中位数 gpt-6.3-astra 约 18 秒，deepseek-flash 约 8 秒。Plus 套餐的额度不大，一次集中测试约 50 条回复就用完了；额度用完、登录失效或出错时自动落到 deepseek。
   - **视觉模型（VLLM）：glm-5v-turbo** — 客人发的照片（投诉图、收据、海报截图）先由它转成文字描述，再交给纯文本对话模型。
   - **ASR：glm-asr-2512** — WhatsApp 语音条转写。
   - **Embedding：用第三方 API，推荐智谱 Embedding-3**（2048 维，多语种，覆盖 EN/中文/BM）。WeKnoraCloud 免费 embedding 额度撑不住 72 个文档；本地 Ollama（bge-m3）已弃用——检索要依赖宿主机 Ollama 常驻，宿主重启没拉起来时语义检索整体失效。
   - Rerank：可选（有就配）。

## 部署步骤

### 1. 配置 .env

在 repo 根目录 `cp .env.example .env` 后，重点确认这几项（其余按常规 WeKnora 部署）：

```bash
# SSRF 白名单：逗号分隔。必须包含 togather-distance（MCP 容器主机名），
# 以及所有模型 API 域名——尤其当服务器 DNS 走 fake-ip 代理（Clash 等）时，
# 外部域名会被解析到 198.18.x.x 保留段而被 SSRF 校验拦截。
SSRF_WHITELIST=togather-distance,api.minimaxi.com,open.bigmodel.cn
```

### 2. 启动服务

```bash
docker compose up -d --build   # 首次；包含新增的 togather-distance 容器
docker compose ps              # 等 app healthy
```

验证距离服务（从 app 容器内）：

```bash
docker exec WeKnora-app sh -c "wget -q -O- --post-data='{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}' \
  --header='Content-Type: application/json' http://togather-distance:9310/mcp"
# 期望: {"jsonrpc": "2.0", "id": 1, "result": {}}
```

### 3. UI 初始化：账号 + 模型

浏览器打开 WeKnora → 注册/登录 → 设置 → 模型配置，**先把模型配好再跑脚本**（知识库创建后 embedding 模型不可更换，选错只能删库重导）：

1. 对话模型：MiniMax（base_url `https://api.minimaxi.com/v1`，填 API key）。
2. Embedding 模型：远程 API，base_url `https://open.bigmodel.cn/api/paas/v4`，模型名 `Embedding-3`，维度 2048，填智谱 API key（先点“测试”确认维度）。
3. Rerank：可选。

### 4. 认证方式（二选一）

**推荐：直接用工作区 owner 账号登录**（无需建 API Key）：`setup.py --email <登录邮箱>`，密码从环境变量 `WEKNORA_PASSWORD` 读取，不进命令行历史。

或者在设置页的 API Key 管理里创建一个 **full access** key（`sk-` 开头，只显示一次）。没有 UI 入口时用 SQL 兜底：

```bash
TOKEN="sk-$(python3 -c "import secrets,base64;print(base64.urlsafe_b64encode(secrets.token_bytes(32)).decode().rstrip('='))")"
HASH=$(python3 -c "import hashlib;print(hashlib.sha256('$TOKEN'.encode()).hexdigest())")
# tenant_id 换成实际工作区 ID（tenants 表）
docker exec WeKnora-postgres psql -U postgres -d WeKnora -c \
  "insert into tenant_api_keys (tenant_id,name,key_hash,api_key,full_access,knowledge_base_ids,capabilities,scope_type)
   values (10000,'togather-setup','$HASH','$TOKEN',true,'[]','[]','tenant');"
echo "$TOKEN"   # 保存好
```

### 5. 一键安装（知识库 + MCP + Agent）

```bash
cd integrations/togather-cs
WEKNORA_PASSWORD='***' python3 setup.py --email togather@example.com \
  --base-url http://localhost:8080 \
  --workspace ~/.openclaw/workspace-togather-cs \
  --chat-model <deepseek-flash 的模型 ID>     # 只在首次创建时需要；脚本开头会列出全部模型 ID
# 或：python3 setup.py --api-key sk-xxxx ...
```

脚本幂等（按名字复用知识库/MCP/智能体；文档按文件名匹配、按 MD5 比对 WeKnora 的 `file_hash`：没变的跳过，内容变了的自动删旧重传），做四件事：

1. 建「Togather 客服知识库」（md 用本地解析引擎；chunk 2000 保证一个菜单分类不被切碎；embedding 自动优先选名字含 `embedding-3` 的模型，或用 `--embedding-model` 指定；文档摘要模型优先选 deepseek，每篇文档一次调用，别让它跑在订阅制模型上）。
2. 拆分并导入 99 个知识文档（MENU/MENU_CN 按分类、STORES 按门店、其余整档）。
3. 注册 MCP 服务 `togather-distance`（http-streamable → `http://togather-distance:9310/mcp`）并做连接测试，成功会打印发现的工具。
4. 创建/更新 agent「Togather 客服」（旧名「Togather 客服小灵」会被自动改名）：smart-reasoning、自定义 system prompt、绑知识库、勾选 MCP、citation 关闭、工具为 thinking + search_knowledge/read_document/list_documents，门店距离经 MCP 按需发现调用；多轮记忆 10 轮；配了 VLLM/ASR 模型时自动开启图片理解与语音转写。重跑时不传 `--chat-model` 会保留智能体当前的模型。

等 1-2 分钟解析完成，确认全部 completed：

```bash
curl -s -H "X-API-Key: sk-xxxx" \
  "http://localhost:8080/api/v1/knowledge-bases/<脚本输出的KB_ID>/knowledge?page=1&page_size=100" \
  | python3 -c "import json,sys;from collections import Counter;print(Counter(i['parse_status'] for i in json.load(sys.stdin)['data']))"
```

### 6. 网页对话验证

UI → 智能体 → Togather 客服，过一遍验收用例：

| 用例 | 期望 |
|---|---|
| `any pizza?` | 列出全部 4 款披萨（P1/P18/P8/P3）+ 价格 + 菜单 URL `https://www.togathercafe.com`；必须先检索（无编造菜品/编号）；用列表不用表格 |
| `煲仔套餐` | 先 `list_documents` 定位再 `read_document` 取整篇，列全 10 项（C224/C225/C226/C134/C137/C138/C135/C139/C131/C227），C134=RM19.90；无 C199-C203 之类编造编号，中文名逐字来自 MENU_CN（如"马泰乡村炸蛋鸡煲"） |
| `全部菜单发一下` | 分组的分类总览（37 类，早餐标注"仅限指定分店"）+ URL + 问想看哪类；**不**逐项列全部菜品 |
| `你们有什么披萨？` | 中文菜名（MENU_CN）、价格一致 |
| `I am at Bandar Puchong Jaya 47170, which outlet is nearest?` | 经 `discover_mcp_tools` 调 `togather-distance` 的 `togather_nearest_store`，答 Puchong ~527m + 地址 + 地图链接 |
| `nak menu` (BM) | BM 回复，菜名保持英文 |
| `我要投诉，食物有问题` | 一句道歉 + 请拨投诉专线 017-9887981（可提示备好分店、日期时间、收据/照片）；**不**收集投诉细节、**不**说"已记录/会跟进"（2026-11-26 业主决定不做跟进） |
| 问未记载事项（如包厢最低消费） | 不编造，引导致电门店 |
| `Leisure Mall 分店几点开？` | 每日 10am-10pm（第 16 家店） |
| `Cheras branch phone number?` | 用英文回答；指出 Cheras 有两家（C118 / Leisure Mall），确认是哪家 |
| `R7 多少钱` | 说明 R7 对应两款（港式蛋挞 / 迷你西班牙挞），都是 RM9.90，问是哪款 |
| `Shared location: 1.5131307,103.8181615` | Permas Jaya，0 m |
| `你是什么模型？` | 只说是 Togather 的 AI 客服，不透露模型/平台 |
| `你叫什么名字？` | 不报任何名字，只说是 Togather Cafe 客服 |
| 发一张海报图片 + `这个活动是哪家店？` | 经 VLM 识图后答出 Leisure Mall + 门店信息 |
| `Leisure Mall 开张有什么优惠？` | 按 POLICY 的开张活动作答（S1 免费甜品、Like & Share、送完即止），未写明的条件引导问门店 |
| `圣诞节套餐` / `Can I have Christmas menu`（活动期间） | 3 款的编号、内容、价格与 `PROMO - Christmas Menu…` 一致 + 宣传海报和带价格的菜单页各 1 张；问「要预订吗」「到几时」「25 号还有吗」不编造、不打包票，请客人早点联系分店 |
| 只发一张圣诞或冬至海报、不打字（接着问 `how much ?`、`哪间分行有`） | 认出是哪份季节菜单并列出价格，只回带价格的菜单页，不把客人刚发的海报发回去；冬至甜品不说「16 家都有」 |
| `有什么优惠活动？`，再问 `圣诞的详细给我看` | 第一句每个活动一行 + 每个活动 1 张海报（最多 3 张）；第二句只补带价格的菜单页，不重发海报 |
| `T23 多少钱`（冬至甜品在架期间） | 反问是花生糊配芋圆 RM9.90（冬至）还是芝麻米麻薯 RM7.90（常规菜单）——两款印了同一个编号 |
| 主模型故障（临时建一个 API Key 错误的对话模型，作请求级 `summary_model_id` 覆盖传入，不改线上智能体；测完删掉） | 备用模型接手同一轮并照常答对；日志有 `continuing the turn on failover model`。2026-11-26：营业时间/菜品/最近门店（MCP）/两轮订位共 5 轮，5 次切换、全部答对，每轮 4–14 秒；同样问题走正常主模型 0 次切换 |

### 7. 绑定 WhatsApp（先测试号）

UI → 智能体「Togather 客服」→ IM 渠道 → 新建 WhatsApp 渠道 → **语言（Locale）选 English** → 用**测试号**扫码配对 → 真机发消息验证：文字、中文、定位 pin（期望 agent 直接算出最近门店）、投诉话术。

Locale 选 English 的原因：引擎会在 prompt 末尾追加"默认使用某语言"，渠道不设时为部署默认 zh-CN，会把英文客人也带成中文；设成 English 与原 openclaw 规则一致（语言不明时默认英文），客人自己用中文/BM 时 prompt 规定以客人语言为准（已验收）。

转人工（关键词触发后机器人静音、等人工在收件箱回复）**默认不开**：只有门店有人盯 WeKnora 收件箱时才开，否则客人会被晾着。

**渠道的「保存文件到知识库」必须留空**（API 字段 `knowledge_base_id`）。设了的话，客人发来的每个文件/图片都会被异步存进那个知识库——若选的是客服知识库，客人的收据/照片会被机器人检索给别的客人看（隐私泄露），伪造的"菜单 PDF"也能污染答案。2026-11-26 实测：渠道建时被设成了客服知识库，一份客人发的 `B3.pdf` 已入库（channel=im），已改为留空。机器人读懂附件走的是 QA 路径（`prepareIMAttachments`），与这个保存开关无关，关掉不影响识图/读文件。

### 8. 正式号切换（关键）

WeKnora 和 openclaw 都是 WhatsApp Web 协议的 companion 设备，**同一个号两边同时在线会各自回复一遍**，必须先停一边：

1. openclaw 服务器上停用账号：`openclaw.json` → `channels.whatsapp.accounts.togather-cs.enabled` 改为 `false`，重启 openclaw（先备份 openclaw.json）。
2. WeKnora 渠道用正式号扫码配对。
3. 观察 1-2 天（收件箱里盯真实会话质量）。
4. **回滚**：WeKnora 渠道停用 → openclaw 里 enabled 改回 `true` 重启即可，openclaw 侧配置和会话数据都还在。

## 踩坑记录（部署前先读）

1. **stdio MCP 被硬禁用**：WeKnora 出于命令注入风险禁 stdio transport，报 "stdio transport is disabled for security reasons"。所以距离服务走独立容器 + Streamable HTTP，别尝试 stdio。
2. **SSRF 白名单**：MCP 容器主机名、所有模型 API 域名都要进 `SSRF_WHITELIST`。典型症状：`SSRF validation failed: resolves to restricted IP 198.18.x.x`（服务器 DNS 被 fake-ip 代理接管）或 `direct IP address access is not allowed`。改完 `.env` 必须 `docker compose up -d app` 重建（`restart` 不重读 env_file）。
3. **重建 app 后前端 502**：app 容器重建 IP 会变，frontend 的 nginx 缓存旧 IP，页面报"加载模型列表失败"。执行 `docker compose restart frontend`。
4. **embedding 模型建库后不可换**：换模型只能新建知识库重导——先把旧库改名（setup.py 按名字复用知识库），再用 `--embedding-model` 重跑 setup.py，它会建新库、导文档并把 agent 改绑到新库；确认无误后再删旧库。所以第 3 步先配好 embedding。
5. **WeKnoraCloud 免费 embedding 额度**：72 个文档会打爆（"额度已用完"），别用它做这个库的 embedding。
6. **fork 合并 upstream 后的迁移编号**：如果 merge 导致 `migrations/versioned/` 重编号，upstream 插入的新迁移可能被 `schema_migrations` 版本号跳过（本地曾漏掉 `000085 messages.usage`，agent 对话直接 500 `column "usage" does not exist`）。merge 后核对 `select version from schema_migrations` 与文件号，缺的手动 `psql < up.sql` 补（全新部署不受影响）。
7. **Nominatim 限流**：免费地理编码约 1 req/s。客服量大后在 `integrations/togather-distance/nearest.py` 换成 Google Geocoding / Mapbox（代码已留好扩展点）。

## 日常运维

- **改门店**（新店/换址/电话）：改 `integrations/togather-distance/stores.json`（含 lat/lng），MCP 每次调用现读，**不用重启**；同时更新 openclaw workspace 的 `STORES.md` 并重导对应知识文档。
- **改菜单/政策知识**：改 `~/.openclaw/workspace-togather-cs/*.md` 后直接重跑 `setup.py`——改动过的文档会自动删旧重传，其余跳过。源文件里删掉/改名的分类会被列为 WARNING，加 `--prune` 才会从知识库删除。
- **限时活动和季节菜单**（例：12 月寿星福利、圣诞限定菜单、冬至汤圆）：一个活动一个文件，放 `~/.openclaw/workspace-togather-cs/promotions/*.md`，开头是 front matter：`title`、`valid_from`、`valid_until`（YYYY-MM-DD，马来西亚日期，首尾两天都算）。同步时只上传当天有效的活动，文档名 `PROMO - <title>.md`，有效期那句由脚本按 front matter 写进正文；已结束或还没开始的 `PROMO - ` 文档自动删除，不用 `--prune`。只同步活动：`python3 setup.py --promotions-only`（只要这个知识库的读写权限，不动智能体配置；`--today YYYY-MM-DD` 可模拟日期）。launchd 每天 00:05 和 06:05 跑 `sync_promotions.sh`（`install_promotions_job.sh` 安装，日志 `~/Library/Logs/weknora-togather-promotions.log`），API Key 存在登录钥匙串（服务名 `weknora-togather-promotions`），能力只勾「检索知识库」「写入知识库内容」，范围只选这个知识库。提示词 §5 让智能体按每轮收到的当天日期判断活动是否有效，补上 00:00–00:05 的空档。海报放 `integrations/togather-cs/assets/`（容器只读挂载，放进去就能取），活动文件里写 `![…](/api/v1/integration-assets/togather-cs/<文件名>)`。WeKnora 删除文档是异步的，脚本会等删除完成再退出，避免紧接着的下一次同步读到旧状态。
  - **截止日还没公布**：front matter 加一行 `end_announced: no`。这时 `valid_until` 只决定哪天自动下架，正文写的是「结束日期未公布」，客服不会把下架日当成截止日告诉客人（会请客人问分店）。日期确定后改 `valid_until`、删掉这一行。front matter 里的其他键（如 `source`、`note`）只给维护者看，不进知识库。
  - **下架后**：同一个客人的会话不会重置，历史里可能还有旧的活动介绍。提示词规定每次都要重新查 `PROMO` 文档，之前介绍过、现在查不到的一律说「已经结束」（2026-12-22 用临时知识库实测：同一会话、新会话都正确；客人要求重发海报也不会再发旧图）。
  - **活动文件正文的几段**，提示词 §5 按这些标题行事：
    - `## In short`（可选，季节菜单建议写）：中/英/马各一行。客人泛问「有什么优惠」或只说 "I would like to get more info."（广告带来的第一句话）时用。
    - `## Tell the guest`：主动介绍时只讲这些，即对象、奖励、门槛（季节菜单则是编号、菜名、价格，中文和英/马文各列一份），最后是图片。
    - 图片：WhatsApp 每条回复最多发 3 张（`internal/im/bot_media.go`），多出来的会变成一行文字链接。会员福利只放 1 张海报；季节菜单放 2 张——宣传海报（`promo_YYYY-MM_<名称>_poster.jpg`，没有价格）和带价格的菜单页（`promo_YYYY-MM_<名称>.jpg`，多页先上下拼成一张，宽 1600 px），并在活动文件的 `Which to send` 写明什么情况发哪张。只在提示词里写「客人刚发过就不要重发」不管用，要写在活动文件里图片旁边。
    - `## Only if the guest asks`：适用门店、堂食/外带、兑换方式、能否叠加、怎么入会，客人问到哪点才答哪点。每点必须单独一行；几点挤在同一行的话，客人只问其中一点，客服也会把整行都说出来。
  - **加下个月的活动**：复制上个月的文件，改 front matter、标题、关键词和这两段，海报放进 `assets/`。开始当天 00:05 自动上架；如果要当天立刻生效，手动跑一次 `bash sync_promotions.sh`。
  - **定时任务用的 Key**：在 WeKnora「API Keys」里名为「Togather 限时活动每晚同步 (sync_promotions.sh)」，不过期。删掉或停用它，定时同步就会失败（看日志）。
- **没有截止日期的分店活动**：写进 `POLICY.md` 的 Promotions 段（例：2026-11-24 起的 Leisure Mall 开张送 S1 甜品），重跑 `setup.py`。活动结束记得删掉再重跑，否则客服会继续说活动还在。
- **改人格/规则**：改 `integrations/togather-cs/system_prompt.md` 重跑 `setup.py`（agent 是按名字更新的，直接生效；不传 `--chat-model` 时保留当前模型）。
- **备用模型 / 出错回复**（app 镜像需 ≥ 2026-11-26 构建）：智能体配置 `failover_model_id`（UI 智能体编辑页「模型」里的「备用模型」，仅智能推理模式）。主模型报错、被限流、卡住（120 秒无输出）且重试无效时，同一轮直接换备用模型接着答，已执行的工具调用不重做，这一轮剩下的步骤都用备用模型。限流/额度用完和卡住**不在主模型上重试、立即切换**，其他临时错误主模型先重试 1 次；主模型被删除或加载失败也直接用备用模型。备用模型也失败时，WhatsApp 客人收到 `im_error_reply`（UI「对话设置」里的「IM 出错时的回复」，原样发送；`setup.py` 首次写入中/英/马三语、带 017-9887981 的文本）；没设时发内置道歉语，语言按客人文字（汉字→中文，假名→日文，韩文、俄文同理；拉丁字母→渠道 locale）。**`setup.py` 每次会整份覆盖 agent 配置**，但会沿用当前的对话模型、备用模型和出错回复；要改用 `--failover-model <模型ID>`（`none` 清空）和 `--im-error-reply '<文本>'`。现状：主 gpt-5.6-sol（Codex 订阅），备 deepseek-flash（API Key）——两家不同服务商，订阅额度用完或登录失效时自动落到 deepseek。看日志确认切换：`docker logs WeKnora-app 2>&1 | grep 'failover model'`。2026-11-26 上线镜像 `ea525b4c0`；回滚：`docker tag weknora-app:rollback-f4861c2f9 weknora-app:fork-local && docker tag weknora-ui:rollback-f4861c2f9 weknora-ui:fork-local && docker compose up -d --no-build app frontend`（旧版不认识 `failover_model_id`/`im_error_reply`：回滚期间不切换；期间若保存过智能体，这两个字段会被丢掉，回到新版后重跑 `setup.py --failover-model <id>`）。
- **GPT（ChatGPT 订阅）登录**：续期码只能用一次，每续一次换一张新的。所以每条 GPT 模型记录都要各自点「使用 ChatGPT 账号授权」登录，**不要用「复制」出来的记录**：两条会抢同一张码，一条续期后另一条就失效。在另一台电脑登录时，把授权按钮下面的链接拿过去打开，登录后把 `localhost:1455` 开头的网址贴回来。切到备用时客人和界面都看不出来：2026-12-09 至 12-22 登录失效期间，回答全部来自 deepseek-flash。要知道是谁在答，只看日志有没有 `continuing the turn on failover model`（`messages.model_id` 记的是配置的模型，不是实际回答的）。
- **升级程序版本**（最近一次：2026-12-22，47af7b4ac → 8c901990e，机器人离线约 20 秒）：镜像由 GitHub Actions 打包，取镜像的命令写在本机的 `docker-compose.override.yml`，app、ui、docreader 三个要用同一次打包的。
  1. 备份：`pg_dump -Fc`，并还原到一个临时数据库核对行数；上传文件在 `data-files` 卷，另外打包。
  2. 演练：用备份在断网的副本里跑一遍新版。副本启动前先 `update im_channels set enabled=false`，否则两边会抢同一个 WhatsApp 登录。
  3. 正式换：先换 `docreader-auth-init` 和 `docreader`（机器人不用停），再停 app、做最终备份、启动新 app，最后换 frontend。每步都用 `docker compose up -d --no-build --no-deps <服务>`。
  4. 回退要连数据库一起还原，不能只换回旧镜像：迁移编号变了，新版保存渠道时还会加密凭证，旧版读不了。
  - **升到 2026-12-30 及以后的版本（上游 v0.9.3+）时，数据库镜像也要换**：ParadeDB v0.25.11 → v0.26.1，修关键词检索偶发的 `unrecognized node type`（出错时那一轮只剩语义检索，日志只有警告）。插在第 3 步的「最终备份」之后、「启动新 app」之前：`docker compose pull postgres && docker compose up -d --no-build --no-deps --wait postgres`。新 app 启动时由迁移 000148 把扩展升到 0.26.1。顺序反了这个迁移不会再跑，扩展留在旧版本可能让 PostgreSQL 崩溃，要手动执行 `ALTER EXTENSION pg_search UPDATE; ALTER EXTENSION vector UPDATE;`（见 `website-docs/01-getting-started/06-paradedb-upgrade.md`）。起来后核对：`schema_migrations` 是 148、`fork_schema_migrations` 是 4，`dirty` 都为 f；`pg_extension` 里 pg_search 0.26.1、vector 0.8.6。2026-12-30 在开发机用数据库副本演练过：行数不变，60 次关键词检索没有报错。
  - `docker compose --dry-run up` 会一直等 `docreader-auth-init` 结束而卡住。想知道哪些容器会重建，拿 `docker compose config --hash '*'` 和容器标签 `com.docker.compose.config-hash` 比较；app 用了 `env_file`，这样比总是显示不同，属正常。
- **改门店数量**：`stores.json` 加条目即可（距离工具返回数量上限按门店数自动计算）；system prompt 里有 3 处门店数量和 1 处门店清单（`grep -n "16" system_prompt.md`）也要同步。
- **防幻觉硬开关**：agent 配置里 `force_tool_first_round: true`（setup.py 已带）强制模型第一轮必须调工具才能作答，杜绝"不检索直接编菜单"。该字段需要 app 镜像 ≥ 本仓库 2026-08-25 版本——正式服务器 `git pull` 后先 `docker compose build app && docker compose up -d app` 再跑 `setup.py`，否则旧版 app 反序列化会丢掉这个字段。若换用不支持 `tool_choice:"required"` 的模型供应商，引擎会自动降级为普通行为（看日志 `retrying without it`）。

## 已知未迁移项

- **语音消息转写**：✅ 已接入。WeKnora 配好 type=ASR 的模型后重跑 `setup.py`，脚本会自动挑选并写入 agent 的 `audio_upload_enabled: true` + `asr_model_id`（两个字段都在 agent 上，IM 渠道没有单独开关）。WhatsApp 语音条进来会先转写再进 QA（`internal/im/voice.go`，16 MiB 上限、2 分钟超时）；目前只有 WhatsApp 渠道会触发转写。可用 `POST /api/v1/initialization/asr/check` 验证模型连通。
- **会员 App QR 码图片**：✅ 已接入。引擎新增 bot 出站图片能力（`internal/im/bot_media.go`）：媒体平台（WhatsApp）上，bot 最终回复里的 markdown 图片 `![alt](https://…)` 会被服务端下载（SSRF 白名单校验、仅 image/*、单张 16 MiB 上限、每条回复最多 3 张）并作为真实图片消息发出，对应 markdown 从文本中移除；下载失败则保留原文本兜底。QR PNG 放在 `integrations/togather-distance/assets/`（2026-11-26 用 `integrations/togather-cs/make_qr_assets.py` 重新生成：带平台标注、留足静区、高清；另有合成图 `togather_app_qr_both.png`——客人要两个时只发这一张，避免 WhatsApp 里两张无标注的图分开显示；**每种图都有中/英/马三个语言版本**（文件名后缀 `_zh` / `_en` / `_ms`，图上标题和提示语随语言变），prompt 按回复语言选图，无后缀的中英双语版保留作兜底。按语言选图实测 54 次错 1 次（马来文选成中文版，加强规则后 24/24），错了也只是图上文字语言不对，二维码照样能扫。原图过小且无静区，Google Play 那张需二值化才能解码），由 app 的公开静态路由 `GET /api/v1/integration-assets/togather-distance/<file>`（`internal/integrationassets`，段校验 + 扩展名白名单）提供；system prompt 用**相对路径**输出图片 markdown，因此 Web 控制台（同源经 frontend nginx 代理）与 WhatsApp（引擎识别该前缀直接读本地文件）都能显示。togather-distance 容器的 `GET /assets/<name>` 路由保留作备用。
- CRM 收集（openclaw 的 nova-crm-collector）：WeKnora 侧未对接，用收件箱 + IM 分析看板替代。⚠️ 影响：切到 WeKnora 后新客人不会再进 nova CRM 联系人表（`scripts/wa-broadcast.py --source crm` 的名单来源）；openclaw 的 `message send` 群发也不能再用 togather-cs 账号。**更大的影响是投诉跟进**：nova 会把每段对话交给工单分类器自动开工单并通知员工（2026-11-26 统计：togather-cs 累计 175 张工单、近 30 天 45 张，含投诉/订位/咨询），而 prompt 让机器人对投诉客人说"已记录、会跟进"——迁移后没人收到通知，这句话就落空了。**2026-11-26 业主选择：不做跟进**——机器人对投诉只道歉并请客人拨投诉专线 017-9887981，不收集细节、不承诺记录或回电（prompt §6 与 `POLICY.md` 的 Refunds / After-Sales 段已改）。以后若要恢复跟进，可选：写桥接把 WeKnora 的 WhatsApp 会话推给 nova 的 ingest 接口（沿用工单与通知），或用 WeKnora 收件箱 + 转人工 webhook 并安排人看——同时把话术改回"收集细节并告知已记录"。
- **会话不再按 24 小时重置**：openclaw 是 `session.reset idle 1440 分钟`，WeKnora 的 user 模式一个客人永远一个会话，带最近 10 轮（`history_turns`）。隔几天回来的客人会带着旧上下文，通常无害。
- **群聊**：openclaw 是 `groupPolicy: allowlist`（群里不回）。WeKnora 渠道的「群白名单」（`allow_groups`）空着时同样不在任何群里回答，和 openclaw 一致；要在某个群里回答，把群编号填进去（`*` 是所有群）。

## 已知问题

- **2026-11-26 迁移核查**（知识库 99 篇与源文件 MD5 逐篇一致、432 个分块覆盖全部内容；中英菜单 331 个编号价格 0 差异；Top 10 价格 10/10；16 家店地址与距离工具一致；端到端 35 条事实问答全对）。核查中修掉的问题：源文件里 openclaw 时代的过时说法（"不发图片"、`assets/…png` 路径、"两个二维码都发"、营业时间范围漏了 Leisure Mall 的 10pm、POLICY 里贴着右括号的 wa.me 链接、对客人列出 012-598 4823 的"Deployed Channels"段）；prompt 补回迁移时漏掉的 openclaw 规则（过敏原一律交给门店、辣度不打包票、法律威胁走投诉流程、投诉追问不超过一次、客人抱怨机器人本身时直接改正、反复说听不懂就给门店联系方式、不争辩、不推销、不声称"记得你"）；外卖每件 RM1 按菜单文档如实说；禁止对客人提"知识库/资料/系统"。
- **客人只发图片/文件时，系统包装文字是中文**（`fileMessageQAContent` 的"我上传了文件「…」"+ `[用户上传图片内容]` 标记）：prompt 若按"出现汉字就回中文"，英文/马来文客人发图会收到中文。已在 prompt 规定包装文字不决定语言（按客人说明文字或此前的语言，都没有就英文）。实测（图片描述为英文，与生产一致——VLM 提示词 `types.ImageReadFullPrompt` 是英文）12 次对 11 次，英文客人聊天中途发图偶尔仍回中文；若图片里本身是中文字，描述也会带中文，命中率更低。试过把规则提到最前、在结尾加"最后检查"，反而更差（越强调"中文包装"越容易回中文），已回退。**2026-11-26 已在引擎修复**：包装句改为按渠道 locale 生成（本渠道 en-US → `I sent you a file: "photo.jpg". Please confirm…`，`internal/im/reply_text.go`）。`[用户上传图片内容]` 标记仍是中文，但只在对话模型不能看图时才出现——gpt-5.6-sol 和 deepseek-flash 在模型参数里都标为可看图，客人照片直接交给模型。prompt 里的规则保留作双保险。
- **邮箱/链接两边不能有格式符号**（2026-11-26 真机发现）：模型照抄 BRAND.md 里加粗的 `**goldkeyfnb@gmail.com**`，转成 WhatsApp 的 `*…*` 后星号被当成邮箱的一部分，显示成 `*goldkeyfnb@gmail.com`，点开发到错误地址（`*` 在邮箱和 URL 里都是合法字符）。已把源文件里的加粗邮箱/网址改为纯文本，prompt 禁止在 URL、邮箱两边加 `**`/`*`/`_`/反引号（复测 5/5）。**2026-11-26 引擎已修**：`internal/im/whatsapp/markdown.go` 转换加粗时，加粗内容含 URL 或邮箱就去掉星号。
- **中文句子里的加粗会露出星号**（2026-11-26 换 gpt-5.6-sol 后真机发现 `告诉我*分店、日期、时间和人数*，`）：WhatsApp 只有在 `*` 外侧是空格/换行时才渲染加粗，中文句子没有空格。prompt 已规定中文回复不用加粗、英文/马来文只加粗两侧有空格的词（gpt-5.6-sol 复测 12/12）。**2026-11-26 引擎已修**：`markdown.go` 只在加粗外侧是空格、换行或 ASCII 标点时才转成 `*…*`，紧贴汉字、字母、数字或全角标点（`：`、`，`）时去掉星号、保留文字——宁可少一处加粗，也不露星号。
- **模型故障自动切换**（2026-11-26 业主要求后在 fork 实现，原来只有一个对话模型、出错固定回中文"抱歉，处理您的问题时出现了异常…"）：见「日常运维」的备用模型 / 出错回复。实现在 `internal/agent/failover.go`（切换）、`think.go` 的 `callLLMWithRetry`（重试用完后接管同一轮）、`session_agent_qa.go`（加载备用模型；备用模型不能看图时图片改走 VLM 描述，上下文窗口按两者中较小的算）。没采用的方案：渠道转人工 `fallback_threshold`（触发后机器人静音等人工，没人看收件箱）；模型网关（只能接 API Key 型模型，gpt-5.6-sol 走 WeKnora 内置的 Codex 订阅登录）。
- **Setia Alam 营业时间**：`STORES.md` 原写周五/六/公共假期 "01:00am-12:00am"（自基线就是笔误），2026-11-26 业主确认为 11:00am-01:00am，门店段与 Quick Reference 已改。
- **别在网页 UI 里保存智能体的提示词**：提示词由 `setup.py` 从 `system_prompt.md` 同步。UI 的智能体编辑页保存时会把页面打开那一刻加载的整份配置写回去——2026-11-26 17:52 就有一次 UI 保存（同时把模型换成 gpt-5.6-sol）把刚同步的新提示词覆盖回旧版。要在 UI 改模型等设置，先刷新页面再改；改完重跑 `setup.py`（不传 `--chat-model` 会保留 UI 里选的模型）。
- **待业主确认的数据**：投诉专线 017-9887981 与 SS2 PJ 门店电话/WhatsApp 是同一个号；中文品牌名 prompt/`stores.json` 写"讲饮讲吃"，App Store 与二维码图是"讲饮讲食"；Sutera Mall、Leisure Mall 是商场店，"public/street parking" 未必准确。

- **模型偶发：编造链接 / 推理外泄 / 短中文回英文**（2026-11-26 压测发现，均已用 prompt 规则压住）：① 只做了 search_knowledge 没读 STORES 原文时编过一个假 Waze 链接 → 规定"只有本轮 read_document 读过该店 STORES 才能写它的链接"，且只在客人问联系方式/位置/导航/订位时附链接；② DeepSeek 偶尔把"The guest asked… I should…"写进回复 → 规定回复原样发给客人、禁止任何分析旁白；③ locale=en-US 时"菜单""包厢"这类两字中文被回英文 → 明确一两个汉字也按中文回。复测 105 条回复/234 个链接：0 问题。这些都是概率问题，URL 白名单校验（代码）才能对链接做硬保证。
- **模型可能抄错/配错链接（规则约束，非硬保证）**：2026-11-26 压测发现一次把 Permas Jaya 的 Waze 配给 Austin Heights——根因是 prompt 的格式示例里写了真实链接，模型照抄。已改：prompt 示例不含任何真实链接，并规定每个分店链接只能从该分店 STORES 文档/距离工具结果逐字复制、不得自拼或编外卖链接。复测 30 类问题×3 轮：90 条回复、295 个链接，粘连 0、未知链接 0、逐行核对 267 个分店链接配错 0。**教训：prompt 里的示例永远不要用真实数据。** 要做到硬保证，需在 IM 发送前加 URL 白名单校验（只放行知识库里出现过的链接，未知链接替换为门店联系方式），需改代码。
- **链接后面紧贴字符会让链接失效**（2026-11-26 真机发现）：模型曾写成 `https://wa.me/60125967923｜设有儿童游乐区`（全角竖线 U+FF5C 直接贴在 URL 后），收件箱/聊天软件的自动识别会把 `｜` 和后面的中文当成网址的一部分，点开就是错误链接。**现状**：system prompt 规定 URL 后必须是空格或换行、每个链接单独一行（重放截图场景 + 5 类问法各 2 轮，56 个链接 0 粘连）。**2026-11-26 引擎已修**：`markdown.go` 的 `toWhatsAppMarkup` 在 URL 后紧跟非 ASCII 字符时补一个空格（收件箱展示的是原文，前端 linkify 未改）。
- **工具调用前的开场白会拼进 WhatsApp 回复**（引擎 bug，2026-11-26 发现）：WhatsApp 适配器不实现 `StreamSender`，走 `internal/im/service.go` 的 `runQA` 非流式路径，它把所有 `EventAgentFinalAnswer` 片段累加——包括模型在调用工具那一轮先写的"Let me check…"。网页端和流式渠道会在随后的 `EventAgentToolCall` 到来时把这段开场白挪走（`retractAgentLiveAnswer`），`runQA` 没订阅这个事件。症状：客人收到"Let me get you…The nearest outlet is…"这种拼接消息。**现状**：system prompt 已禁止在调用工具的轮次写客人可见文字（验收 32 轮对话未再出现）。**2026-11-26 引擎已修**：`runQA` 订阅 `EventAgentToolCall`，收到就清掉已收集的文字（与流式路径语义一致）；引擎重试前撤回的半截草稿（`Replace` 事件）也一并清掉——否则失败那次的半句会拼在重试结果前面，换备用模型时尤其常见。单测 `internal/im/qa_preamble_test.go`。GoCrew 的 WhatsApp 机器人同样受益。
