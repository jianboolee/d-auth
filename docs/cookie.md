# Cookie 跨子域

生产对外入口是 **8680**（或 `https://auth.x-rv.com`），不要让业务站直连 8681。

- `DAUTH_COOKIE_DOMAIN=.x-rv.com`
- `DAUTH_COOKIE_SECURE=true`
- `DAUTH_COOKIE_NAME=__Secure-dauth_access`（不要用 `__Host-`，无法设 Domain）
- `DAUTH_COOKIE_REFRESH_NAME=__Secure-dauth_refresh`
- `DAUTH_ALLOWED_ORIGINS=https://a.x-rv.com,https://b.x-rv.com,https://auth.x-rv.com`

## 两枚 cookie

会话状态存在 Redis（refresh token 白名单），浏览器侧由两枚 HttpOnly cookie 承载：

| cookie | 内容 | Path | 谁能读到 |
| --- | --- | --- | --- |
| `dauth_access` | access JWT（RS256，默认 1h） | `/` | 业务后端 + d-auth（验签即认人） |
| `dauth_refresh` | refresh token（不透明串，30d） | `/v1/auth` | **只有 d-auth**（业务任何路径都收不到） |

- **读路径纯验签**：业务后端读 `dauth_access`，用 JWKS 验签（Go 用 gosdk 的
  `Verifier.VerifyRequest`），不查库、不查 Redis、不调 d-auth。
- **refresh cookie 用 Path 隔离**：`Path=/v1/auth` 保证它只发给 d-auth 的续期接口，
  业务系统不会拿到 refresh token。续期是一次同站 XHR（`POST /v1/auth/refresh`，
  `credentials: "include"`），拿到新 `dauth_access` 后重试原请求，无需整页跳转。
- **access 过期自动续期**：SDK 在 cookie 模式下遇到 401 `UNAUTHORIZED` 会先调用
  refresh 再重试原请求（同一页面并发 401 只发起一次续期）；`GET /v1/auth/session`
  探针在 access 过期但 refresh 有效时也会静默续期并返回当前用户。因此用户通常只会在
  refresh 过期（默认 30d）或主动退出后需要重新登录。
  注意：业务站自己探测登录态时有一个前提——请求里还能看到“过期但仍在”的 access，
  才会得到 401；如果浏览器已经把过期的 access cookie 删掉，业务侧看到的是“没有
  token”，不会触发上面的 401 续期。详见下一节。
- **吊销窗口**：读路径不查存储，因此停用/改密/登出后旧 access token 最多再活一个
  TTL（默认 1h）。真正的吊销点是 refresh：白名单里删掉后无法再续期。TTL 因此是
  唯一的吊销窗口，按需调小。

## 已知缺口：access cookie 到期后，业务侧无法判断“还能续期”

`dauth_access` 的 MaxAge 等于 access TTL（默认 1h）。到期后浏览器会直接删除这枚
cookie，而 `dauth_refresh`（默认 30d）仍然有效。此时业务后端收到的请求里没有
access token，只能按未登录处理。业务前端自己的登录探针也收不到 401，不会走
「401 → refresh」的自动续期链路；如果页面碰巧还调用了其它需要 access 的接口，
SDK 仍可能靠那条 401 续期成功，但只做 session 探针的页面会直接判成未登录。
结果是 refresh 明明有效，用户却被业务站判成掉线。

d-used 已踩到：access 到期后 `/api/v1/auth/session` 返回 `{data:null}`，依赖该探针
的页面会清空登录态（d-used 仓库提交 `a5339e0` 的临时缓解：本机记录“曾登录”提示，
`data:null` 时先调 `GET /v1/auth/session` 静默续期再重试）。这个缓解只覆盖
“本浏览器登录过”的场景；换浏览器、首次从其它子域 SSO 进来、或本地提示被清掉时
仍会掉线。

**不能通过把 `dauth_refresh` 的 Path 改成 `/` 来解决。** 那会让 30 天有效的 refresh
token 出现在所有业务后端、网关和访问日志里，违背本文件的隔离前提。

建议在 d-auth 侧根治（二选一，需排期）：

1. **增加非敏感会话标记 cookie（推荐）**：例如 `dauth_signed_in=1`（按现有
   `__Secure-` 前缀约定命名），Path=`/`、MaxAge=refresh TTL、HttpOnly；
   登录/续期时写入，退出或 refresh 失效时清除。
   业务后端在「没有 access，但标记存在」时返回 401，复用现有续期链路。标记只是
   “可能还有会话”的提示，不能用于认证；伪造它最多换来一次失败的 refresh。
2. **让 access cookie 保留到 refresh 过期**：把 `dauth_access` 的 MaxAge 改为
   refresh TTL。过期 JWT 仍会随请求发送，业务验签失败后返回 401。实现最小，但过期
   token 会在所有子域继续携带，且 refresh 失效后需要主动清理 cookie，语义不如方案 1
   干净。

两种方案都有过渡问题：存量用户的旧 cookie 没有标记，部署后第一次 access 过期仍可能
掉线一次；需要保留 d-used 侧的前端提示，或做一次性探测。

业务站用 `@donktech/d-auth-sdk`，`mode: "cookie"`，`baseURL` 填账户中心 origin。请求自动 `credentials: include` 且带 `X-DAuth-Client`。

App / 小程序用 `mode: "token"`，不要依赖 Cookie。

其它后端：默认验 RS256（公钥在 `GET /v1/.well-known/jwks.json`，Go 用 gosdk 的 `Verifier`）；旧 HS256 部署共享 `DAUTH_JWT_SECRET` 的场景已废弃。用户管理用 `Authorization: Bearer sk-...`。

## 安全边界

`dauth_access` 是跨 `.x-rv.com` 共享的、可直接重放的 Bearer 凭据——任一子域的服务端都能
从请求头读到它。这是「cookie 载 JWT + 跨子域共享」的固有代价，也是 TTL 保持克制（默认 1h）的原因。

## CSRF

access token 进 cookie 后会随请求自动携带，业务后端的状态变更接口需自行做 CSRF 防护
（SameSite=Lax 只挡跨站 POST）。d-auth 自身的 cookie 写操作仍要求 `X-DAuth-Client` 头。
