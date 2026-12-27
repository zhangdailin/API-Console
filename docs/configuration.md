# 配置完整指南

## 1. 文件与加载方式

```bash
cp config.example.json config.json
go run ./cmd/server -config ./config.json
```

Windows 用 `Copy-Item config.example.json config.json`。JSON 是推荐格式：YAML 解析器只支持扁平 key:value，不是完整 YAML 实现，不能依赖嵌套对象或列表语法。

不带 `-config` 时依次寻找 config.json、config.yaml、config.yml；均不存在时启动失败。字段以 [Config 实现](../internal/config/config.go) 为准，示例文件不是所有内部默认值的完整副本。

## 2. 配置优先级与生效时间

| 阶段 | 行为 |
|---|---|
| 文件加载 | 解码、默认值及边界归一化 |
| 密钥与 Redis 初始化 | 使用初始化时的配置建立存储和凭据加密 |
| Redis 配置恢复 | `<redis_prefix>settings:config` 中已保存设置可覆盖文件 |
| 管理保存 | 基于 Redis 最新值应用增量补丁，持久化成功后发布新快照 |
| 请求读取 | 支持动态配置的组件读取当前快照 |

不要把所有字段都理解为热更新。监听端口、路由注册的 admin_path、Redis 连接和已建立的加密主密钥等初始化属性，修改后需要重启并确认真实运行值。尤其 admin_path 页面会继续使用启动时注册的路径。

文件配置和 Redis 保存值不一致时，先查看管理端实际值；不能通过反复改文件解决 Redis 覆盖。管理列表不返回 admin_token 明文，管理保存也不接受修改它。 如果另一个副本在本次保存读写之间提交了新配置，保存返回 HTTP 409，请重新加载后再提交。控制台只提交自加载后修改的字段。其他副本每三秒尝试同步已提交的运行配置。

管理页保存时，`admin_password` / `admin_pass` 的空字符串、纯空白或 `null` 表示保留现有密码；后端禁止保存空管理员密码。普通配置修改保留部署管理的 `admin_token`。修改管理密码或用户名会原子更新 Redis 会话版本，所有旧会话随即失效，需要重新登录。Redis 不可用时不接受缓存会话，也不创建临时本地会话；恢复后未撤销且未过期的持久会话仍可使用。登录、Basic Auth 和密码请求头共用每 IP 的失败预算（15 分钟补充 5 次）；正常会话访问和成功的密码认证不消耗预算。

## 3. 基础、安全与存储字段

密码登录、Basic Auth 和密码请求头每次读取 Redis 中的权威管理凭据；共享配置读取失败、损坏或撤权后丢失时返回 503，不回退到副本启动时的旧密码。旧副本保存配置时会原子核对管理凭据，凭据已在其他副本变更则拒绝保存，避免普通设置修改复活旧密码。此时需要重启旧副本以重新加载配置。

使用会话 Cookie 的 POST、PUT、PATCH、DELETE 等写请求必须带与当前服务协议和 Host 一致的 `Origin`，有正文时必须使用 `application/json`；读取请求不受此限制。命令行可以使用显式管理令牌或 Basic Auth。反向代理应传递正确的 Host，并在 `trusted_proxies` 中声明实际代理，HTTPS 终止代理需设置 `X-Forwarded-Proto: https`。

`/api/login` 只接受一个 JSON 文档，正文最多 8 KiB，用户名最多 256 字节、密码最多 4096 字节；超限正文返回 413，字段或 JSON 格式错误返回 400，非 JSON 类型返回 415。进程同时最多解析 32 个登录请求，容量满返回 503；失败预算耗尽时不读取正文。

| 字段 | 默认 / 示例 | 说明 |
|---|---|---|
| `port` | `3002` | 字符串端口，监听 `:port`，不是只绑定 loopback |
| `admin_user` | `admin` | 管理登录名 |
| `admin_pass` | 空值生成 16 位随机密码 | 启动日志提示；生产应显式持久配置 |
| `admin_path` | `/admin` | 页面路径，改动需重启 |
| `admin_token` | 无默认公共令牌 | 兼容管理身份；不等同推理 API Key |
| `credential_encryption_key_file` | `data/credential.key` | 相对路径按配置文件目录解析 |
| `redis_addr` / `redis_password` / `redis_db` | 示例 `127.0.0.1:6379` / 空 / 0 | 连接和认证 |
| `redis_prefix` | `orchids:` | 兼容旧数据命名，改变会切换逻辑数据空间 |
| `redis_pool_size` | 实现按配置处理 | Redis 连接池，不是 HTTP 账号并发 |
| `response_store_ttl_hours` | 720 小时 | 响应、续接和桥接压缩状态的保留配置 |
| `deployment_instance_id` | 示例为空 | 多实例设置不同身份 |
| `media_dir` | `data/tmp` | 保留的运行目录字段，不证明存在媒体生成接口 |
| `trusted_proxies` | 空 | 只填实际代理 IP / CIDR |
| `debug_enabled` | false | 诊断开关；pprof 路由还受启动注册和管理鉴权约束 |
| `verbose_diagnostics` | false | 仅 debug_enabled 同时为 true 才生效 |

