# Multi-stage Dockerfile for yijie (native linux/amd64 & linux/arm64 builds, Linux-only per DEC-20)
FROM node:24-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci || npm install
COPY web/ ./
RUN npm run build

FROM golang:1.27-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web-builder /src/web/dist ./web/dist
ARG APP_VERSION=0.3.0-rc.1
ARG GIT_COMMIT=dev
ARG BUILD_TIME=unknown
RUN LDFLAGS="-s -w -X yijie/internal/config.AppVersion=${APP_VERSION} -X yijie/internal/config.GitCommit=${GIT_COMMIT} -X yijie/internal/config.BuildTime=${BUILD_TIME}" && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="${LDFLAGS}" -o /out/yijie ./cmd/yijie && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="${LDFLAGS}" -o /out/example-plugin ./cmd/example-plugin && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="${LDFLAGS}" -o /out/example-l2-plugin ./cmd/example-l2-plugin && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="${LDFLAGS}" -o /out/openlist-plugin ./cmd/openlist-plugin

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates ffmpeg fontconfig fonts-noto-cjk wget && \
    fc-cache -fv && \
    rm -rf /var/lib/apt/lists/* && \
    groupadd -g 1000 yijie && useradd -u 1000 -g yijie -m -s /usr/sbin/nologin yijie

WORKDIR /app
COPY --from=go-builder /out/yijie /usr/local/bin/yijie
COPY --from=go-builder /out/example-plugin /usr/local/share/yijie/example-plugin
COPY --from=go-builder /out/example-l2-plugin /usr/local/share/yijie/example-l2-plugin
COPY --from=go-builder /out/openlist-plugin /usr/local/share/yijie/openlist-plugin

RUN mkdir -p /config /data /media && chown -R yijie:yijie /config /data /app

ENV YIJIE_CONFIG_DIR=/config \
    YIJIE_DATA_DIR=/data \
    YIJIE_LISTEN=:8096

EXPOSE 8096 7359/udp
VOLUME ["/config", "/data"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8096/System/Ping >/dev/null || exit 1

USER yijie
ENTRYPOINT ["/usr/local/bin/yijie"]
CMD ["serve"]
