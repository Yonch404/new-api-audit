# 请求审计

在 new-api 后台，管理员可以从使用、任务和绘图日志查看请求正文、上游响应、模型映射和重试链路。本文适用于 `new-api` 的 `request-audit-feat` 分支。

## 入口与权限

自用模式和演示模式会采集详细审计。对外运营模式关闭采集，后台隐藏审计入口。详细审计和回答预览仅对管理员登录会话开放。个人访问令牌（含旧版令牌）仍可按授权读取用量日志。

| 入口 | 关联标识 | 详情 API |
| --- | --- | --- |
| 使用日志、Playground、渠道测试 | 请求 ID | `GET /api/request-audit/:request_id` |
| 任务日志 | 公共任务 ID | `GET /api/request-audit/task/:task_id` |
| 绘图日志 | Midjourney 任务 ID | `GET /api/request-audit/mj/:mj_id` |

任务和绘图详情支持切换同一任务的关联请求。对于缺少模型映射字段的历史审计，详情会尝试从关联使用日志回填。公开图片代理接口不采集用户级详细审计。

## 保存期限与内容大小

| 环境变量 | 默认值 | 用途 |
| --- | --- | --- |
| `REQUEST_AUDIT_RETENTION_DAYS` | `30` | 审计保留天数 |
| `REQUEST_AUDIT_MAX_TEXT_BYTES` | `4194304`（4 MiB） | HTTP 正文采集上限，以及 WebSocket 各方向帧和回答各自的字节预算 |

HTTP 审计分别记录客户端与上游的请求和响应。请求头、响应头和 URL 保留采集时的原值，包括 Authorization、Cookie、多值头和签名查询串。客户端凭据按网关鉴权改写前的值记录。

发生 HTTP 重试时，可在 `attempts` 中查看前一次失败时已采集的上游请求和响应。连接或传输失败会记录原始错误及请求 URL，最后一次发送的报文仍在上游请求、上游响应页签中。对于未声明长度的上游请求，若只采集了正文前缀或二进制元信息，大小记为 `-1`（未知）。

文本正文保存在 `body_text`，保留 JSON、URL 编码表单和 SSE 的原始文本，包括嵌套凭据、Base64 字符串、空白与换行。超过字节上限时保留已采集的前缀并标记截断。客户端 multipart 表单在字段总大小限额内保存原值，文件、直接传输的图片、音视频和 PDF 只记录元信息。

## 日志库与历史记录

| `LOG_SQL_DSN` 配置 | 请求审计表 `request_audits` | 使用日志表 `logs` |
| --- | --- | --- |
| 未设置 | 主库 | 主库 |
| 指定关系型日志库 | 配置的日志库 | 配置的日志库 |
| 指定 ClickHouse | 主库（SQLite、MySQL 或 PostgreSQL） | ClickHouse |

主节点启动时会在对应的关系型数据库迁移审计表。MySQL 的请求、响应和链路正文列使用 `LONGTEXT`，SQLite 和 PostgreSQL 使用 `TEXT`。查看详情时，应用按 `request_id` 从日志库读取关联使用日志，支持两张表位于不同数据库。已有审计正文采用普通 JSON 或 `zstd:v1:` 压缩格式均可继续读取。

管理员查看或复制审计时使用已保存的原文，普通日志的敏感信息显示开关不影响审计。历史记录如果只保存了掩码，详情只能显示当时保存的值。

### 旧 MySQL / PostgreSQL 主库升级前检查

官方启动流程在自动迁移前检查主库 `users` 表中已存在的 `quota`、`used_quota`、`aff_quota` 和 `aff_history` 列。MySQL 接受 `BIGINT` 或 `BIGINT UNSIGNED`，PostgreSQL 接受 `bigint`（`int8`）。升级前请核对四列，仍为 32 位的列须先手动扩宽，保留原列的默认值、空值约束及适用的无符号属性，再启动新版。否则启动会返回 `users.<列名> uses <类型>; 32-bit is not supported`。SQLite 跳过此项检查。`SKIP_64BIT_QUOTA_SCHEMA_CHECK=true` 仅跳过检查，字段类型仍需迁移。 [启动检查实现](../../model/main.go)

## Responses WebSocket

渠道启用 Responses WebSocket 后，客户端可以在一次 `GET /v1/responses` 连接上连续发起多轮请求。每个获准进入处理的 `response.create` 都生成独立审计，`route_group` 为 `responses_websocket`。首轮的 `request_id` 为 `<握手请求 ID>-ws-0`，链路里的 `turn` 从 1 开始。通过 `connection_request_id` 可识别同一连接，`event_id`、`stream_id`、`response_id` 和 `previous_response_id` 在可用时记录。

| 方向 | 记录时点 |
| --- | --- |
| 客户端 → 网关 | 收到本轮原始 `response.create` 及本轮处理的 `response.cancel` |
| 网关 → 上游 | 成功写入上游的帧，包含请求插件及模型映射等已经生效的改写 |
| 上游 → 网关 | 收到可归属本轮的上游帧，此时尚未执行返回给客户端的改写 |
| 网关 → 客户端 | 成功写给客户端的帧，包含对外模型等改写结果、网关错误和终态事件 |

每轮审计的 `client_handshake` 记录客户端握手 URL、原始请求头、升级状态及协商的子协议。每次新建上游连接时，对应的 `attempts[].handshake` 记录完整 URL、实际写出的请求头，以及收到的响应头和状态码。握手失败时记录原始错误。如果拨号在发送前失败，请求头取自拨号配置。

每轮、每个方向单独保留最多 4096 帧，且受 `REQUEST_AUDIT_MAX_TEXT_BYTES` 的累计字节上限约束。限额内的文本帧按原文保存，合法 JSON 另提供结构化字段，二进制帧记录大小及省略标记。超过任一上限后，该方向仍累计实际帧数 `frame_count` 和字节数 `body_size`，链路标记 `frames_truncated`。

日志页的回答来自已成功写给客户端的输出文本。聚合时按输出项和内容位置合并增量与终态快照，避免重复显示。回答文本有独立的字节上限，同样取自 `REQUEST_AUDIT_MAX_TEXT_BYTES`，裁剪时标记 `answer_truncated`。即使帧原文已截断，仍可从 `upstream_outcome`（如有）、`outcome`、`terminal_delivered` 和 `close_code`（如有）判断上游结果及客户端交付情况。仅当该轮完成且终态成功写给客户端时，审计才标记成功。

连接有并发请求被拒、空闲时收到上游帧或收到属于其他轮次的帧等情况时，另外以握手请求 ID 记录一条 `responses_ws_connection` 计数摘要。这些帧不归入其他轮次的正文。

## 本地验证

从仓库根目录运行：

```bash
go test ./service ./controller ./model ./router ./relay/...
cd web
bun run typecheck
bun run test src/features/usage-logs
```

本地镜像使用 `docker compose -f docker-compose.local.yml up --build -d` 启动。可在同一条 Responses WebSocket 连接中连续发起两轮请求，再从使用日志核对两轮的请求 ID、回答和消费记录。