## 4. 凭据主密钥

环境变量 `ORCHIDS_CREDENTIAL_ENCRYPTION_KEY` 优先于密钥文件。支持 32 字节主密钥对应的 base64、hex 或原文表示；不要把任意长度密码当成合法主密钥。

首次可独占创建密钥文件；并发创建时读取已存在文件。Redis 账号凭据使用 AES-GCM，配置密钥后拒绝旧明文记录，不自动迁移或改写；已有 `enc:v1` 密文但缺密钥或解密失败会报错，不能当成空凭据继续运行。

备份必须包含 Redis、有效密钥来源和配置。多实例共享相同密钥。更名时不能随意更改密钥、加密派生域或 Redis 前缀。

## 5. 并发与连接容量

生成期限、输出缺省及重试预算已固化，见本文末尾。以下保留部署容量参数：

| 字段 | 默认 / 行为 |
|---|---|
| `concurrency_limit` | 100，最大 1000000；进程满时立即拒绝 |
| `provider_concurrency_limits` | 三通道各自的本进程入口容量，非正关闭该限制 |
| `stream_flush_interval_ms` | 默认 2 毫秒、最大 20；负值关闭合并刷新 |
| `upstream_max_conns_per_host` | HTTP 连接配额；浏览器 HTTP/2 同时限制在途请求 |
| `upstream_max_idle_conns_per_host` | 空闲连接复用容量 |

Key 和账号并发限制与入口容量叠加。上游 HTTP、响应头、流空闲、父上下文及边缘代理期限互相独立，最先触发者结束请求；固定预算不保证边缘代理可以等待同样长的时间。

## 6. 自动刷新：不能混淆两个周期

`TokenRefreshInterval` 固定为 1 分钟，`AutoRefreshToken` 固定开启，`LoadBalancerCacheTTL` 固定为 5 秒；这些字段用 json:"-"，不应指导用户通过 JSON 配置修改。

1 分钟是调度检查周期，**不等于每分钟对所有账号读取完整目录和额度**。账号目录 / 套餐 / 额度观察依据到期状态与通常 30 分钟的新鲜度门槛决定；独立模型目录循环启动延迟 30 秒、随后每 30 分钟执行。手工检查可额外验证凭据，且与后台共享本进程账号刷新租约。

| 通道 | 刷新侧重点 |
|---|---|
| WorkBuddy | 令牌、目录、信用额度 |
| Cline | OAuth、套餐与免费 / ClinePass 推荐目录，不提供统一数值余额 |
| Grok | Build：OAuth、Build 身份、账单与目录观察；Web SSO：grok.com 身份与 auto / fast 额度窗口（每 30 分钟，失败后至少间隔 10 分钟重试） |

观察读取失败保留旧快照，不能补造余额或把认证成功等同于额度恢复。WorkBuddy 无时区额度时间按 UTC 解释，仅作参考。

Cline 套餐只读取官方 `/users/me/plan` 的 `success=true`、`data.plan` 结构，使用 `displayName` 或 `name`；旧的扁平套餐返回格式不再支持。账号维护与模型目录观察都会先同步套餐，再更新账号的可用目录。确认有付费套餐后自动加入上游 `clinePass` 分类并保留免费模型；未确认付费时仅发布 `free` 分类。订阅到期或明确无套餐后撤销 Pass 路由资格，旧快照中的付费条目也不能继续选中。套餐读取失败保留已确认的状态；ClinePass 订阅不作为 `clineCloud` 按量计费模型的授权依据。

## 7. 各通道连接参数

