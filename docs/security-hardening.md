# d-auth 安全加固方案（短信验证码爆破 / 批量注册）

背景：兄弟项目 d-ask 线上出现攻击者批量发布垃圾内容（`/q/f7s663cg5v6y6swqnfoass`、
`/q/objqmr3lzauk1lxmjanepc`），疑似通过短信验证码登录链路批量获取账号。
本文是对 d-auth 的攻击面审计与加固方案，按 P0 / P1 / P2 分期。

**项目状态（2026-12-19）**：内测阶段，线上接口**无向下兼容包袱**——新错误码、
限流行为可直接上线，阈值先收紧再按真实流量调。

**已知的后续业务改造（本次不实现，设计时已预留）**：短信验证码登录将**不再
自动注册**，注册必须走独立注册流程（手机号或邮箱）。authguard 的失败计数只认
错误码、不查账号是否存在，与该改造完全解耦；改造落地时注意：
- 新的注册端点挂 `TierSensitive` 档位 + P1 的 CAPTCHA；
- SMSLogin 对未注册手机号改回 `INVALID_CREDENTIALS`（已在 authguard 的失败计数
  白名单里，无需改防线）；
- `findOrCreateByIdentity` 的自动建号路径届时移除，B4 的攻击面随之收窄。

**落地状态**：
- ✅ P0-1 验证码校验原子化（`codes.Verify` 改 Lua，含常量时间比较）+ 并发回归测试
- ✅ P0-2 认证端点防爆破（新增 `modules/authguard`，五个端点接线）+ 测试
- ✅ P0-3 微信生产 fail-closed —— 2026-10-31 重构时被改回「无条件 Mock 降级」
  并因此被利用（B3 真实发生，详见下文 P0-3）；2026-12-20 已重新落地，
  并把逃生口收窄为显式 `DAUTH_WECHAT_MOCK=true`
- ✅ P0-4 入口 nginx `limit_req` 兜底（`deploy/nginx/com.x-rv.auth.conf`，已推送生效）；
  `DAUTH_TRUSTED_PROXIES` 核对为上线时的运维动作（deploy-prod.sh 有预检）
- ⬜ P1 / P2 待排期

**生产部署（2026-12-20）**：P0-1 / P0-2 / P0-3 已随镜像 `:8eaaf9d` 上线
（此前修复只在本地，生产一直跑 `ecf89af`）。**P0-4 同日落地**：入口已合并到
应用同机 `39.106.1.234`（老入口机 39.107.77.69 退役），模板更名为
`deploy/nginx/com.x-rv.auth.conf` 与线上同名，`make nginx-push` 推送。
`DAUTH_TRUSTED_PROXIES` 相应为 `127.0.0.1,::1,172.31.250.0/24`（同机回环 +
docker 网关网段，不再需要老入口机 IP）。

审计范围（2026-12-19）：

- `api/internal/modules/codes/codes.go`（签发 / 校验 / 限流）
- `api/internal/modules/auth/service.go`（各登录路径）
- `api/internal/httpx/router.go`、`middleware.go`、`handlers.go`（公开路由与中间件）
- `api/internal/infra/wechat/wechat.go`（小程序登录 Mock 降级）
- `deploy/nginx/com.x-rv.auth.conf`（时名 auth.x-rv.com.conf）、`deploy/.env.prod.example`（入口与限流配置）

## 一、现有防线（不要重复建设）

| 防线 | 位置 | 现状 |
| --- | --- | --- |
| 发码限流：60s 冷却 / 单目标 10 条每小时 / 单 IP 10 条每分钟、100 条每小时 | `codes.Issue` | ✅ 原子 Lua，scene 不进限流 key，scene 白名单 |
| 单枚验证码最多试错 5 次，TTL 5 分钟，哈希存储 | `codes.Verify` | ⚠️ 有竞态，见 B1 |
| 可信代理（XFF 不可伪造） | `router.go SetTrustedProxies` | ✅ 部署脚本有预检 |
| Cookie 态 CSRF 自定义头 | `middleware.go resolveActor` | ✅ |
| refresh 原子轮换、fail-closed 会话 | `sessionstore` | ✅ |
| 密码登录不泄露账号是否存在 | `passwordLoginByIdentity` | ✅ 统一 INVALID_CREDENTIALS |

## 二、发现的缺口（按严重度）

### B1【高】验证码试错上限可被并发打穿

