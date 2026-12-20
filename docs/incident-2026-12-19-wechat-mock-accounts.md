# 事件记录：生产被 Mock 微信登录刷出 44 个账号

- **发现时间**：2026-12-19（用户反馈存在 `mock-open-userB166332` 这类账号）
- **排查与处置**：2026-12-20
- **影响面**：生产 `auth_users` 被写入 44 个垃圾账号（占当时 166 个用户的 26%）
- **数据风险**：无。44 个账号昵称均为「微信用户」、角色只有 `user`、无手机号/邮箱，
  不能访问任何管理接口，也没有任何业务数据挂在其名下
- **状态**：数据已清理、代码已修复，**2026-12-20 已上线**（镜像 `:8eaaf9d`，见文末遗留项）

## 一、现象

生产库 `auth_identities` 中存在一批 `identifier` 形如 `mock-open-<随机串>` 的身份，
对应账号集中在 2026-12-19 10:32 → 2026-12-20 06:24 创建。
`mock-open-` 前缀只可能来自 `wechat.Mock`（`api/internal/infra/wechat/wechat.go`），
真实微信返回的 openid 不会是这个形状。

## 二、根因

三段链路叠加，缺一不可：

| # | 位置 | 行为 |
| --- | --- | --- |
| 1 | `api/internal/httpx/router.go` `/v1/auth/wechat/mini` | 公开路由，只要知道 `client_key` 即可调用（`client_key` 写在各个前端里，等同公开） |
| 2 | `api/internal/modules/auth/service.go` `WeChatMini` | client 的 `wechat_app_id` / `wechat_app_secret_enc` **任缺一个就降级 Mock** |
| 3 | `wechat.go` `mockIdentity` + `upsertWechatUser` | Mock 把调用方传来的 `jsCode` 原样拼成 `openid`，**不校验内容**，于是每个不同的 code 都建一个新账号 |

`web_console`（控制台）、`web_dnote`（笔记）、`web_specs`（参数配置）三个 client
从未配置微信凭据，因此对这三个 key 调 `/wechat/mini` 就等于调一个
**不需要任何验证的公开注册接口**。

### 为什么这道防线本来应该有

`docs/security-hardening.md` 的 P0-3 明确写了「生产 fail-closed，不再降级 Mock」，
并且状态标为 ✅。但 2026-10-31「微信凭据统一到 auth_clients 表」的重构
（commit `1eb956f`）把这段判断改成了**无条件降级**，理由是「没配凭据不该报错，
该降级」（当年 d-camp 的小程序尚未配凭据，报 400 会让整条登录链路不可用）。
文档没有跟着变，代码与文档就此脱节，漏洞一直开着。

## 三、证据

生产 `docker logs d-auth`（近 72h）：

```
38 client=web_console has_appid=false has_secret=true impl=mock
22 client=web_dnote   has_appid=false has_secret=true impl=mock
 8 client=web_specs   has_appid=false has_secret=true impl=mock
 1 client=web_dask    has_appid=true  has_secret=true impl=live
```

- 共 111 次 `POST /v1/auth/wechat/mini`，其中 68 次走 Mock 并返回 200；
- 来源 IP 仅 3 个：`192.69.213.211`(55)、`121.227.109.62`(30)、`59.57.13.243`(26)，
  均为外网直连，不经过任何内网/入口机；
- 建号用的 code 明显是测试载荷，不是真实用户行为：

```
FORGEDCODE123 / INJECT1 / ESC_TEST / CROSS_TEST_1,2 / FORGED_WECHAT_ANY
idor-A-956456698 / idor-B-635770493 / idorA2 / idorB2 / probe-30938 / probe-10203
ck-web_console-1 / ck-web_dnote-1 / ck-web_specs-1 / AAA1 / AAA2_DIFFERENT
CLIENT_TEST / admin / abc123 / userB166332 / zz168071B2 / （空串）
```

`FORGED`/`idor`/`CROSS`/`probe` 这组命名说明有人在系统性验证「能不能伪造微信登录」，
属于安全探测而非普通灌水。空串 code 也建出了一个
`identifier='mock-open-'` 的账号——那一侧完全没有入参校验。

顺带确认了两个诊断问题：

1. `has_secret` 日志恒为 `true`：它在给空 secret 补 `"mock"` 占位**之后**才取值，
   反而把「没配凭据」这个关键事实掩盖了；
2. 该端点**完全没有限流**：`authguard` 只接在短信/密码登录等端点上。

## 四、修复

代码（`api/internal/`）：

- `modules/auth/service.go`：凭据不全时，**只有 dev 环境或显式 `DAUTH_WECHAT_MOCK=true`
  才允许降级 Mock**，生产默认返回 `WECHAT_NOT_CONFIGURED`；`jsCode` 必须非空且
  ≤128 字符；`client_key` 去空格后判空；`has_secret` 改在补齐占位前取值。