| 通道 | 字段组 | 说明 |
|---|---|---|
| WorkBuddy | `workbuddy_base_url`、`workbuddy_http2_enabled` | 默认国际服务；HTTP/2 是传输设置 |
| 非流式响应保活 | `non_stream_keepalive_disabled` | 默认开启。非流式请求静默超过 60 秒时先发出 200 响应头和空白字符，之后每 15 秒补一个换行，最终 JSON 跟在空白之后（JSON 允许前导空白），避免前置代理（Cloudflare 120 秒）以 524 断开。保活后的失败只能以 JSON 错误体返回、状态码保持 200。设为 `true` 关闭 |
| Cline | `cline_api_base_url`、`cline_workos_client_id`、`cline_workos_authorize_url`、`cline_workos_token_url`、`cline_http2_enabled` | API 与 WorkOS 授权分别配置 |
| Doubao | `doubao_base_url`、`doubao_accounts_url`、`doubao_user_agent`、`doubao_request_gap_ms` | 默认使用 doubao.com / accounts.doubao.com；扫码 Cookie 与设备身份加密保存，最小请求间隔默认 3 秒。未指定会话 ID 时随聊天创建临时对话，结束后根据回执尝试删除 |
| Grok | `grok_cli_base_url`、`grok_cli_user_agent`、`grok_cli_client_version`、`grok_cli_client_identifier` | 默认 Build CLI 网关和 CLI 身份 |
| Grok | `grok_cli_oauth_client_id`、`grok_cli_oauth_device_url`、`grok_cli_oauth_token_url` | 默认 auth.x.ai 的设备授权与交换端点 |

Build Unified CLI 默认使用 `2.0.15` 和 `Cursor-CLI/unknown`，上一版默认 UA 随基线迁移。加载配置和管理端保存配置时，可识别的旧语义版本会自动归一化；`grok-shell`、`grok-pager` UA 中的旧版本同步更新并保留平台信息。更高版本及自定义产品身份保持可配置。Redis 中的旧配置在下次正常保存时写回归一化结果，无需删除账号或凭据。上游返回 `426` 时，推理接口返回 `503 upstream_upgrade_required`，提示管理员更新 Build 身份；不会因此切换、禁用或冷却账号，也不会自动探测、下载新版本。

Grok 默认 base 为 `https://cli-chat-proxy.grok.com/v1`，CLI 版本当前默认 2.0.15。替换主机前确认协议、账号区域与授权匹配，不能只把字符串域名换掉就宣称区域兼容。

## 8. Grok 请求

**Build quality guard (optional, environment at startup)**

| Environment variable | Behavior |
|---|---|
| `GROK_QUALITY_MODE` | `off` (default), `observe` (record only), or `retry` (hold eligible streams and recheck each replacement). |
| `GROK_QUALITY_MAX_ATTEMPTS` | Default 6 including the first, bounded by available accounts and shared request budgets. |
| `GROK_QUALITY_ON_EXHAUSTED` | Default `fail_closed`: HTTP 503 with `quality_degraded`. Set `fail_open` to deliver the last available held answer. An empty stream alone never qualifies as a fallback. |
| `GROK_QUALITY_COOLDOWN=1` | In retry mode, exclude anomalous accounts for 12 hours; empty streams and semantic idle during the hold use 15 minutes and do not count toward disablement. |
| `GROK_QUALITY_DISABLE=1` | In retry mode, disable on another missing-thinking verdict after the previous hold. Empty streams and speed do not add strikes. Re-enable manually. |
| `GROK_QUALITY_AUTO_DISABLE=1` | In retry mode, disable immediately on a missing-thinking verdict or a successful stream with abnormal output speed. Default off. |
| `GROK_QUALITY_ACCOUNT_COOLDOWN`, `GROK_QUALITY_IDLE_COOLDOWN` | Go durations for enabled cooldowns. Defaults: 12h and 15m. |
| `GROK_QUALITY_SOFT_TPS`, `GROK_QUALITY_HARD_TPS` | Inclusive thresholds, default 500 and 1000. Invalid pairs revert to defaults. |
| `GROK_QUALITY_SPEED_FAIL_CLOSED=1`, `GROK_QUALITY_MIN_WINDOW` | Classify short windows reaching the soft threshold as buffered bursts (default window 1s). Independent of response exhaustion. |
| `GROK_QUALITY_PROXIES` | Optional whitespace-separated trusted proxy URLs for Build generation in observe/retry mode. Overrides normal proxy selection for these calls. Use distinct URLs. With no list, the current route is tracked as default. |
| `GROK_QUALITY_ISOLATE=1` | In retry mode with multiple explicit proxies, quarantine a route after two consecutive anomalies for five minutes, retaining the last available route. Rotation automatically retries the route after expiry. |

