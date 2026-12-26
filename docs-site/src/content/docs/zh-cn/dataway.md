---
title: 转发目标
description: 配置 DataWay、Prometheus Remote Write、Zabbix Sender 和 HTTP Stream 接收。
---

在控制台打开「管理 → 转发目标配置」。保存后立即生效。新增的两个目标默认关闭，请按需启用。

```yaml
dataway:
  url: https://dataway.example.com
  token_file: secrets/dataway.token
  batch: 500
  prometheus:
    enabled: true
    url: https://prometheus.example.com/api/v1/write
  zabbix_server:
    enabled: true
    address: zabbix.example.com:10051
```

各目标独立确认和重试。每份副本占用共享的 `max_pending` 容量。停用目标后，积压暂停，新数据不再复制到该目标。更换地址或令牌会改变积压与重放数据的去向，在途请求仍可能在原目标完成。

- **Prometheus** 需要启用 Remote Write 接收器。可在 `dataway` 下设置 `prometheus.token_file` 提供 Bearer Token。数值使用 float64 和毫秒时间戳，大于 2⁵³ 的整数可能损失精度。`zbx_measurement` 和 `zbx_field` 标识原始指标集和字段。
- **Zabbix Server（`dataway.zabbix_server`）** 需为同名技术主机创建同 key 的 Trapper 检查项。Sender 通过独立持久化输出 WAL 转发预处理前的原始数值，保留数值文本和纳秒时间戳。派生指标和 Proxy 自监控不走此渠道。若要在试运行阶段将 Active Agent 数据直接双写回原 Zabbix Server（无需创建 Trapper 检查项或新建 Proxy），请配置 [同步 Zabbix Server](../server-sync/) 中的 `zabbix_forward`。
- **DataWay** 接收指标、日志、事件和对象，包括 `zabbix_monitor_rule` 规则定义。设置 `dataway.disabled: true` 可单独停用 DataWay。

## DataWay 基地址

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

## 接收 Zabbix HTTP Stream

在「配置 → 监听端口与 Proxy 自监控」填写 Stream 地址，保存后复制生成的 Bearer Token 并重启。来源 Server 需启用 connector worker。HTTP Connector 选择浮点或无符号整数类型的 Item values，通过 `POST /v1/history` 发送 NDJSON。跨网络使用 TLS 反向代理。每批最多 4,096 条、2 MiB，每行小于 128 KiB。

200 表示整批持久化，响应丢失后重试可能产生重复。400 检查记录，401 检查认证，413 缩小批次，503 检查队列和目标后重试。所有目标均关闭时也返回 503。转发到 Zabbix 时需提供 `key` 或 `key_`，或[同步来源检查项](../server-sync/)以便按主机和 `itemid` 查找。缺少映射的记录在同步后从失败队列重放。请排除回传值，避免形成转发循环。
