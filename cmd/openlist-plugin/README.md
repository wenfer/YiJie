# yijie OpenList 桥接参考插件（D37 / DEC-14）

> 契约版本：`1.2`（L1 `ListDir` + `GetPlayURL` + `SandboxMeta`）｜运行平台：仅限 Linux（`amd64` / `arm64`）

## 责任与合规边界声明（DEC-14 / SEC-07）

1. 本插件仅作为 **yijie 独立桥接参考实现**（规划可随时抽离至独立仓库分发），**不内置任何网盘协议代码、账号凭据或资源搜索站点**。
2. 插件**仅连接用户自行搭建并控制的 OpenList 实例**（`base_url`）。网盘接入方式、令牌权限及上游服务风控/限流/合规责任由使用者自行承担。
3. 在 `strict` 5 层 OS 沙箱下运行时，插件无宿主机外网与私网直连能力，所有 HTTP(S) 请求均经 `plugin.HTTPClient()` 通过主服务注入的 `YIJIE_OUTBOUND_PROXY_SOCK` Unix socket 出站代理校验 `permissions.network_domains` 与 `SEC-02` SSRF 规则后放行。

## 构建与打包（`amd64` / `arm64`）

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o bin/openlist-plugin ./cmd/openlist-plugin
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o bin/openlist-plugin-arm64 ./cmd/openlist-plugin

./bin/openlist-plugin --print-manifest > manifest.json
tar -czf yijie-openlist-bridge-0.4.0-linux-amd64.tar.gz manifest.json -C bin openlist-plugin
```

> 若自建 OpenList 部署于自定义域名或局域网 IP，请在 `manifest.json` 的 `permissions.network_domains` 中补充对应域名（局域网地址须同步在主服务设置页的 `allowed_lan_hosts` 显式授权）。