Start with only `GROK_QUALITY_MODE=observe`. Inspect session-authenticated `GET /api/grok/quality` for per-account and per-route counts, consecutive anomalies, retry and disable counts, last sample and hold deadlines. Proxy labels are one-based positions, not addresses. Counters and route quarantine are process-local. Redis shares account holds, strike history and disablement across instances. Session-authenticated `POST /api/grok/quality/{id}/clear-cooldown` clears the quality deadline and strike without enabling the account or clearing quota limits. Passive measurements use real requests, with no background model calls.

**Build quality history** — use a signed-in admin session to call `GET /api/grok/quality/history?window=24h&page=1&pageSize=50`. In observe/retry mode, Redis Streams (Redis 6.2+) retain reasoning anomaly attempts and successfully timed output samples for seven days. No request bodies, reasoning text, ciphertext or proxy URLs are stored. A fail-open anomaly is counted once. Empty responses are tracked separately in the live snapshot. History is not backfilled.

| Query | Meaning |
|---|---|
| `window` | `1h`, `6h`, `24h` (default), `7d`; UTC buckets of 5 minutes, 20 minutes, 1 hour or 2 hours respectively. |
| `search`, `status`, `class`, `minHits` | Filter accounts by ID/name/email, enabled/disabled/deleted, soft_tps/hard_tps/buffered_burst/missing_thinking and minimum total hits. |
| `page`, `pageSize` | One-based; default 50, maximum 100. Results sort by hits, peak TPS and account ID. |
| `softTPS`, `hardTPS`, `minGenMs`, `failClosed`, `minOutputTokens` | Reclassify saved speed samples without changing live policy. History defaults to 32 output tokens; live scoring uses 8. |

The admin sidebar includes **Grok 质量**. It reads the same history endpoint and shows trend bars, account filters, cooldown reset and configured proxy-slot probes. Probe buttons return a conflict when probe mode is disabled.

The response includes `totals`, `series`, `nodes`, `accounts`, `accountPage`, `events` (latest 80 hits), and `thresholds`. Account filters affect only the account page. Missing reasoning, suspect encryption and reasoning bursts share the missing_thinking class, with the original reason on each event. A request can have multiple attempts. Node labels are proxy slots, not persistent proxy identities; use the same ordering across instances.

The Build stream guard estimates visible tokens as ceil(characters / 4). Eight tokens without reasoning can trigger withholding. It also checks encrypted length, bursts under two seconds and the reasoning share; short replies may match. Plaintext reasoning may release a stream before completion. The 30-second check keeps waiting on heartbeats or empty reasoning stubs until content, cancellation, or semantic idle timeout. Retryable replacement failures consume one candidate each; the last usable held response is retained for fail-open. The attempt log distinguishes quality_hold from quality_retry. Prefix buffering stops at 4 MiB. Successful delivered streams with reported usage, a first token and at least 8 output tokens are scored independently. TPS includes reasoning tokens and uses duration minus time to first token. When reasoning is reported and the tail is shorter than both 1 second and time to first token, the denominator is the full duration. Only safe, uncommitted requests can change accounts: pinned continuations and hosted tools cannot be replayed, and compaction bypasses the guard. Each generation may incur additional charges.


在账号页选择 Grok，点击「同步共享周额度」读取个人 Dashboard 套餐、已用金额、周预算和重置时间。未勾选时同步当前分组；同一用户 ID 仅在 Web 和 Build 各有一个匹配账号时共享快照。独立 Build 账号没有对应的 Web 登录，仍显示原有账单。Dashboard 仅接受已合并且按周计量的个人套餐，过期或同步失败时回到「待同步」；该操作不会更新凭据、路由、冷却或推理余额。

Build 获取模型目录时发送 `x-authenticateresponse`。工具列表经过兼容处理后仍非空且调用方未提供 `tool_choice` 时，使用 `auto`。

Grok Build 的 `grok-4.7` 在调用方未指定推理强度、且所选账号支持 `low` 时默认使用 `low`。显式指定的档位优先；其他模型沿用账号目录的默认值。公共模型目录只在所有可用账号都支持该档位时将其列为默认值。

