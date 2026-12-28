# Multi-stage Dockerfile for yijie (native linux/amd64 & linux/arm64 builds, Linux-only)
FROM node:24-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web-builder /src/web/dist ./web/dist
ARG APP_VERSION=dev
ARG GIT_COMMIT=dev
ARG BUILD_TIME=unknown
RUN LDFLAGS="-s -w -X yijie/internal/config.AppVersion=${APP_VERSION} -X yijie/internal/config.GitCommit=${GIT_COMMIT} -X yijie/internal/config.BuildTime=${BUILD_TIME}" && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="${LDFLAGS}" -o /out/yijie ./cmd/yijie

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates fontconfig fonts-noto-cjk wget && \
    mkdir -p /etc/apt/keyrings && \
    wget -qO /etc/apt/keyrings/jellyfin.asc https://repo.jellyfin.org/jellyfin_team.gpg.key && \
    chmod 0644 /etc/apt/keyrings/jellyfin.asc && \
    printf 'Types: deb\nURIs: https://repo.jellyfin.org/debian\nSuites: trixie\nComponents: main\nArchitectures: %s\nSigned-By: /etc/apt/keyrings/jellyfin.asc\n' "$(dpkg --print-architecture)" > /etc/apt/sources.list.d/jellyfin.sources && \
    apt-get update && apt-get install -y --no-install-recommends jellyfin-ffmpeg7 && \
    ln -sf /usr/lib/jellyfin-ffmpeg/ffmpeg /usr/local/bin/ffmpeg && \
    ln -sf /usr/lib/jellyfin-ffmpeg/ffprobe /usr/local/bin/ffprobe && \
    fc-cache -fv && \
    rm -rf /var/lib/apt/lists/* && \
    groupadd -g 1000 yijie && useradd -u 1000 -g yijie -m -s /usr/sbin/nologin yijie && \
    (getent group video >/dev/null || groupadd -r video) && \
    (getent group render >/dev/null || groupadd -r render) && \
    usermod -aG video,render yijie

WORKDIR /app
COPY --from=go-builder /out/yijie /usr/local/bin/yijie
COPY deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh

RUN chmod 0755 /usr/local/bin/docker-entrypoint.sh && \
    mkdir -p /config /data /media && chown -R yijie:yijie /config /data /app

ENV YIJIE_CONFIG_DIR=/config \
    YIJIE_DATA_DIR=/data \
    YIJIE_LISTEN=:8096

EXPOSE 8096 7359/udp
VOLUME ["/config", "/data"]

# 60s 探测一次（原 30s 每天 fork 2880 次 wget）；retries=3 仍保证 3 分钟内发现异常
HEALTHCHECK --interval=60s --timeout=5s --start-period=10s --retries=3 \
  CMD PORT="${YIJIE_LISTEN##*:}"; wget -qO- "http://127.0.0.1:${PORT:-8096}/health/deep" >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["serve"]
