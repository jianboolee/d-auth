# d-auth 项目约定

## 部署：默认用 Docker 方案

**提到「部署」「上线」「发版」时，默认指 Docker 方案**，不要主动改成裸机。

生产形态：业务机只跑应用容器（`deploy/docker-compose.prod.yml`），
Postgres / Redis 用外部实例；镜像推阿里云 ACR，对外端口 **8680**。

```bash
make docker-push     # 构建 linux/amd64 并推送 ACR 的 :$(RELEASE_TAG) 与 :latest
# 业务机 /opt/d-auth：
./deploy-prod.sh     # pull + up -d（或 compose pull && up -d）
```

**镜像仓库凭据在 `deploy/.registries`**（gitignored，模板 `deploy/.registries.example`，
每行「仓库主机 用户名 密码」，支持多仓库多账号）。`make docker-push` 自动登录；
基础镜像 digest 锁定、本地优先，缺失由 `make docker-base` 从镜像源补。
凭据只放本机，勿同步服务器（compose env_file 会带进容器环境）。

相关文件：`Dockerfile`、`docker/`、`deploy/docker-compose.prod.yml`、
`deploy/deploy-prod.sh`、`deploy/.env.prod.example`。
入口反代模板见 `deploy/nginx/com.x-rv.auth.conf`（入口与应用同机 39.106.1.234，
老入口机 39.107.77.69 已退役；`make nginx-push` 默认推这台）。

### 为什么是它

当前线上已按 Docker 跑通；发版链路是 `buildx push → compose pull`，
与现有 ACR / 业务机目录一致。全栈单镜像（nginx:80 + Go API:8681）自带迁移，
少一套 systemd / 系统 nginx 配置。

### 与裸机方案的关系

**裸机方案完整保留且不要删**（`deploy/baremetal/`、`make bare-*`），需要时仍可切：

- 两套方案对外端口相同（8680），入口 `deploy/nginx/com.x-rv.auth.conf` 无需改动
- 共用同一份 `deploy/.env.prod`
- **互斥**：8680 只能有一个占用者，切换脚本会自动停掉对面那一套

手册与踩坑见 [deploy/baremetal/README.md](deploy/baremetal/README.md)、
[deploy/baremetal/PITFALLS.md](deploy/baremetal/PITFALLS.md)。

### 改部署时必须守住的约束

1. **JWT 私钥不能丢。** Docker 下在 `app_data` 卷的 `/app/data/jwt-private.pem`
   （裸机是 `/opt/d-auth/data/jwt-private.pem`）。切换方案时必须搬运，否则所有
   已签发 token 失效、JWKS 公钥变化、全部下游服务验签失败。
2. **`DAUTH_TRUSTED_PROXIES` 必须含 `127.0.0.1` 与 docker 网关网段**
   （入口 nginx 与应用同机，经回环反代进容器，见 `docker-compose.prod.yml` 注释）。
   否则所有请求被算作同一 IP，验证码 IP 限流会误封全体用户。
3. **推 ACR 时关掉 attestation。** `make docker-push` 已带 `--provenance=false --sbom=false`；
   ACR 拒收 `application/vnd.oci.empty.v1+json`，不要去掉这两项。
4. **容器内 API 只给本容器 nginx 回环访问**（`HTTP_PORT=8681`）；对外是宿主 8680→容器 80，
   不要把 API 单独映射到公网。
5. **切到裸机时额外注意：** unit 用 `DAUTH_HTTP_ADDR=127.0.0.1:8681`（不要用会绑
   `0.0.0.0` 的 `HTTP_PORT`）；unit 已接管的键不要重复写进 `.env.prod`；
   `/opt/d-auth` 权限须为 755，否则 nginx 进不去 `web/`。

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
  交叉编译是 Docker 多架构构建与裸机包能成立的前提。
- 前端不要在构建期注入环境变量：`web/src/api/client.ts` 用同源相对路径
  （`baseURL: ""`），这样本地 build 的产物与服务器上跑的一致。
- UI 组件库：项目已基于 naive-ui 实现，暂不迁移；新项目不要选它（原因见用户级 AGENTS.md）。