| 字段 | 生效方式 |
|---|---|
| `grok_build_rps` | 非正 / 非有限关闭节奏；正值夹取 0.01–1000，按账号 / 团队范围执行 |
| `grok_auto_clean_reauth_hours` | Grok 账号（Build / Web）处于“需要重新登录”（`reauthRequired`）达到该小时数后自动删除；`0`（默认）关闭。仍有未完成视频任务的账号不会被删除 |
| `grok_build_video_upload_base_url` | 本网关的公网 HTTPS 源（如 `https://api.example.com`）。设置后启用 Build 视频回退：付费 Build 账号在 CLI 代理上创建视频被拒（403）时，改用同一 OAuth 令牌在 xAI API 上以 `grok-imagine-video-1.5-preview` 创建，xAI 把成片 PUT 到本网关签发的一次性地址 `/grok/v1/media/uploads/<token>`。留空（默认）不启用。多实例部署时媒体目录必须共享 |
| `grok_build_fallback_base_url` | 上述回退调用的 xAI API，留空为 `https://api.x.ai/v1` |

### 8.1 Grok Web（grok.com SSO）

Grok 渠道同时承载 Build（OAuth CLI）与 Web（grok.com 网页 SSO Cookie）两个平面，二者共享 `/grok/v1` 前缀，按模型 ID 分派。Web 账号在后台「账号管理 → 添加 Grok SSO」批量导入（粘贴、TXT、JSON / JSONL，含 grok2api 导出的 `ssoBasic` / `ssoSuper` 分组），Cookie 只写不读。

| 字段 | 生效方式 |
|---|---|
| `grok_web_base_url` | 默认 `https://grok.com`，仅用于测试桩或自建反代 |
| `grok_web_proxy_url` | 只给 grok.com（Web SSO）请求使用的代理；留空沿用通用代理。服务器 IP 被 Cloudflare 拦截（403 `cf-mitigated: challenge`）时填写，WorkBuddy / Cline / Build 仍按通用代理设置出网。修改代理或 clearance 后会自动重试尚未同步成功的 Web 账号 |
| `grok_web_user_agent` | 浏览器 UA，TLS 指纹随 UA 的 Chrome 主版本选择 |
| `grok_cf_clearance`、`grok_cf_bm` | 手动维护的 Cloudflare Cookie；出现 “Just a moment” 验证时需要 |
| `grok_statsig_signer_url`、`grok_statsig_id` | `x-statsig-id` 签名：未设置用默认签名器，显式空串关闭，`grok_statsig_id` 为手动值 |
| `grok_disable_memory`、`grok_custom_instruction` | 网页对话固定使用临时会话；记忆开关和自定义指令独立生效 |
| `grok_web_rps`、`grok_web_timeout_seconds`、`grok_web_stream_idle_seconds` | 每账号节奏、单请求期限（默认推理期限）、流空闲（默认 90 秒，30–600） |
| `grok_image_nsfw`、`grok_image_final_min_bytes`、`grok_image_medium_min_bytes` | Imagine 工具页的 NSFW 与图片质量阈值 |

Web 模型路由表（`grok-chat-fast/auto/expert/heavy`、`grok-imagine-image(-lite/-2.0/-edit)`、`grok-imagine-video`）只在存在启用、认证有效且 24 小时内成功读取过对应模式额度窗口的 Web 账号时发布；`grok-chat-heavy` 还要求 Heavy 账号。没有这样的账号时 Web 行被清理，不发布内置列表。Web 对话模型支持 `/chat/completions`、`/messages`（网关转换为 Chat）、`/responses`（经 Chat 桥接）；图片与视频模型支持 `/images/*`、`/videos`、`/media/inputs`，不支持 `/messages`。`grok-imagine-image-lite` 走 fast 对话额度（Basic 账号可用），每次只取首张图，`n` 最大 4。

Grok 返回上游提供的思考内容：Chat 使用 `reasoning_content`，Messages 使用 `thinking` 内容块，原生 Responses 保留 reasoning 事件与输出项。思考与正文分别传输；思考项身份、`encrypted_content` 和 `reasoning_tokens` 保留，用于续接与计费。

Grok 语义空闲按有效生成事件衡量，keepalive 不延长时钟；下游背压不应计成上游读取空闲。它与其他通道的字节空闲监视不同。

## 9. 代理与缓存

