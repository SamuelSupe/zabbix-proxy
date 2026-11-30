# 日志输出通道与 source/service

最新被动 Agent 可用性、官方 Linux 模板运行与 WAL v16 见 [可用性报告](passive-agent-availability-20261108.md)，HOST 对象见 [主机对象报告](host-object-20261108.md)；下文版本为对应阶段记录。

日期：2026-11-08。接续 [连续采样预处理报告](preprocessing-state-20261108.md)。本轮按照用户确认，所有 `value_type: log` 都进入日志通道，包括 SNMP Trap；普通文本和问题/恢复仍使用事件。DataWay 使用用户认可的模拟服务。

## 输出契约

| 数据 | DataWay 路径 | 内容 |
| --- | --- | --- |
| float / uint | `/v1/write/metric` | 默认按 item key 名称生成独立指标集，字段为 `value_float` 或 `value_uint`，支持显式映射。见 [当前上报契约](../README.md#delivery-contract) |
| 所有 log 类型 | `/v1/write/logging` | source 为 Point 名称，service 为标签，正文为 message |
| text / string | `/v1/write/keyevent` | df_message，保留原有值事件行为 |
| 采集、预处理、计算异常及恢复 | `/v1/write/keyevent` | 原有稳定事件身份、状态变化和故障关联；包括日志项错误 |
| Trigger 问题及恢复 | `/v1/write/keyevent` | 原有 df_event_id、df_fault_id 和恢复状态 |

使用检查项的最终数据类型决定路径，不根据 key、正文或 Windows Provider 猜测。依赖项和 LLD 生成项也使用同一规则。输出的是预处理后的有效内容；丢弃值不输出，发现文档只用于生成配置。

日志保留采集时间、纳秒、host、完整 item_key、允许的标签；原始日志时间、严重程度、Provider/来源、事件 ID、偏移和 mtime 分别写入 `zabbix_log_timestamp`、`zabbix_severity`、`zabbix_log_source`、`zabbix_logeventid`、`zabbix_log_offset`、`zabbix_log_mtime`。没有的可选元数据不伪造。保留原始严重程度，不推断应用级 status。自定义同名标签不能替换正文或伪造上述元数据。

## 配置与优先级

日志检查项可在 Web 的“基本配置 → 日志输出”中填写 source/service；原型使用发现规则 JSON 的 item_prototypes 对象配置相同字段。按原有保存、预览、确认发布流程生效。文件示例见 [logging-output.yaml](../examples/logging-output.yaml)。支持模板继承、主机/用户宏以及原型的 LLD 宏。

- source：检查项显式 `source` → 检查项 source 标签 → 主机 source 标签 → 检查项 measurement → `zabbix_agent`。
- service：检查项显式 `service` → 检查项 service 标签 → 主机 service 标签 → 解析后的 source。
- 实际选中的 source/service 标签必须只有一个值。若存在多个值，校验报错，须使用显式字段消除歧义；已被显式字段覆盖的低优先级多值标签不阻断配置。
- source/service 不接受纯空白或控制字符。空字段表示继承。源于导入标签的值可以被本地字段覆盖。

Guance 的 source 对应 Point 名称，日志中不重复写 source 标签；service 始终是单值标签。Windows Provider 保存在 zabbix_log_source，与应用日志分类分开。无法确定应用时使用默认值，按实际应用填写 source/service，不从日志路径猜测。

官方依据：[写入接口与 source/measurement](https://docs.guance.com/datakit/apis/)、[日志 source/service](https://docs.guance.com/en/datakit/datakit-logging/)。

## 持久化、发送与升级

三个类别各自组批和重试，共用本地 WAL 的收件、计算、投递提交边界。日志通道故障不阻塞指标和事件。沿用 Protobuf/gzip、认证失败保留、退避、413 拆分及失败队列重放；DataWay 确认与最终入库仍分开，端到端至少一次。

配置快照绑定收件；更改 source/service 只影响后续采集。已经提交的日志输出保留原编码与映射，重启或重试不重新计算。旧开发版已经生成的 keyevent 日志也保留原样，不改写历史发件队列；升级后新计算的 log 数据使用 logging。

本地 WAL 状态版本升至 **12**，阻止旧程序忽略日志映射配置或无法消费 logging 积压。支持从 v1–v11 升级；包括离线 status，首次打开会先发布新检查点。升级前停服务并备份完整配置、凭据和 state_dir；回退必须恢复对应备份。WAL 帧布局没有改变。

## 验证记录

| 验证 | 实际结果与范围 |
| --- | --- |
| Linux arm64 / amd64 | OrbStack 完整 race 测试及 vet 通过，两个架构均构建网关和 mock-dataway。 |
| 日志处理回归 | 预处理后的正文、元数据、采集时间/纳秒、宏、LLD 映射、保留字段优先级、默认值和多值歧义检查通过。配置更改前后的积压使用各自原映射，WAL 重开后保持。 |
| 独立发送及重试 | logging 503 时 metric/keyevent 正常送达；logging 积压保留，重开 WAL 后重试送达。三条实际 Protobuf/gzip 探测及 403 失败分类通过。 |
| 真实 Linux Agent | 6.0、7.0、7.4 × Agent/Agent 2，共 6 个明文 Agent、36 条日志检查通过；包含追加、rename 轮转、全局正则、刷新、下游中断、重连、Agent/网关重启和 source/service。此轮没有重跑真实证书/PSK 矩阵。 |
| 真实 SNMP | Net-SNMP 轮询、LLD、Trap 正则及 fallback、v3 热发布、错误恢复通过；两个 log 型 Trap 均核对 logging 路径及默认 source/service。 |
| 收件至投递 | 模拟 DataWay 解码三类 Protobuf，核对日志正文、元数据、指标和文本事件；日志采集异常及恢复仍是 keyevent；Trigger 跨重启保持故障关联。 |
| 故障恢复 | Agent ACK 丢失、SIGKILL、下游断连、DataWay 响应丢失及稳定载荷重试通过；v1–v11 升级回归通过，实际 v11 旧程序拒绝 v12，v12 正常恢复。 |
| 控制台 | 本机 Chrome 实际编辑、预览、发布并回显 source/service；发布后真实协议输入的日志确认为 nginx_access / checkout-api；三个 DataWay 测试结果均 HTTP 200；无浏览器 warning/error。 |
| 容器 | 两架构最终镜像作为 UID 10001、只读根文件系统启动，配置发布、凭据权限和真实 SNMP 采集通过。 |

最初真实 Agent 脚本仍按 keyevent 的 value 类型统计日志，导致旧断言失败；已经按新日志契约修正并重新通过。失败记录保留，不计为成功验证。

主演示 `http://127.0.0.1:18092/console/` 在停机完整备份后升级到 v12，修订仍为 6，配置与 DataWay 目标未改变，healthz/readyz 通过。私有备份 `var/logging-output-upgrade/console-demo-before-v12.tar.gz` 权限 0600，仅保留本机，不收入交付；旧进程的已删除可执行文件无法从 OrbStack /proc 读取，因此旧程序摘要记录的是升级前保留的 v11 二进制备份。

日志功能随后与独立 WAL v13 合并交付在 `dist/host-object/`，详见 [通道说明](output-channels-20261108.md)。包含源码、相对 preprocessing-state 交付的补丁、双架构程序/镜像、配置/systemd 示例、报告及验证证据。镜像与程序摘要在 manifest.json 和 SHA256SUMS 中。没有远程推送。

本轮不宣称完成全部模板语义；真实 Windows Agent、完整 24 小时/断电/容量验收未在本轮完成。Windows 样式协议元数据的自动化测试不代替真实 Windows/eventlog。模拟 DataWay 的确认不代表真实工作空间可查询。