`codes.Verify`（codes.go:122-139）是「HGetAll → 比较 → HIncrBy」三步非原子操作。
高并发下所有请求都读到 `attempts < 5`，全部进入哈希比较——**5 次上限实际等于
「一个并发窗口内的请求数」**。攻击者用几百并发可以在一枚码的 5 分钟 TTL 内
试几百上千次；配合每小时 10 枚码，单目标每小时可试数千次。6 位数字码（10^6 空间）
在这种放大下进入可爆破范围。这是「短信验证码被爆破」最直接的技术成因。

### B2【高】验证 / 登录端点零限流

`/v1/auth/sms/login`、`/password/login`、`/email/login`、`/email/register`、
`/password/reset` 全部是公开路由，**没有任何 IP 级请求频率限制，也没有失败计数封禁**：

- 密码登录可无限在线爆破（bcrypt 只提高单次成本，不限制次数）；
- 短信登录可跨海量手机号分布式枚举（发码限流管不到「不发码只试码」的请求）；
- 入口 nginx 也没有 `limit_req`，无兜底。

### B3【高】生产环境微信小程序 Mock 降级 = 任意建号后门

`wechat.Resolver.For`：client 未配齐 appID+secret 就降级 Mock，而
`Mock.MiniCode2Session` 对**任意 jsCode** 都返回成功并自动建号
（`auth/service.go WeChatMini → upsertWechatUser`）。生产上只要有一个 client
没配凭据（历史上 mp_dcamp 就出现过），任何人 POST 一个随机 jsCode 就能拿到
合法登录态。**这是比爆破更廉价的批量注册通道**，与 d-ask 出现大量攻击者账号的
现象高度吻合。

### B4【高】发码 / 注册无人机校验（CAPTCHA）

`/sms/send`、`/email/send-code` 可被脚本全自动调用；短信登录自动建号
（`findOrCreateByIdentity`），无注册摩擦。攻击者用接码平台收码即可批量注册，
每小时每 IP 100 个号的配额对僵尸网络毫无压力。**垃圾内容攻击的根因大概率是
「批量注册」而不是「猜中验证码」**——B3/B4 是主攻方向，B1/B2 是放大器。

### B5【中】短信轰炸 / 费用攻击无全局预算

- 单目标只有小时上限（10/小时 ⇒ 一天最多 240 条轰炸同一号码）；
- 无全局小时/日发送总量熔断，分布式攻击下短信费用无上限；
- 无异常告警：限流命中只打 slog.Warn，没有人被告知。

### B6【低】其它

- `Verify` 的哈希比较是非常量时间字符串比较（时序侧信道，风险低但顺手修）；
- 失败计数只挂在单枚码上，无「目标维度跨码」的失败锁定；
- 攻击者可用错误尝试故意烧掉受害者的码（CODE_LOCKED 后需等 60s 重发），轻度 DoS。

## 三、加固方案

### P0 —— 纯后端、当天可上线（不依赖前端改动）

#### P0-1 验证码校验原子化（修 B1）

把 `codes.Verify` 改成单条 Lua：读 attempts → 超限删 key 返回 CODE_LOCKED →
常量时间比较哈希（Lua 侧逐字节比较或 Go 侧先取回再 `hmac.Equal`，但取回+判定+
递增必须在一个脚本里）→ 失败递增 attempts → 成功删 key。
复用 `consumeScript` 的写法（`redis.NewScript`）。

验收：并发 200 个错误码请求打同一枚码，总放行比较次数 ≤ 5；
`codes_test.go` 加并发回归测试。

#### P0-2 公开认证端点 IP 限流 + 失败封禁（修 B2）✅ 已实现

实现：`api/internal/modules/authguard`，在 handler 层接线（SMSLogin /
PasswordLogin / EmailLogin / EmailRegister / ResetPassword）：
credential 校验前 `Guard.Check`，校验后 `Guard.Report` 按错误码记账。

- **请求频率**（固定窗口，原子 Lua）：
  - login 档（三个登录端点）：每 IP 10 次/分钟、60 次/小时；
  - sensitive 档（注册/重置密码）：每 IP 5 次/分钟、30 次/小时。
- **失败封禁**：只计认证失败码（INVALID_CODE / CODE_LOCKED / INVALID_CREDENTIALS），
  参数错误、发码限流等不计数。同一 IP 累计 10 次失败 → 封 15 分钟，
  再犯翻倍（15m → 30m → 1h → …封顶 6h）；**任一次成功登录清零该 IP 失败计数**
  （共享出口下正常用户可自救）。
- **目标维度失败锁定**：同一手机号/邮箱 1 小时内失败 10 次 → 锁 1 小时，
  跨 IP、跨验证码生命周期计数（防分布式猜单号）。目标按登录同款规范化
  （+86/空格/大小写变体共用计数，不可绕过）。