`proxy_url` 为通用代理，`proxy_http` / `proxy_https` 为分离配置，另有 proxy_user / proxy_pass / proxy_bypass。实际优先级与环境代理回退由 [proxy 实现](../internal/httpclient/proxy.go) 决定；不要以 UI 的“直连”文字替代真实请求路径证据。代理字段在文件加载、Redis 配置恢复和管理端保存时校验，无效值会被拒绝，不会静默直连；HTTP、HTTPS、SOCKS5 与 SOCKS5H 均可作为通用上游代理，Grok browser transport 也支持 HTTPS CONNECT 代理。

`cache_strategy` 默认 mix，用于请求中的真实上游缓存提示。它不提供本地答案缓存，不保证上游命中，不删除重复用户输入。

已废弃字段：inference_auth_enabled、grok_cli_model_ids，以及 enable_token_cache、token_cache_ttl、token_cache_strategy、cache_token_count、cache_ttl。旧鉴权开关不能关闭 Key；管理保存显式提交本地模拟缓存字段返回 400，旧 token-cache 管理端点不存在。

## 10. 诊断配置与排查

`diagnostics_sample_every`、`diagnostics_max_concurrent` 控制诊断采样与并发。采样意味着不是每个请求都有正文；无采集时 API 明确 unavailable，而非返回空正文证明上游没有输出。

改配置后按顺序核对：保存 HTTP 和管理 code 信封 → 当前有效值 → 是否需重启 → 重启后进程值 → 账号观察及真实请求。更多见 [故障排查](troubleshooting.md)。

## 固定生成策略

配置页提供后台凭据、Grok 上游参数和代理控件，不开放任意生成上限。所有渠道的模型、推理、压缩和响应资源入口均要求托管 API Key，包括 loopback、IPv6 和可信代理转发的请求。`anonymous_allow_ips` 及旧 `inference_auth_enabled=false` 不能放行请求；管理令牌不能替代推理 Key。

固定值集中在 [inference_limits.go](../internal/config/inference_limits.go)：

| 策略 | 固定值 |
|---|---:|
| Grok Build 响应头等待 | 300 秒 |
| 入口及上游完整请求期限 | 7200 秒 |
| WorkBuddy / Cline 语义流空闲 | 300 秒 |
| Grok 语义流空闲 | 120 秒 |
| 共享拒绝排队睡眠预算 | 默认 60 秒，可通过 `shared_refusal_wait_budget_ms` 缩短或关闭 |
| 共享生成重试上限 | 20 次重试，认证重放占同一尝试预算 |

不设跨重试首生成期限；响应头到达后由语义流空闲接管。完整正文仍受总期限约束。心跳、角色和纯用量不刷新语义空闲，父取消始终有效。内部目录读取保留更短的操作期限，不开放为用户配置。

Grok 的传输切号尝试上限为 20；上游输出直接交付，不在网关暂存。Chat/Messages 和原生 Responses 的传输、认证重放和推理解码恢复都受同一个实际 HTTP 调用预算约束，最多 21 次；OAuth 控制面刷新不计生成次数。仅尚未交付且无上游副作用的请求可重放；`previous_response_id` 续接固定原账号，托管工具请求禁止跨账号重放。安全限制不能被任意配置覆盖。

客户端显式 `max_tokens`、`max_completion_tokens`、Responses `max_output_tokens` 及协议停止序列继续按原协议处理，未将客户端参数改成固定值。

WorkBuddy 请求未提供输出上限时，自动采用所选账号上游模型目录公布的最大输出 Token；目录缺失或没有有效的正上限时，不发送 `max_tokens`，采用上游默认行为，不设置固定兜底值。推理与答案共享这一预算。目录随既有后台刷新更新，此策略不增加可自定义字段，也不在生成时额外查询上游目录。

旧文件与 Redis 中的预算、延迟、重试及质量配置字段会被忽略，下一次正常配置保存不再写回它们；管理 API 显式提交这些字段或 `anonymous_allow_ips` 返回 400。不需要为了升级删除 Redis 或凭据主密钥。

Chat Completions、Messages、Responses 和压缩请求在读取与预算预留前设有 50 MiB JSON 上限；Grok Web 的聊天及 Responses 回放仍使用 32 MiB JSON 上限。媒体上传走各自的大小限制。超限请求返回 413。调试流日志仍可能保留完整输出；客户端工具输出预算属于客户端配置，网关无法恢复入站前已被裁掉的内容。

