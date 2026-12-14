# Zabbix HTTP Stream 与 Proxy 自监控

在控制台「管理 → 配置 → 监听端口与 Proxy 自监控」设置 Stream 监听地址，例如内网 IP 的 10053 端口。点击「保存并检查更改」，复制生成的 Bearer Token，再重启 Proxy。保存和重启前会预检地址，端口不会被预留。独立模式还可以设置原生 Agent TCP 地址和处理并发数。管理端口提供控制台和 Prometheus。监听参数保存在该实例 state_dir/console/listeners.json，重启时优先读取。修改管理地址时同步修改反向代理或显式配置的 console.origin。

在 Zabbix Server 启用 connector worker，创建 HTTP Connector，URL 指向监听地址的 `/v1/history`，认证选择 Bearer Token，数据选择 Item values，仅勾选 Numeric (float) 和 Numeric (unsigned)。跨网络使用 TLS 反向代理保护凭证。设置每批最多 4096 条，同时保证 NDJSON 请求不超过 2 MiB，单行小于 128 KiB。Zabbix 端可以设置并发会话和失败重试。

请求使用 `POST /v1/history`。每行一个 JSON 对象，例如

```json
{"host":{"host":"db01"},"itemid":44457,"name":"Free bytes","key":"vfs.fs.size[/,free]","clock":1797206400,"ns":123456789,"type":3,"value":"4294967296"}
```

`type` 为 0（浮点数）或 3（无符号整数）。转发到 Zabbix 时使用 `key` 或 `key_`。若来源仅提供 `itemid`，请先同步对应主机的检查项。无法解析的记录进入 Zabbix 失败队列，同步后可以重放。请避免将转发值再次送回同一 Connector。

| 响应 | 处理方式 |
| --- | --- |
| 200 | 整批已持久化。各目标独立确认和重试，需到接收端核对最终数据。 |
| 400 / 401 | 先修正空批次、无效记录或认证信息。 |
| 413 | 检查请求和行长度、条数、编码后大小，缩小批次后重试。 |
| 503 | 检查是否至少启用一个目标，以及并发、队列容量和磁盘状态。按 `Retry-After` 重试。 |

响应丢失时，Connector 重试可能重复提交同一批。DataWay 将 Stream 写入指标集 `zabbix_stream`，保留主机、itemid、名称、纳秒时间戳及 item 标签，数值字段为 value_float 或 value_uint。

## 运行诊断

在管理端口抓取 `/metrics`。以下名称均有 `zabbix_proxy_` 前缀。计数器重启后重新累计，速率使用 PromQL 的 rate()。

| 现象 | 优先查看 |
|---|---|
| 请求到不了或过载 | stream_open_connections、stream_socket_rejections_total、stream_requests_active、http_concurrency_limit、stream_requests_rejected_total |
| Zabbix 已发送但接收点数没增长 | stream_unauthorized_total、stream_invalid_total、stream_queue_full_total、queue_write_errors_total |
| 写入延迟上升 | outbox_metric、forwarded_points_total、last_delivery_timestamp_seconds、delivery_duration_microseconds_total、delivery_requests_total |
| 下游拒收或限流 | delivery_auth_errors_total、delivery_throttled_total、delivery_server_errors_total、failed_metric |
| 主机资源不足 | host_cpu_*_ticks_total、host_memory_available_bytes、state_disk_available_bytes、process_resident_bytes、process_goroutines |
| Agent 堵塞 | agent_connections_active（含正在读帧的连接）、agent_connections_rejected_total、agent_concurrency_limit |

开启自监控上报后，每分钟向已启用的 DataWay 和 Prometheus 发送 `zabbix_proxy` 指标。上传日志按钮将独立 Proxy 本进程最近 256 条运行日志送入 logging 队列，日志来源为 zabbix_proxy。重复点击会重新上传当前窗口。两类数据均包含 host 和 zabbix_proxy=true 标签。宿主机 CPU 与内存明细来自 Linux procfs，磁盘容量对应状态目录所在文件系统。

也可以开启「持续上报新增 Proxy 日志」。开启后按分钟读取新增记录，成功加入持久化队列后才推进读取位置。缓存保留最近 256 条，突发日志量超过该窗口时优先保留最新记录。
