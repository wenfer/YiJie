# yijie NAS 容器沙箱 PoC 与参数指南（D45 / DEC-12）

> 目的：指导运维在五大目标 NAS 系统的 Docker 环境中运行 `yijie`，最大限度启用 **5 层 OS 沙箱（`strict`）**；低内核或受限容器无法启用全层时，按 `DEC-12` 强制走降级审计确认。

## 1. Docker 启动参数（开启 `strict` 5 层沙箱）

默认 Docker `seccomp` 配置往往拦截容器内子进程再次调用 `clone(CLONE_NEWUSER|CLONE_NEWNET)` 与 `landlock_*` 系统调用。在内核 ≥ 5.13 的宿主机上使用：

```yaml
services:
  yijie:
    image: yijie/yijie:0.3.0-rc.1
    security_opt:
      - seccomp:./seccomp-yijie-sandbox.json
    # 若需 LAN UDP 7359 自动发现（DEC-18），改用 network_mode: host
```

验证容器内沙箱等级：
```bash
docker exec yijie yijie probe
```
或登录 Web 管理端「插件管理」查看顶部「宿主 Linux OS 沙箱隔离等级」。

## 2. 五类目标 NAS 预期等级与记录模板（待真机实测回填）

| NAS 系统 | 典型内核 | 预计隔离等级 | Compose / 内核关键参数 | 实测结论（待填） |
|---|---|---|---|---|
| TrueNAS SCALE | 6.x | **严格 (`strict`)** | 挂载 `seccomp-yijie-sandbox.json`；AppArmor 需允许 unprivileged userns | 待真机 PoC |
| Unraid 6.12+ | 6.x | **严格 (`strict`)** | Docker Extra Parameters 加 `--security-opt seccomp=...` | 待真机 PoC |
| 飞牛 fnOS | 6.x | **严格 (`strict`)** | 同上（Debian 底座，确认 `/sys/kernel/security/lsm` 含 `landlock`） | 待真机 PoC |
| 群晖 DSM 7.x | 4.4 / 5.10 | **部分 (`partial`) 或 无 (`none`)** | 内核低于 5.13 无 Landlock，且部分机型禁用 `userns`；禁止静默放行，需逐插件勾选降级确认并写审计日志 | 待真机 PoC |
| 威联通 QTS 5.x | 5.10 前后 | **部分 (`partial`)** | 缺 Landlock 时走 `prlimit` + `seccomp-bpf` + `netns`，逐插件确认降级运行 | 待真机 PoC |
