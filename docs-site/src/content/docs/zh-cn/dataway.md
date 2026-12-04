---
title: DataWay 投递
description: 配置工作空间地址和 Token，查阅四类路由、数据命名、重试与重放。
---

```yaml
dataway:
  url: https://dataway.example.com
  token_file: secrets/dataway.token
  batch: 500
```

地址使用可达的 HTTP(S) 基址。网关自行拼接写入路径。发送时读取 Token 文件，采用 Protobuf + gzip。

## 路由与命名

| 数据 | 路径 | 说明 |
| --- | --- | --- |
| 数值 | `/v1/write/metric` | 数值保留原类型。 |
| 日志 | `/v1/write/logging` | `log` 项及 SNMP Trap 写入 `message`，可设置 `source` 和 `service`。 |
| 事件 | `/v1/write/keyevent` | `text` / `string` 写入 `df_message`，Trigger 与采集失败按事件投递。 |
| 对象 | `/v1/write/object` | Agent HOST 对象、SNMP 网络设备对象。 |

measurement 使用 key 第一个点之前的前缀，field 使用 key 加非空参数。发现原型中的 LLD 参数展开为标签。完整 key 保存在 `item_key`；显式设置的 `measurement` 和 `field` 优先。

```text
system:system.uptime
net:net.if.in.bytes{ifname="eth0",item_key="net.if.in[eth0,bytes]"}
```

旧的已编码积压保留原 measurement，迁移查询时也考虑历史的 `zabbix_agent` measurement。

## 确认、重试与隔离

四个类别有各自的输出 WAL 和发送器。投递至少一次，响应丢失可能重复；DataWay 的缓存接收仍需在工作空间确认。组批同时受条数和 8 MiB 未压缩载荷限制，超限单条单独发送。400/413/422 会缩小批次并隔离仍被拒绝的单条；认证、限流或服务故障保留积压并退避。

用 `status` 查看各通道的积压和失败，修复原因后用 `replay-failed` 将隔离数据重新入队。切换配置前先核对旧目的地是否需要排空。未确认积压、将来输出及失败重放会使用新目标，已在途请求可能仍使用旧目标。跨工作空间迁移时，问题和恢复事件可能分开。
