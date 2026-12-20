# d-auth

独立账户服务。仓库：`git@github.com:jianboolee/d-auth.git`

控制台、HTTP API、JWKS **共用一个对外入口**。其它项目不要直连容器内的 8681。

## 端口（独占 8680–8682）

| 端口 | 用途 |
| --- | --- |
| **8680** | 生产对外：nginx 托管前端，`/v1` `/health` `/static` 反代 API |
| 8681 | API。本地 `make api`；生产只在容器回环 |
| 8682 | 本地 Vite |

Postgres / Redis 不再单独占端口，用默认的 5432 / 6379。

刻意避开 5173、8080、以及 d-specs 的 8400 段。冲突时用 `make api API_PORT=8691` 这类变量覆盖。

## 本地开发

本地统一用 **http://auth.dev.test** 访问，不再用 `localhost:<端口>`。由同级仓库
`../dev-proxy`（Caddy）按 Host 分发：`/v1`、`/health`、`/static` 转 8681，其余转 8682。
好处是浏览器里 origin 稳定、Cookie 能挂在 `.dev.test` 上跨子系统共享，和线上的
单入口形态一致。

```bash
# 一次性：*.dev.test 解析到 127.0.0.1 + 起代理（详见 ../dev-proxy/README.md）
cd ../dev-proxy && ./setup-dns.sh && docker compose up -d

cd ../d-auth
cp .env.example .env
make up          # Postgres :5432 + Redis :6379（默认端口）
make api         # 后端 :8681（air 热重载，启动时自动 migrate）
make web         # 前端 :8682（/v1 代理到 8681）
```

浏览器打开 **http://auth.dev.test**。端口只是本机进程绑定，不需要出现在地址栏。

`make api` 用 air 热重载，改 `.go` 会自动重建重启（首次用需 `go install github.com/air-verse/air@v1.66.0`）。
不想用热重载时直接跑：`cd api && HTTP_PORT=8681 go run ./cmd/server`。

没起 dev-proxy 时，把 `.env` 的 `DAUTH_PUBLIC_URL` / `DAUTH_WEB_ORIGIN` /
`DAUTH_JWT_ISSUER` 改回 `http://localhost:8681`、`http://localhost:8682`，并用
`http://localhost:8682` 访问（此时 Cookie 域须留空，否则浏览器不认）。

端口起不来先看占用。本项目独占 8680-8682，占用者多半是上次没退干净的 `make api` / `make web`：

```bash
make stop        # 停掉 8680-8682 上的残留进程与 dev 容器栈，不动 Postgres / Redis
```

`make api` / `make web` 启动前也会预检端口，被占用时直接打印占用进程的 PID 与命令行。
要连 Postgres / Redis 一起停，用 `make down`。

或热重载一体（容器内）：`make docker-dev`，浏览器打开 http://localhost:8682
（容器栈没走 dev-proxy，仍是端口直连）。

小程序 web-view / iframe 使用无侧栏地址：`/embed/login`、`/embed/account/profile`。

开发环境短信/邮件不真发，验证码会打印到 API 服务终端（不会出现在 HTTP 响应里）。用 `13800000000` 首次登录会成为 `superadmin`。

## 部署

**默认走 Docker 方案**（全栈单镜像：nginx:80 + Go API:8681，宿主机映射 **8680:80**）。
裸机方案完整保留，两种随时可切。生产业务机用外部 Postgres / Redis，见
`deploy/docker-compose.prod.yml` 与 `deploy/deploy-prod.sh`。

镜像仓库凭据在 **`deploy/.registries`**（gitignored，模板见
[deploy/.registries.example](deploy/.registries.example)，每行一个仓库，支持多账号）。
`make docker-push` 自动登录对应仓库；基础镜像 digest 锁定、本地优先，缺失自动从
镜像源补（`make docker-base`）。

```bash
# 构建并推送到阿里云 ACR（:git-describe 与 :latest）
make docker-push

# 本机试跑（默认镜像 jianboo/d-auth:latest）
make docker-run              # http://localhost:8680

# 业务机更新（在 /opt/d-auth）
./deploy-prod.sh
# 或：
# docker compose -f docker-compose.prod.yml --env-file .env.prod pull
# docker compose -f docker-compose.prod.yml --env-file .env.prod up -d
```

