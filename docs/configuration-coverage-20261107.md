# 配置覆盖补齐与验证（WAL v6）

预测函数、事件宏和当前 WAL v7 见 [本轮执行语义报告](execution-coverage-20261108.md)。

日期：2026-11-07，Asia/Singapore。本报告接续模板补齐及深度优化报告，以下为当前实现状态。
**完整兼容发布仍被阻断，不能承诺任意 Zabbix 导入配置均正确执行。**
保持独立 Go 服务、本地 WAL、本地字段优先于 API、Agent/SNMP 采集以及 DataWay metric/keyevent。
真实 DataWay 验收按用户要求由能解码真实 Protobuf Points 的模拟服务替代。

## 本轮实现

| 能力 | 行为及边界 |
| --- | --- |
| 同名多值标签 | 主机、模板、检查项和 Trigger 使用名称/值集合，继承、LLD 覆盖、foreach 筛选和问题关联不再覆盖同名的其他值；完全相同的组合去重。保留原来的单字符串写法，多值使用数组，也可读取原生标签数组。API/本地同一对象的显式本地键仍覆盖该键；关联模板标签按集合合并。 |
| 事件名称 | 导入 YAML/JSON/XML 的 `event_name`；留空使用定义名称。支持已实现的主机名称、检查项值宏及 `{?EXPRESSION}`，表达式使用现有历史/数学计算器，随配置编译并缓存。模板和 LLD 引用按具体主机展开。问题名称独立持久化，重启、手工关闭和退休恢复可沿用原问题标题。正常恢复标题按恢复时的值计算，与本次原生样例一致。 |
| 采集间隔 | 被动 Agent、SNMP 和计算项支持灵活时段、重叠时段最小值、零间隔停采，以及 `md/wd/h/m/s` 日历过滤、范围、列表和步长。按 IANA 时区处理 DST，调度决定和待执行计算项一起提交 WAL；重启不重复入队。检查项不重叠执行。固定间隔保留首次立即采集，后续按稳定 ID 分散相位。 |
| LLD 主机覆盖 | 支持状态、是否发现、追加模板、资产模式和多值标签操作。按展开后的技术名称匹配，按 step/stop 顺序执行。递归补齐仅在覆盖操作中引用的模板及祖先，配置快照固定所需模板和宏，实例生成时无需访问 Server API。候选实例继续通过完整图校验；不支持的模板操作会在预检中阻断。 |
| 控制台 | 主机、模板、检查项和 Trigger 均可编辑多值标签；Trigger 增加事件名称；间隔输入给出原生写法示例；变更预览使用“事件名称”标签。LLD 覆盖通过现有发现 JSON 编辑及样本试跑管理，没有新增独立可视化覆盖规则编辑器。 |

DataWay 每个标签名只能存一个字符串：单值保持原样，多值编码为排序且去重后的 JSON 数组字符串，
例如 `role=["host","item","trigger"]`，不拆成多份指标。问题和恢复仍关联稳定的 `df_fault_id`。
接收时配置版本绑定、至少一次投递和三段持久化提交边界保持不变。

灵活间隔示例为 `60s;10s/1-5,09:00-18:00`；每天 9 点和 18 点为 `0;h9,18`；每十秒为 `0;s/10`。
基础间隔上限 86400 秒；灵活间隔按原生解析规则允许至 2147483647 秒。
网关使用自己的持久 item ID 分散周期相位，不承诺与原 Server 数字 ID 的具体轮询秒完全相同。
Agent 2 主动检查接收完整间隔，由 Agent 的本地时区调度；经典 Agent 6.0 原生不支持主动自定义间隔，
旧通信格式仅收到基础周期。迁移日历规则时应明确对齐网关和 Agent 时区。

本次原生对照发现并修复了“过度展开”：`{ITEM.KEY}` 在事件名称普通文本中原样保留，
在表达式宏的指定位置才展开；采集值或表达式结果中的花括号不被再次当成宏。
定义名称中的用户宏变化不改变自动分配的 Trigger 身份。

## 实际验证

