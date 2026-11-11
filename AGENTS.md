# d-auth 项目约定

## 部署：默认用裸机方案

**提到「部署」「上线」「发版」时，默认指裸机方案**，不要主动改成 Docker。

```bash
make bare-check      # 预检服务器
make bare-deploy     # 构建 + 上传 + 安装（systemd + 系统 nginx）
make bare-rollback   # 需要时切回 docker
```

方案说明见 [deploy/baremetal/README.md](deploy/baremetal/README.md)。
**踩过的坑、当前完成度（哪些验证过、哪些没验证）、与 Docker 的差异清单，
以及上线前 checklist，都在 [deploy/baremetal/PITFALLS.md](deploy/baremetal/PITFALLS.md)。**
改部署相关的东西之前先读它，尤其是「必须守住的约束」一节。

### 当前状态（2026-10-31）

构建链路与 nginx 配置已在本地真实环境（Postgres + Redis + 二进制 + nginx 容器）
端到端验证通过；**systemd unit 加载、`install.sh` 完整执行、`rollback-to-docker.sh`
均未在真实服务器验证**，尚未上线过。首次部署请按 PITFALLS.md 的 checklist 逐项确认。

### 为什么是它

产物是「Go 静态二进制 + Vite 静态文件」，服务器上不需要镜像仓库、不需要拉镜像、
也不需要 Docker。systemd 承担进程守护，系统 nginx 承担静态托管与 `/v1` 反代。
构建和排查都在本地/服务器直接可见，比 `docker buildx push → compose pull` 少两跳。

### 与 Docker 方案的关系

**Docker 方案完整保留且不要删**（`Dockerfile`、`docker/`、`deploy/*.yml`、
`deploy/deploy-prod.sh`），随时可切回去：

- 两套方案对外端口相同（8680），入口机 `deploy/nginx/auth.x-rv.com.conf` 无需改动
- 共用同一份 `deploy/.env.prod`
- **互斥**：8680 只能有一个占用者，切换脚本会自动停掉对面那一套

### 改部署时必须守住的约束

1. **JWT 私钥不能丢。** 私钥在 `/opt/d-auth/data/jwt-private.pem`（Docker 下是
   `d-auth_app_data` 卷）。切换方案时必须搬运，否则所有已签发 token 失效、
   JWKS 公钥变化、全部下游服务验签失败。两个切换脚本已内置搬运逻辑。
2. **API 必须绑回环。** unit 里设 `DAUTH_HTTP_ADDR=127.0.0.1:8681`，不要改成
   `HTTP_PORT` —— 后者会绑 `0.0.0.0` 把 API 暴露到公网。
3. **unit 接管的键不要重复写进 `.env.prod`。** systemd 中 `EnvironmentFile=`
   会覆盖 `Environment=`，重复会让 unit 里的值失效。涉及 `APP_ENV`、
   `DAUTH_HTTP_ADDR`、`HTTP_PORT`、`DAUTH_JWT_PRIVATE_KEY_PATH`。
   `install.sh` 会检查并拒绝。
4. **`DAUTH_TRUSTED_PROXIES` 必须含入口机 IP。** 否则所有请求被算作同一 IP，
   验证码 IP 限流会误封全体用户。
5. **`/opt/d-auth` 权限是 755。** 不能是 700，否则 nginx 用户进不去 `web/`。

## 调研纪律：先读文档，带着问题查

**这个仓库的文档密度高于平均水平**（README 端口表、`docs/sso-return-to.md` 的
origin 与 issuer 规则、本文件、`deploy/baremetal/PITFALLS.md`）。大部分「藏在代码
里的设计意图」其实都写在文档里，从源码重新推导一遍是纯浪费。

1. **先读文档，再读源码。** 动手前读 `README.md`、本文件、以及 `docs/` 下相关
   的篇目。文档已经说清的部分不要再去代码里验证一遍。只有在文档与代码可能
   已经不一致时，才用代码取证。
2. **改之前先写下要回答的问题，答完就动手。** 例如「issuer 会不会影响别的仓库」
   「Cookie 域和 origin 是否匹配」——列出来，逐个答，答完立刻编辑，不要顺手
   再逛一圈。
3. **筛选每条查询：它能不能改变下一步的编辑？** 不能就跳过。典型反例：翻遍
   所有兄弟仓库的 env 全文、读与任务无关的工具源码、同一个结论换第二种方式
   再验证一次。

判断标准是**改动会不会悄悄改坏别处**（如 `DAUTH_JWT_ISSUER` 被下游校验），
而不是「还有没有更多细节可看」。前者查完即停，后者没有终点。

## 本地开发：统一走 auth.dev.test

本地访问一律用 **`http://auth.dev.test`**，不用 `localhost:<端口>`。由同级仓库
`../dev-proxy`（Caddy）按 Host 分发：`/v1`、`/health`、`/static` → 8681，其余 → 8682。

这意味着本地也是**单入口形态**（和线上一致），API origin 与页面 origin 合一，
Cookie 挂在 `.dev.test` 上跨子系统共享。改 `.env` 时注意：

- `DAUTH_PUBLIC_URL` / `DAUTH_WEB_ORIGIN` / `DAUTH_JWT_ISSUER` 都是
  `http://auth.dev.test`，CORS 与回跳白名单只需 `http://*.dev.test`
- **`DAUTH_JWT_ISSUER` 写进每枚 token 的 `iss`**，下游 d-note / d-camp /
  d-specs / d-upload 的本地 `.env` 必须逐字一致，改它要同步改那四个仓库
- 没起 dev-proxy 时退回 `http://localhost:8681` / `:8682`，此时 Cookie 域须留空

详见 [README.md 的本地开发一节](README.md#本地开发) 与
`../dev-proxy/README.md`。

## 其它

- 不要在新代码里引入 cgo：后端现有依赖链（`jackc/pgx/v5`）是纯 Go，`CGO_ENABLED=0`
  交叉编译是裸机方案能成立的前提。
- 前端不要在构建期注入环境变量：`web/src/api/client.ts` 用同源相对路径
  （`baseURL: ""`），这样本地 build 的产物与服务器上跑的一致。
- UI 组件库：项目已基于 naive-ui 实现，暂不迁移；新项目不要选它（原因见用户级 AGENTS.md）。