文档 Base64 和文档 URL 不计为普通文本 Token 进行预留；文档的实际用量在上游报告 Token 后参与结算。因此附带文档的账单可能高于生成前的估算。

## 推理延迟与等待预算

网关不设“首生成”总期限。上游一旦返回响应头，只由语义流空闲判断是否卡住：推理、文本、工具参数和输出项事件都会重置空闲计时，静默推理较久的模型不会被固定时钟提前切断。旧配置中的 `inference_profile` 会被忽略，下一次保存不再写回；管理 API 显式提交它返回 400。

| 项目 | 固定值 |
|---|---:|
| 实际生成 HTTP 调用总预算（含认证重放） | 21 次 |
| 共享 handler 不同账号尝试上限 | 20 个 |
| 共享拒绝累计睡眠上限 | 60 秒 |
| 账号满载累计探测睡眠上限 | 2 秒 |

重试等待若无法在父请求期限内完成，直接返回已有失败。普通账号限流保留完整 Retry-After，不截短；已分类共享队列仍沿用有界探测策略。

流式输出由外层统一合并刷新，首帧和终止帧优先发送，后续文本和思考增量不再等待凑齐固定帧数。

| 字段 | 默认 | 说明 |
|---|---|---|
| `stream_flush_interval_ms` | 2 | 0 使用默认，负数关闭合并，正数最多 20ms |
| `shared_refusal_wait_budget_ms` | 60000 | 0 使用默认，负数禁用共享拒绝等待，正数最多 60000ms；累计睡眠包含抖动 |
| `account_reservation_wait_budget_ms` | 2000 | 0 使用默认，负数禁用满载等待，正数最多 2000ms |

两个等待预算用于 WorkBuddy、Cline 的共享 handler，不控制 Grok 的独立重试逻辑。预算仅限制对应的等待，不包含上游执行、Redis 查询或其他错误重试耗时，正值不能超过所选档位的上限。`shared_refusal_wait_budget_ms` 仅通过配置文件或 Redis 配置设置，管理 API 仍拒绝该旧生成参数；`account_reservation_wait_budget_ms` 可通过管理 API 设置。Redis 中已保存的配置优先于文件。

后台账号维护最多并发 4 个账号，每个账号继承服务取消信号并有 60 秒期限；同一轮去重账号 ID，各渠道继续自行检查模型、额度和凭据是否到期并保留原有刷新互斥。慢请求或单账号 panic 不再阻塞整轮其余账号，整轮结束后才处理下一轮。

交互请求可设置 `shared_refusal_wait_budget_ms: 5000` 和 `account_reservation_wait_budget_ms: 250`。这会更早返回繁忙错误，可能降低上游拥堵时单次请求的恢复成功率。需要立即返回时设为 `-1`。

Cline 未指定推理强度仍使用 `high`；显式 `reasoning_effort: "none"` 现在原样发送上游，不再回退为 `high`。是否支持关闭推理由上游模型决定，上游拒绝会按正常错误路径返回。

## WorkBuddy 国际版请求头

按 [PR #403](https://github.com/ardeyouxipianyi/workbuddy2api-hub/pull/403) 将桌面端版本和 UA 统一维护在 `internal/workbuddy/identity.go`。聊天和模型目录使用 `WorkBuddy/5.8.4 workbuddy-ai/5.8.4 CLI/2.161.0`，额度查询使用 `WorkBuddy/5.8.4`，登录链接版本同源为 5.8.4。首段大写 `WorkBuddy` 来自内置 CLI 的平台身份，不替换为 Electron 旁路请求的小写前缀。

WorkBuddy 的出站身份按 [workbuddy2api-hub PR #381](https://github.com/ardeyouxipianyi/workbuddy2api-hub/pull/381) 对齐为桌面端 5.8.4 / 内置 CLI 2.161.0。每次上游尝试生成新的 UUIDv7 会话头族：会话 ID 带连字符，请求和消息 ID 为 32 位小写 hex。请求 ID 与消息 ID 一致，根请求 ID 与会话请求 ID 一致；W3C 和 B3 追踪头使用同一组 trace/span。

这些出站标识不复用调用方的会话 ID 或网关追踪 ID；网关自身的会话亲和性和请求体历史保持原逻辑。聊天请求不发送 `X-Machine-ID`、`X-Session-ID`，也不构造设备令牌。当前项目只实现国际版渠道，此修改不增加国内版、VSCode 或 CLI 身份切换。