- 超限返回 429 `AUTH_TOO_MANY` / `AUTH_LOCKED`，slog.Warn 带脱敏目标与 IP。
- Redis 故障 fail-open（放行 + 告警日志）：限流是附加防线，不挡正常登录；
  真正的 fail-closed 点在 sessionstore。
- 阈值全部走 env：`DAUTH_AUTH_LOGIN_PER_IP_MINUTE/HOUR`、
  `DAUTH_AUTH_SENSITIVE_PER_IP_MINUTE/HOUR`、`DAUTH_AUTH_FAIL_LIMIT`、
  `DAUTH_AUTH_BAN_BASE/MAX`、`DAUTH_AUTH_TARGET_FAIL_LIMIT`、`DAUTH_AUTH_TARGET_LOCK`。

注意 BFF 场景（gosdk README 已述）：子系统后端代理登录时 IP 会塌缩，
`DAUTH_TRUSTED_PROXIES` 必须含子系统出口 IP；失败封禁阈值按共享出口流量调大。

验收（已过测试）：频率超限 429；失败达阈值封禁、成功清零、封禁指数升级；
目标锁跨 IP 生效、号码变体不可绕过；非认证错误不计数；并发失败计数原子。

#### P0-3 微信登录生产 fail-closed（修 B3）

`WeChatMini` 中：`!cfg.IsDev()` 且 client 凭据不全 → 直接返回
`WECHAT_NOT_CONFIGURED`（503/400），不再降级 Mock。Mock 仅 dev 保留。

**前置动作**：先查生产 `auth_clients` 表，给所有在用小程序（mp_dcamp 等）
补齐 appID/secret，再上这个改动——否则会复现当年「d-camp 生产登录整条不可用」
的事故（service.go:372-376 注释记载的那次）。顺序不能反。

验收：生产对未配凭据的 client 调 `/wechat/mini` 返回错误；dev 不受影响。

> **2026-12-20 复查：这道防线曾被绕过（B3 真实发生）。**
> 2026-10-31 的「凭据统一到 auth_clients」重构把 `WeChatMini` 改成
> **无条件**降级 Mock（理由写的是「没配凭据不该报错，该降级」），于是本节
> 记录的 fail-closed 在生产失效，而文档状态一直显示 ✅。
> 证据：2026-12-19 10:32 → 12-20 06:24，`web_console` / `web_dnote` /
> `web_specs`（三个无微信凭据的 web client）被 3 个外网 IP 调了 111 次
> `/wechat/mini`，用 `FORGEDCODE123`、`idor-A-…`、`CROSS_TEST_1`、空串等
> 编造的 code 建出 **44 个 `mock-open-*` 账号**（日志 `impl=mock` 68 次）。
>
> 本次加固（2026-12-20）：
> - 生产默认拒绝降级，逃生口改为显式 `DAUTH_WECHAT_MOCK=true`（默认 false，
>   只给「小程序还没申请凭据」的过渡期用），dev 仍默认允许；
> - `jsCode` 必须非空且 ≤128 字符（空串此前能建出 `identifier='mock-open-'`）；
> - 该端点接入 authguard 新增的 `wechat` 档 IP 限流（默认 30/分、300/时）；
> - 修 `has_secret` 诊断日志（原来在填 `"mock"` 占位之后取值，恒为 true）；
> - 清理 44 个 `mock-open-*` 账号。
> 回归测试：`TestWeChatMiniRejectsMockInProduction` /
> `TestWeChatMiniAllowsMockInProductionWhenEnabled` / `TestWeChatMiniRejectsInvalidCode`。
> 完整时间线与取证见
> [incident-2026-12-19-wechat-mock-accounts.md](incident-2026-12-19-wechat-mock-accounts.md)。

#### P0-4 部署配置核对（防 B2 的限流塌缩）

- 核对线上 `.env.prod` 的 `DAUTH_TRUSTED_PROXIES` 含 `127.0.0.1` 与 docker
  网关网段 `172.31.250.0/24`（入口与应用同机，deploy-prod.sh 已有预检，跑一遍）；
- 入口 nginx 加兜底 `limit_req`（`/v1/auth/` 前缀，zone 按 binary_remote_addr，
  10r/s burst 20 nodelay），作为应用层之外的第二道闸。

### P1 —— 本周内（需前端 / 第三方配合）

#### P1-1 发码强制人机校验（修 B4，治本）

接入 CAPTCHA。推荐**阿里云验证码 2.0**（短信已在阿里云，账号/计费一体），
备选腾讯防水墙 / Cloudflare Turnstile。

- `/sms/send`、`/email/send-code` 请求体新增 `captcha_token`，服务端调厂商
  二次校验接口，失败返回 400 `CAPTCHA_REQUIRED` / `CAPTCHA_INVALID`；
