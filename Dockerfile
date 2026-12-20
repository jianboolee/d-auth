# syntax=docker/dockerfile:1

# ============================================================
# d-auth 发布镜像（全栈单镜像）
#
#   前端：Vite 构建 web/dist，运行时由 nginx 托管
#   后端：Go 编译 server / migrate
#   运行时：nginx 监听 80（对外经 APP_PORT=8680 映射），
#           /v1、/health、/static 反代到 127.0.0.1:8681
#
# 交叉编译：构建阶段钉在 $BUILDPLATFORM（本机 arm64 原生跑，不走 QEMU），
# Go 用 $TARGETARCH 显式交叉编译（CGO_ENABLED=0，纯静态）。
# 前端产物是架构无关的 JS，在 arm64 上构建与 amd64 完全一致。
# 只有最后的运行时阶段落到 $TARGETPLATFORM，故 amd64 镜像里只有 apk 那一步走模拟。
#
# 基础镜像按 digest 锁定：本地有该 digest 就直接用（Docker Hub 直连经常超时，
# 锁定后构建可离线走本地缓存）。本地缺失时 make docker-base 会从 DaoCloud
# 镜像源按 digest 补拉。升级版本时同步改 Makefile 的 BASE_* 变量。
# ============================================================

FROM --platform=$BUILDPLATFORM node:22-alpine@sha256:83d923b3c7447fd998cbada9d918d67f64efc7375b104f4ce695701f0e8cd496400 AS web

WORKDIR /src
COPY package.json package-lock.json ./
COPY packages ./packages
COPY web ./web
RUN --mount=type=cache,target=/root/.npm \
    npm ci --no-audit --no-fund
RUN npm run build -w @donktech/d-auth-sdk
WORKDIR /src/web
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.25-alpine@sha256:1ae0735f00daffa3aaf1363a5184c0d2dc55c78e3db4ec70241cdac97bf84b59 AS api

# BuildKit 自动注入：本机 linux/arm64 -> 目标 linux/amd64
ARG TARGETOS
ARG TARGETARCH

WORKDIR /src
COPY api/go.mod api/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY api/ ./
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server && \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate

FROM alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab

RUN apk add --no-cache nginx ca-certificates tzdata wget

WORKDIR /app

COPY --from=api /out/server /app/server
COPY --from=api /out/migrate /app/migrate
COPY api/migrations /app/migrations
COPY --from=web /src/web/dist /usr/share/nginx/html
COPY docker/nginx.conf /etc/nginx/http.d/default.conf
COPY docker/entrypoint.sh /app/entrypoint.sh
RUN chmod +x /app/entrypoint.sh && mkdir -p /app/data

# HTTP_PORT 是容器内 API 端口，只给 nginx 回环访问；对外是宿主机 8680 -> 容器 80
ENV APP_ENV=production \
    HTTP_PORT=8681 \
    DAUTH_JWT_PRIVATE_KEY_PATH=/app/data/jwt-private.pem \
    RUN_MIGRATIONS=true

EXPOSE 80

HEALTHCHECK --interval=30s --timeout=3s --start-period=20s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8681/health >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/app/entrypoint.sh"]
CMD ["serve"]