自带数据库的单机 compose：`cp deploy/.env.example deploy/.env`（填
`POSTGRES_PASSWORD`、`DAUTH_MASTER_KEY`）后
`docker compose -f deploy/docker-compose.yml --env-file deploy/.env up -d`。

Portainer：粘贴 [deploy/portainer-stack.yml](deploy/portainer-stack.yml)，环境变量至少填 `POSTGRES_PASSWORD`、`DAUTH_MASTER_KEY`。已有数据库用 [deploy/portainer-stack-external-db.yml](deploy/portainer-stack-external-db.yml)。

外层 nginx 模板见 [deploy/nginx/com.x-rv.auth.conf](deploy/nginx/com.x-rv.auth.conf)（入口与应用同机 39.106.1.234），推送：`make nginx-push`（默认目标即该机，可 `NGINX_SERVER=root@host` 覆盖）。

生产建议：

- `DAUTH_PUBLIC_URL=https://auth.x-rv.com`
- `DAUTH_COOKIE_DOMAIN=.x-rv.com`
- `DAUTH_COOKIE_SECURE=true`

### 裸机方案（保留）

本地构建二进制 + 静态文件，上传后用 systemd + 系统 nginx。说明见
[deploy/baremetal/README.md](deploy/baremetal/README.md)，踩坑与 checklist 见
[deploy/baremetal/PITFALLS.md](deploy/baremetal/PITFALLS.md)。

```bash
make bare-check      # 预检服务器（不改动）
make bare-build      # 只构建 dist/d-auth-bare-<tag>.tar.gz
make bare-deploy     # 构建并部署到 root@39.106.1.234
make bare-rollback   # 切回 docker 部署
```

对外仍是 **8680**；环境变量共用 `deploy/.env.prod`。切换时 `install.sh` /
`rollback-to-docker.sh` 会搬运 `jwt-private.pem`，避免旧 token 失效。

## 给其它项目用的 SDK

业务前端请用 [`@donktech/d-auth-sdk`](packages/sdk/README.md)，不要复制登录接口。

```ts
import { createDAuthClient } from "@donktech/d-auth-sdk";

const auth = createDAuthClient({
  baseURL: "https://auth.x-rv.com", // 或 http://host:8680；不要带 /v1
  mode: "cookie",                   // App 用 "token"
  clientKey: "web_ticket",
});
```

同仓库旁路安装：

```json
{
  "dependencies": {
    "@donktech/d-auth-sdk": "file:../d-auth/packages/sdk"
  }
}
```

其它 Go 服务用 **RS256 + JWKS**（d-auth 默认，`DAUTH_JWT_ALG=RS256`）：私钥不出 d-auth，公钥发布在 `GET /v1/.well-known/jwks.json`，验证方用 [`packages/gosdk`](packages/gosdk/README.md) 的 `Verifier` 本地验签并校验 `iss` / `sub` / `roles`，无需共享任何密钥。浏览器场景可用 `Verifier.VerifyRequest` 直接读 `dauth_access` cookie。查改用户用 `Authorization: Bearer sk-...`。

**Go 子系统（如 d-camp）用 [`packages/gosdk`](packages/gosdk/README.md) 一把 API Key 调登录/查/改**，不要复制接口，也不要把 d-auth 的前端域名塞进小程序白名单——由子系统后端代理：

```go
import dauth "github.com/jianboolee/d-auth/packages/gosdk"

auth := dauth.New(dauth.Options{BaseURL: "https://auth.x-rv.com", APIKey: os.Getenv("DAUTH_API_KEY")})
tokens, _ := auth.SMSLogin(ctx, phone, code)      // 登录（公开接口，不需要 key）
me, _ := auth.InternalUser(ctx, tokens.User.ID)   // 查当前用户
u, _ := auth.PatchUser(ctx, tokens.User.ID, dauth.PatchUserInput{Nickname: &nick})
```

JS 侧的服务端调用（Node）：

```ts
import { createDAuthServiceClient } from "@donktech/d-auth-sdk";

const auth = createDAuthServiceClient({
  baseURL: "https://auth.x-rv.com",
  apiKey: process.env.DAUTH_API_KEY!,
});
const user = await auth.internalLookup({ phone: "13800000000" });
```

