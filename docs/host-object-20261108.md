后续被动 Agent 可用性与官方 Linux 模板阻断已在 [v16 可用性报告](passive-agent-availability-20261108.md) 中补齐；本文保留对应交付阶段的结果。

# DataKit 兼容主机对象与第四条输出 WAL

最新库存配置与 WAL v15 见 [库存与导入报告](configuration-inventory-20261108.md)；本文记录 HOST 对象交付阶段。

日期：2026-11-08。包含此前 [独立输出通道](output-channels-20261108.md) 与 [日志路由](logging-output-20261108.md) 的工作。用户明确选择在缺少主机信息时自动补充 Agent 标准采集项。

## 输出契约

主机对象发送到 `/v1/write/object`，类别为 `object`，对象类名 **HOST**。`host`、`name` 使用配置的技术主机名，与指标及日志的 host 一致。`os`、`arch`、`unicast_ip` 使用远端 Agent 的可用数据或明确配置的主机标签/连接 IP；不使用网关机器的硬件和进程信息。

对照 [官方主机对象文档](https://docs.guance.com/integrations/hostobject/) 及 DataKit `hostobject/input.go`、`info.go`、`measurement.go`。本机参考代码为干净的提交 `45d83991d7ec7886cbdbbd801197301185c80640`，文件摘要收入交付验证资料。复用 `cliutils/point.DefaultObjectOptions`，Protobuf/gzip 编码。

| 字段 | 类型及单位 | 来源 |
| --- | --- | --- |
| name、host、os、arch、unicast_ip | 标签、字符串 | 技术名称；Agent OS/架构；真实地址 |
| start_time | uint64，Unix 毫秒 | system.boottime 的秒数转换；与 DataKit 源码类型一致 |
| num_cpu | int64，个 | system.cpu.num |
| cpu_usage | float64，0–100% | 100 - CPU idle |
| mem_used_percent | float64，0–100% | Linux 按 DataKit 固定版本的 Total - Free - Buffers - Cached - SReclaimable；其他受支持平台使用可用内存 |
| load | float64 | 全部 CPU 的 5 分钟 load |
| disk_total | uint64，字节 | 文件系统容量汇总，与 DataKit 源码类型一致 |
| disk_used_percent | float64，0–100% | 已用/总容量加权计算 |
| diskio_read_bytes_per_sec、diskio_write_bytes_per_sec | int64，B/s | Agent 读取的 /proc/diskstats，两次有效计数之差/秒 |
| net_recv_bytes_per_sec、net_send_bytes_per_sec | int64，B/s | Agent 读取的非回环接口字节计数，两次有效计数之差/秒 |
| message | JSON 字符串 | host.meta/cpu/mem/net/disk、collectors、config |

`message.host.meta.boot_time` 为秒数；host.meta 保留 host_name、os、platform、platform_family、platform_version、kernel_release、arch。CPU 使用 DataKit 的 `vendor_id`、`module_name`、`cores`、`mhz`、`cache_size`；内存使用 `memory_total`、`swap_total`；磁盘和网卡沿用 DataKit 嵌套字段名与 JSON 类型。

字段只在数据有效时填写。Agent 不运行 DataKit，无法证明的 datakit_ver、logging_level、is_docker 不填；Agent 版本放在 message.collectors 的 zabbix_agent 中。CPU 型号、MTU、接口地址等受 Agent/平台能力限制，缺失不伪造为网关值或零值。当前原生网络来源不能在所有平台提供完整 MTU/flags/每接口 IPv4；这些可选字段保持缺失。网络接口筛选范围来自 Agent 可见的非回环接口，不保证与 DataKit 本机默认虚拟接口过滤完全相同。

## 自动采集与配置

通过服务配置文件启动时默认启用，每 60 秒刷新；可配置：

```yaml
host_objects:
  enabled: true
  interval: 60s
```

周期为 10 秒至 24 小时的整数秒。采集使用现有 Agent 主动/被动机制；优先采用已启用的主动项，否则采用主机的被动方式。已有同名完整 key（包括禁用项）由用户配置决定，不改写其周期或预处理。对象读取复用项的原始 Agent 值，用户指标继续使用预处理结果。

补充标准 key 包括 CPU/内存/load/启动时间/OS/架构、vfs.fs.get、net.if.discovery、system.hw.macaddr，以及 Linux /proc 与 /etc/os-release 的只读 vfs.file.contents。没有增加 Agent 插件或远程命令。平台不支持、权限或 AllowKey 限制会出现在对象 collectors 的诊断中，不反复生成采集事件。自动项不进入普通检查项列表及用户 item_count/foreach 聚合。

对象范围为已启用的 Agent 主机。自动项的身份持久化，周期热更新时保留身份，关闭后停止新增采集。原始观测保存在 WAL 状态中，即使检查项不保留历史也可构建对象；过期、未来及无效值不变成当前事实。计数器首次采样、设备集合变化、单设备重置或过长断档时重新建立基线。Object 定时任务有持久化标记，重启不重复排入同一个未完成任务。

## 存储与升级

四条输出通道为 `outbox/metric`、`outbox/logging`、`outbox/keyevent`、`outbox/object`。对象载荷、投递确认、重试和失败状态使用自己的 WAL；共享主收件/计算协调检查点，保留跨通道原子发布。详细边界沿用独立通道说明。

格式版本 **14**，支持 v1–v13；旧程序拒绝新状态。升级及回退需备份/恢复整个 state_dir、配置和凭据，包含四个 outbox 子目录。既有已提交载荷不重解释，旧 keyevent 日志仍按原类别投递。

## 验证记录

| 验证 | 实际结果与范围 |
| --- | --- |
| Linux 两架构 | OrbStack arm64/amd64 完整 race 与 vet 通过；网关和 mock-dataway 均构建；前端 9 项测试及生产构建通过。 |
| HOST 契约 | 实际解码 Protobuf，对照类名、标签、字段类型、毫秒/秒及嵌套 message；复用项的预处理不改变对象原始事实，指标仍使用预处理结果。 |
| 采集边界 | 自动项复用、被动方式、周期变更身份稳定、关闭清理、foreach/item_count 隔离通过；乱序旧值、缺失/不支持值、重启缓存、持久化任务合并及单设备计数器重置通过。Linux 内存百分比对照 DataKit 固定依赖的实际计算定义，未用 MemAvailable 替代。 |
| 真实 Agent | 6.0/7.0/7.4 × Agent/Agent 2 明文，另加 7.4 Agent 2 PSK/证书，共 8 个真实 Agent；主动与被动共 16 个对象配置全部通过。检查 HOST、技术名称、OS、架构、CPU、内存、启动时间及 JSON 结构；48 条日志轮转/重连/重启检查也通过。 |
| 四通道及故障 | 指标/日志/事件/HOST 实际协议输入及模拟 DataWay 解码通过；日志与 Trigger 跨重启关联保持。ACK 丢失、SIGKILL、下游中断、响应丢失及稳定重试载荷通过。 |
| 旧版迁移 | 真实 v13 产生三类积压和退避；v14 逐字节、逐 ID/流/退避元数据核对并投递，再实际生成 object 输出；v13 程序拒绝 v14。格式 v1–v13 的升级读屏障回归通过。 |
| 配置与 SNMP | 来源、预览、热更新、缺失配置恢复、LLD 保留/重置、真实 Net-SNMP 及 Trap 的日志路由回归通过。 |
| Chrome | 本机实际编辑主机、预览并应用；普通列表仍显示 4 个用户检查项，自动项未写成本地项。四个 DataWay 测试均 HTTP 200，无 warning/error。 |
| 容器 | 两架构最终镜像以 UID 10001、只读根文件系统运行；控制台发布、私有凭据和真实 SNMP 通过。 |

最初迁移脚本在旧程序启动前调用了新版离线 status，使测试目录提前升级，旧读器因而正确拒绝；工具改为等待在线管理 socket 后，在新目录重跑通过。初始失败日志保留，不计为通过结果。

主演示 `http://127.0.0.1:18092/console/` 已停服务完整备份后升到 v14。原配置文件与 DataWay 目标不变；默认自动采集使有效配置由修订 6 升为 7，四通道及 healthz/readyz 通过。备份 `var/host-object-upgrade/console-demo-before-v14.tar.gz` 为 0600，仅保留本机，不收入交付。

交付位于 `dist/host-object/`：完整源码、相对 preprocessing-state 交付的补丁、双架构程序和镜像、配置/systemd 示例、报告、参考文件摘要与验证证据。产物身份及限制见 manifest.json，校验见 SHA256SUMS。没有远程推送。

DataWay 使用用户认可的模拟服务，确认接收不代表真实工作空间可查询。完整模板兼容、真实 Windows/eventlog、24 小时、宿主断电与容量验收仍未完成。