| 验证 | 结果 |
| --- | --- |
| OrbStack Linux arm64/amd64 | 两架构完整 `go test -race ./...`、`go vet ./...` 通过；新增 API、导入及边界回归通过。 |
| 原生 6.0.49 / 7.0.32 / 7.4.16 | 捕获并比较多值事件标签、问题/恢复名称、表达式宏、LLD 追加模板/资产模式/标签；全部通过。原有预处理 49/59/59 组、扩展计算 46/50/51 组、SNMP/Trap 和生命周期样例也通过回放。最终来源再次核对新增主机原型和事件配置。 |
| 官方间隔样例 | 7.4.16 源码包中 61 个下一次采集时间和 59 个已解析间隔校验样例通过，涵盖 DST 重复/缺失小时、月日+星期交集及 Apia 跳日。Server 的主动队列 nextcheck 和未展开用户宏样例未冒充 Agent 调度验证。两个 POSIX 固定偏移样例仅验证时间运算，不代表配置接受任意 POSIX TZ 字符串。 |
| 真实 Agent | 最终 arm64 二进制通过三个版本、Agent/Agent 2、主动/被动及明文/证书/PSK 的 54 项矩阵；18 个真实 Agent 的深度流程通过，包含日志轮转、配置刷新、TLS 1.2/1.3 PSK、认证失败及重启恢复。 |
| 真实日历采集 | 三个版本 Agent 2 的主动采样及网关被动采集通过。额外保存首次响应时刻；初始化探测可能让第一次响应跨秒，后续稳定采样按规则执行。时间戳保持真实完成时刻，不用计划时刻代替。此验证不建立过载时的实时完成保证。 |
| 恢复和配置 | WAL 故障脚本、断连及响应丢失；配置报告、预览、热更新和失败保持原配置通过。多值标签关联恢复、问题名称及日历计划重启回归通过。v1–v5 检查点升级保留收件和去重；实际旧 v5 二进制拒绝 v6 检查点。 |
| SNMP | Net-SNMP 接口、认证/隐私、动态发现、Trap/Inform、热更新与重启脚本通过。 |
| 交付镜像 | 两架构镜像以 UID 10001、只读根目录运行，JavaScript、SNMP、内嵌页面、登录、配置发布、凭据 0600 及 DataWay 配置更新通过。 |
| 本机 Chrome | 1512×861 桌面：登录、同名标签添加/保存、事件名称修改、预览和应用，再次打开确认持久保存；无框架报错或相关 console error/warn。未检查移动端。截图及运行构建身份随验证资料保存。 |

首轮真实对照的不一致记录和首次响应跨秒的测试记录一并保留，最终成功记录单独列明。
本轮未声明新的吞吐或内存容量结果，也未把原生时间样例等同于完整调度压力验收。

## 存储和演示升级

当前为 WAL v6。多值标签、每个问题冻结的名称及发现主机模板目录需要新的读取边界；
v1–v5 可升级，旧程序必须拒绝 v6。升级前停止服务并备份完整配置和状态目录；
降级须恢复匹配备份。旧问题缺少冻结标题时只能沿用其定义名称，不能还原未保存的历史标题。

主控制台演示 `http://127.0.0.1:18092/console/` 已停止、完整备份后更新至本轮二进制。
配置文件及 DataWay 目标保持一致，活动配置从修订 5 更新至 6，健康与就绪检查通过。
备份：`var/configuration-coverage-upgrade/console-demo-before-v6.tar.gz`，包含凭据，应仅用于受控恢复，
不放进交付压缩包。原 SNMP 和来源同步独立演示未更新。
Chrome 截图来自隔离控制台，同一前端资源；最终镜像另有完整 API 冒烟验证。

## 复现及交付

- 配置示例：[configuration-coverage.yaml](../examples/configuration-coverage.yaml)。
- 原生 Server：运行 `scripts/zabbix-semantics.py --version 6.0`（同样支持 7.0、7.4）。
- 实际 Agent：`scripts/agent-matrix.py`、`scripts/agent-deep.py`；日历扩展加 `--variants agent2 --modes unencrypted --custom-intervals`。
- 间隔样例：从官方 7.4.16 源码包读取 `tests/libs/zbxexpr/calculate_item_nextcheck.yaml` 与 `zbx_validate_interval.yaml`，
  保存为同一目录的 `nextcheck.yaml`、`validate.yaml`，在 Linux 开发镜像设置 `ZBX_INTERVAL_REFERENCE` 后执行 `go test -v ./internal/config -run TestNativeInterval`。
- 两架构二进制、源码、镜像归档、来源摘要、变更补丁、结果和截图位于 `dist/configuration-coverage/`；`manifest.json` 记录精确构建身份及证据位置，`SHA256SUMS` 校验交付文件。

本轮未推送远程、没有标记完整兼容版本。

## 仍未完成的发布门槛

1. 全部内置宏位置、事件宏/函数宏（含表达式宏外包宏函数）、全部值格式及转义组合。当前只完成本文明确列出的事件名称能力。
2. 预测与季节函数、全部函数参数/类型边界和长期历史/趋势差分。
3. 嵌套 LLD 等新增发现语义、全部规则变化/乱序/丢失生命周期；自动资产字段填充。资产模式覆盖不等于自动资产采集。
4. 原生 JavaScript 缓存复用/连续错误重置；所有 XML/JSONPath/Prometheus 组合和企业 HTTP/Vault 认证的真实验收。
5. 全局事件关联及同层模板数字 ID 决胜等 Server 语义。
6. 真实 Windows/eventlog、至少 24 小时持续运行、宿主机断电和完整证书吊销验收。

这些缺口继续显示 `partial` / `fully_compatible=false`。检测并拒绝缺失能力只能防止误运行，不作为完成兼容的证明。

官方参考：[自定义间隔](https://www.zabbix.com/documentation/7.4/en/manual/config/items/item/custom_intervals)、
[标签继承](https://www.zabbix.com/documentation/7.4/en/manual/config/tagging)、
[LLD 覆盖对象](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/discoveryrule/object)、
[按位置支持的宏](https://www.zabbix.com/documentation/7.4/en/manual/appendix/macros/supported_by_location)。
