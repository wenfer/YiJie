# 外发 Webhook 通知契约（接收方验签与防重放）

本文档面向 `notification_channels` 中 `kind = "webhook"` 的外部接收方，定义请求头、签名算法与建议的 ±5 分钟时间窗和重放去重规则（R-O3）。

## 1. 请求格式

- 方法：`POST`
- `Content-Type: application/json; charset=utf-8`
- 请求体为 UTF-8 JSON：

```json
{
  "event": "intent.fulfilled",
  "title": "入库完成",
  "body": "《沙丘2》已可播",
  "metadata": { "work_id": "wrk_1" },
  "timestamp": "2026-12-28T08:00:00Z"
}
```

## 2. 请求头

| 请求头 | 说明 |
|---|---|
| `X-YiJie-Event` | 事件名，与 body 的 `event` 一致 |
| `X-YiJie-Timestamp` | 发送时间，RFC3339 UTC（如 `2026-12-28T08:00:00Z`），与 body 的 `timestamp` 完全一致 |
| `X-YiJie-Signature-V2` | **推荐主签名**：`sha256=<hex>`，仅当渠道配置了签名密钥时存在；为 `HMAC-SHA256(secret, X-YiJie-Timestamp + "." + 原始请求体字节)` 的小写 hex，将时间戳与请求体绑定入签，防止篡改请求头重放 |
| `X-YiJie-Signature` | **V1 兼容签名**：`sha256=<hex>`，仅当渠道配置了签名密钥时存在；为 `HMAC-SHA256(secret, 原始请求体字节)` 的小写 hex，仅为向后兼容旧接收方保留 |

> 签名覆盖**原始请求体字节**，不是重新序列化后的 JSON；验签前请保持 raw body，不要先做 JSON 解析再重新 marshal。

## 3. 接收方校验流程（建议实现）

1. **读取原始请求体**与 `X-YiJie-Timestamp`、`X-YiJie-Signature-V2`（过渡期如需兼容 V1 可同时读取 `X-YiJie-Signature`）。
2. **时间窗校验**：解析 `X-YiJie-Timestamp`（RFC3339），若与服务端当前时间相差超过 **±5 分钟**，直接拒绝（推荐返回 `408` 或 `401`）。
3. **V2 签名校验**：用配置的共享密钥计算 `HMAC-SHA256(secret, tsHeader + "." + rawBody)`，与 `X-YiJie-Signature-V2` 中 `sha256=` 后的值以**常数时间**比对（例如 Go 的 `hmac.Equal`），不一致返回 `401`。
4. **验签后强制核对 `body.timestamp == X-YiJie-Timestamp`**：验签通过后解析 JSON body 中的 `timestamp` 字段，必须与 `X-YiJie-Timestamp` 完全一致，否则拒绝（防止头/体不一致或 V1 降级期间的头时间戳篡改重放）。
5. **重放去重**：对通过验签与时间戳核对的请求，按 `(event, timestamp)` 或 `(event, timestamp, 关键业务 ID)` 在本机缓存（建议 TTL ≥ 10 分钟）内去重，重复请求直接返回 `200` 但不重复执行业务动作。
6. 校验通过后尽快返回 `2xx`；`yijie` 将非 `2xx` 视为投递失败并按通知重试策略处理。

### Go 校验示例

```go
func verifyWebhook(secret string, rawBody []byte, tsHeader, sigV2Header string, now time.Time) error {
    ts, err := time.Parse(time.RFC3339, tsHeader)
    if err != nil {
        return fmt.Errorf("invalid timestamp")
    }
    if d := now.Sub(ts); d > 5*time.Minute || d < -5*time.Minute {
        return fmt.Errorf("timestamp outside 5m window")
    }
    mac := hmac.New(sha256.New, []byte(secret))
    mac.Write([]byte(tsHeader))
    mac.Write([]byte("."))
    mac.Write(rawBody)
    want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
    if !hmac.Equal([]byte(want), []byte(sigV2Header)) {
        return fmt.Errorf("signature mismatch")
    }
    var env struct {
        Timestamp string `json:"timestamp"`
    }
    if err := json.Unmarshal(rawBody, &env); err != nil {
        return fmt.Errorf("invalid json body")
    }
    if env.Timestamp != tsHeader {
        return fmt.Errorf("body timestamp mismatch")
    }
    return nil
}
```

## 4. 兼容与安全说明

- 新接入的接收方应直接校验 `X-YiJie-Signature-V2`；既有接收方在升级前仍可继续消费 `X-YiJie-Signature`（V1），但**即使使用 V1 也必须在验签后校验 `body.timestamp == X-YiJie-Timestamp`**，否则攻击者可将旧请求体的 `X-YiJie-Timestamp` 改写为当前时间绕过时间窗检查。
- 渠道签名密钥经 `.master.key` 加密存储于 `notification_channels.secret_enc`，不会随配置迁移包或统一备份包导出，恢复后需管理员重新填写。
- 通知渠道的推送地址与密钥在日志与错误信息中均由脱敏逻辑处理（含畸形 URL 的 query 截断）。