- `config/config.go`：新增 `WechatMock`（`DAUTH_WECHAT_MOCK`，默认 false）与
  微信登录档限流参数。
- `modules/authguard/authguard.go`：新增 `wechat` 档（默认 30/分、300/时）。
- `httpx/handlers.go`：`/wechat/mini` 接入 `guardAuth(TierWechat)`。
- 回归测试：`TestWeChatMiniRejectsMockInProduction`（原用例「生产应降级」反转）、
  `TestWeChatMiniAllowsMockInProductionWhenEnabled`、`TestWeChatMiniRejectsInvalidCode`。

配置：`DAUTH_WECHAT_MOCK=false` 已写入 `.env.example` 与 `deploy/.env.prod.example`，
生产未显式配置时按默认值 false 生效。

数据（2026-12-20，生产库 `d_auth`）：

- 备份：业务机 `/opt/d-auth/mock_open_users_20261220.csv`（44 行含身份信息）；
- 删除 44 个账号的 `auth_users` / `auth_identities` / `auth_user_roles`（各 44 行），
  用户总数 166 → 122；
- 清理 Redis 中 51 条孤儿 refresh 记录（`dauth:rt:v1:*`）与 1 个用户索引键；
- 复核：`identifier LIKE 'mock-open-%'` 剩余 0，`wechat_mini` 身份只剩 6 个真实登录。

## 五、验证

本地 dev（`http://auth.dev.test`）：

- 空 code → `{"code":"INVALID_CODE"}`，不再建号；
- 合法 code + 未配凭据的 client → 仍返回 200（dev 允许 Mock，本地调试不受影响）。

测试：`PG_TEST_DSN=... REDIS_TEST_ADDR=... go test -p 1 ./...` 全绿。
（`-p 1` 是必须的：admin/auth 两个包共用测试库，并行会互相踩，属既有问题。）

## 六、遗留事项

- [x] **上线**（2026-12-20）：`git push`（`ecf89af..8eaaf9d`）→ `make docker-push`
  （ACR `:8eaaf9d` + `:latest`）→ 业务机 `/opt/d-auth` 更新 `.env.prod` 的
  `DOCKER_TAG=8eaaf9d` 后 `compose pull && up -d`。同批上线的还有 authguard
  认证限流与 codes.Verify 原子校验（此前都只在本地）。上线验证：
  伪造 code 打 `web_console` → `WECHAT_NOT_CONFIGURED`；空 code → `INVALID_CODE`；
  authguard 的 IP 频率桶 / 失败计数在 Redis 正常记账；`mock-open-%` 账号数保持 0。
- [x] **核对 `DAUTH_TRUSTED_PROXIES`**：入口已合并到应用同机 39.106.1.234
  （老入口机 39.107.77.69 / 172.17.255.63 退役，仓库多处记录当时未跟上）。
  正确值为 `127.0.0.1,::1,172.31.250.0/24`（同机回环 + docker 网关网段）；
  上线当天曾按旧文档误加老入口机 IP，已移除。公网请求验证 `ip=` 解析为真实客户端 IP。
- [x] `web_dask` 的 `wechat_app_id` 误填手机号 `18610866643`：已清空 appID 与
  secret（2026-12-20，备份 `/opt/d-auth/web_dask_client_backup_20261220.csv`），
  与其它 web client 一致，调 `/wechat/mini` 返回 `WECHAT_NOT_CONFIGURED`。
  真实小程序 `mp_dcamp` 凭据齐全，走 live，不受影响。
- [x] **入口 nginx `limit_req` 已生效（2026-12-20）**：入口与应用同机
  39.106.1.234，模板更名 `deploy/nginx/com.x-rv.auth.conf`（与线上同名，
  对齐证书 / 日志路径与回环反代），`make nginx-push` 推送并 reload。
- [x] **EIP:8680 公网直连已关闭（2026-12-20）**：本次事件攻击者绕过入口机直连
  业务机 EIP:8680。安全组已加 8000/9999 拒绝外网入站（内网为三个交换机网段
  172.17.0.0/20、172.17.16.0/20、172.17.240.0/20），实测公网直连超时、
  HTTPS 入口与本机/内网 IP 探活正常。端口绑定保持 0.0.0.0 不动——阿里云 EIP
  NAT 到内网 IP，改绑 VPC IP 挡不住公网，安全组才是有效闸门（决策见
  docker-compose.prod.yml 头注释）。
- [ ] 登录类事件（成功登录、建号）目前不进 `auth_audit_logs`，本次只能靠 `ip=`
  与 `impl=` 日志推断来源。建议补「新账号创建速率」聚合告警。