**Go 业务后端完整对接**（验签中间件、BFF 代理、凭证怎么选、踩坑）见 [docs/integration-go.md](docs/integration-go.md)。

### 凭证怎么选（一句话）

- 用户态操作（`/v1/me/*`、`/v1/auth/session`）：**只认用户登录态**，API Key 调不通。
- 查改用户（`/v1/users`、`/v1/internal`、`/v1/admin`）：**只认 API Key（或管理员会话）**，用户 token 调不通。
- 服务端「查当前登录用户」不要反查 d-auth，自己验 JWT 拿 `sub`。

## 业务端读取用户资料

业务系统（前端或后端）显示用户信息时，直接调 d-auth 查，不必在自己的库里存一份用户表：

| 接口 | 用途 | 返回 |
| --- | --- | --- |
| `GET /v1/users/:id` | 用户详情 | 单个资料对象 |
| `GET /v1/users?ids=a,b,c` | 批量取资料（最多 100 个，查不到的静默跳过） | `{ items, total }` |
| `GET /v1/users?phone=…` 或 `?email=…` | 按手机号/邮箱精确匹配 | `{ items, total }`（0 或 1 条） |

`ids` / `phone` / `email` 只能给其中一个，都不给或给多个返回 400 `INVALID_BODY`。

**鉴权**：需要 scope 含 `users:read` 的 API Key（控制台「API Keys」创建，`sk-...`）。这个接口**不接受**浏览器里的用户登录态 —— 业务前端不要直连，请由自己的后端持密钥转发，否则密钥会泄露到浏览器。

**这两个接口的区别**：

- `/v1/users`：手机号/邮箱**脱敏**（`138****8000`），角色折叠成布尔值 `is_admin`，适合前端展示。
- `/v1/internal/users`：返回**明文**手机号/邮箱与完整 `roles`，适合服务端做业务判断。别把它的结果原样吐给前端。

资料里的 `phone` / `email` 未绑定时不返回；`has_phone` 为 `false`。

```ts
const auth = createDAuthServiceClient({ baseURL: "https://auth.x-rv.com", apiKey: process.env.DAUTH_API_KEY! });

const me = await auth.userProfile(userId);          // 单个
const list = await auth.users({ ids: [id1, id2] }); // 批量，顺序与入参一致
const hit = await auth.users({ phone: "13800000000" }); // 匹配不上返回 []
```

### 缓存

用户资料在 Redis 中缓存，读取接口命中缓存即可省掉数据库往返。改动资料、角色、身份、密码、头像、注销等写路径都会显式让缓存失效，`DAUTH_USER_CACHE_TTL`（默认 `60s`）只是兜底的最大陈旧窗口。配 `0` 即关闭缓存（每次回源数据库，功能不受影响）。Redis 不可用时自动降级为直查数据库，不会让接口报错。

### 会话状态（Redis）

登录会话（`auth_sessions` 表已废弃）改由 Redis 承载：refresh token 白名单
（`dauth:rt:*`）。因此 Redis **必须开启持久化**（各 compose 已加 AOF + 卷），
否则重启会丢掉全部会话、把所有人强制登出。与用户缓存不同，会话存储是
**fail-closed**：Redis 不可用时登录/续期会失败，而不是放行。

读路径不碰 Redis——access token 是自证 JWT，验签即认人（业务侧同理）。因此
停用/改密/登出后旧 access token 最多再活一个 `DAUTH_JWT_ACCESS_TTL`（默认 `1h`）。
access 到期后浏览器会用 refresh cookie 自动续期（SDK 的 401 重试与
`/v1/auth/session` 探针都会触发），用户只在 refresh 过期或主动退出后需要重新登录。

### 演示登录（随机种子身份）

运营演示用：配置的触发账号完成真实鉴权后，登录态随机替换成种子池（模拟用户）
里的一个身份，每次登录独立随机，下游零改动。默认关闭，`DAUTH_DEMO_LOGIN_USER_IDS`
配置后才生效。详见 [docs/demo-login.md](docs/demo-login.md)。

嵌入用户管理页（可选）：[`@donktech/d-auth-admin`](packages/admin/README.md) 的 `createAuthAccountRoutes` / `createAuthAdminRoutes`。