- 登录失败 ≥3 次后，后续 `/sms/login` 也要求 captcha（渐进式，正常用户无感）；
- 前端登录页（web/）与 `packages/sdk` 同步接入；**BFF 代理路径**（gosdk）
  token 由前端获取、经子系统后端透传，文档写清；
- dev 环境提供旁路（`DAUTH_CAPTCHA_ENABLED=false` 默认 dev 关、生产开），
  测试用固定 token。

#### P1-2 短信预算与日级上限（修 B5）

- 新增 `DAUTH_CODE_PER_TARGET_DAY`（默认 20）：单目标自然日硬上限；
- 全局熔断：`DAUTH_SMS_GLOBAL_HOUR`（默认 500）、`DAUTH_SMS_GLOBAL_DAY`
  （默认 5000），超限拒绝发送并 slog.Error + 告警；
- 阿里云 SMS 控制台同步设置单号日发送上限与频率限制（厂商侧兜底，防绕过应用）。

#### P1-3 告警与取证

- 聚合指标：INVALID_CODE / CODE_LOCKED 速率、SEND_LIMIT 命中、
  新账号创建速率（is_new_user=true）、单 IP 注册数；阈值越线告警
  （先落到现有日志采集/钉钉 webhook，不引新基础设施）；
- 安全事件（封禁触发、全局熔断、生产 Mock 拒绝）写入 admin 审计日志；
- **本次事件取证**：Logger 已记录 ip/path/status，从入口机
  `/mnt/log/nginx/auth.x-rv.com_access.log` 与 API 日志聚合近期
  `/sms/login` 200 与 `/wechat/mini` 200，列出攻击 IP / 号段 / 新建账号清单，
  交给 d-ask 侧冻结。

### P2 —— 下周起（风控与下游联动）

- **新账号风控**：虚拟号段（170/171/162/165/167 等）可配置策略
  （拒绝 / 强制 CAPTCHA / 下游只读冷却期）；注意误伤正常用户，默认只标记不拦截；
- **下游联动（交接 d-ask 分析时用）**：d-auth 登录响应已有 `is_new_user`，
  d-ask 应对新账号做发布冷却 / 发布前 CAPTCHA / 内容审核；批量注册的治理
  必须「注册侧摩擦 + 发布侧限制」两头做，只加固 d-auth 不够；
- 验证码 TTL 5m → 3m、尝试次数 5 → 3 的取舍（先上 P0-1 观察误伤再调）；
- API Key 定期轮换与最小 scope 复查；安全响应头（HSTS 已有 TLS，补
  X-Content-Type-Options 等）。

## 四、实施顺序与风险

| 顺序 | 项 | 状态 | 备注 |
| --- | --- | --- | --- |
| 1 | P0-1 原子校验 | ✅ 已落地 | 纯收紧，无兼容问题（内测期） |
| 2 | P0-2 认证限流 | ✅ 已落地 | 阈值过紧误伤共享出口时 env 可调 |
| 3 | P0-3 微信 fail-closed | ✅ 已落地（12-20 重修） | 曾被 10-31 重构改回 Mock 降级并被刷号 |
| 4 | P0-4 nginx limit_req | ✅ 配置已提交 | 上线时 `make nginx-push` + 核对 TRUSTED_PROXIES |
| 5 | P1-1 CAPTCHA | ✅ 代码已落地（2026-12-20，开关默认关） | 阿里云验证码 2.0，首次发码即校验（无痕），覆盖短信/邮箱/forgot；本仓库 web+SDK 已接入；**生产开启前需完成控制台开通与各子系统 BFF 透传**，见 docs/captcha.md |
| 6 | P1-2 全局熔断 | ✅ 代码已落地（2026-12-20，默认生效） | 按渠道小时/日总量硬顶（500/5000），命中 429 GLOBAL_SEND_LIMIT + slog.Error；厂商侧日限另配 |
| 7 | P1-3 告警取证 | ⬜ 待排期 | 新账号速率聚合 / 审计日志 |

上线动作（Docker 方案，AGENTS.md 约定）：`make docker-push` → 业务机
`/opt/d-auth/deploy-prod.sh`；入口机 `make nginx-push NGINX_SERVER=root@入口机`。
上线后观察 `authguard` 与 `code send rate limited` 日志调阈值。

约束（与 AGENTS.md 一致）：不引 cgo；不动 JWT 私钥与 issuer；前端不注入构建期
环境变量。内测阶段线上接口无向下兼容包袱，新错误码（AUTH_TOO_MANY /
AUTH_LOCKED）直接生效，SDK 侧按 429 通用处理即可。
