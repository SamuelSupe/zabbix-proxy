# 被动 Agent 可用性与官方 Linux 模板验收

本报告为 WAL v16 阶段记录；后续多 Agent 接口绑定及 WAL v17 见 [接口报告](agent-interfaces-20261108.md)。

日期：2026-11-08。承接 [库存与导入报告](configuration-inventory-20261108.md)，当前存储读取边界为 WAL v16。

## 已实现的行为

`zabbix[host,agent,available]` 支持导入和本地配置，由网关内部调度产生数值，发送至 metric。
返回值采用被动接口契约：**0 不可用、1 可用、2 未知**；主动心跳的 Unknown/Unavailable 编码与此不同。

| 状态或输入 | 处理 |
| --- | --- |
| 尚未观测、无有效被动采集项 | 2，未知 |
| 成功响应、合法空 JSON 响应、Agent 返回检查项不支持 | 接口可用，清除错误起点和重试门限；空结果不生成伪样本 |
| 首次连接失败、协议错误、超时或 TLS 失败 | 保留原可用性，记录不可达起点 |
| 不可达阶段 | 每个接口只放行一个探测，使用不可达重试间隔；不等待检查项的长周期 |
| 持续失败达到判定周期 | 变为 0，改用不可用重试间隔 |
| 后续有效响应 | 立即回到 1；检查项本身仍可能不支持 |

服务 YAML 的 `agent_availability` 支持 `unreachable_period` / `unreachable_delay` / `unavailable_delay`，默认 45s / 15s / 60s，对应 Zabbix daemon 默认值。每个参数为 1s–1h 的整秒，可通过配置发布更新。
示例：[passive-availability.yaml](../examples/passive-availability.yaml)。Zabbix Server 的这些启动参数不在模板导出中，使用自定义参数迁移时需要显式配置。

通信结果与收件在同一 WAL 事务提交，并在写入失败时重试；调度读取的内部值也随任务持久化，避免处理积压时改读较晚状态。
重启保留不可达起点及重试门限。端点变化、A → B → A、禁用后重新启用不会复用旧接口状态；旧配置的在途结果写入其原代际。
未持久化或因关闭取消的请求不改变可用性。

## 官方模板与真实运行

未经改写的官方 `Linux by Zabbix agent` 6.0 / 7.0 / 7.4 YAML 均通过导入及计算图校验。
每个版本分别使用官方 Agent 和 Agent 2，共六个明文被动采集组合，在 OrbStack 中运行完整模板。
校验真实核心指标、普通文本、依赖项和发现实例输出；对 7.4 Agent 2 停止/启动，核对原模板的不可用问题和恢复事件关联到同一个 `df_fault_id`。
故障阶段仅通过本地覆盖把可用性和 agent.ping 周期设为 1s、`{$AGENT.TIMEOUT}` 设为 3s；原始模板文件保持不变，常规采集阶段使用其原周期。
发现后的速率检查项仍遵守模板的正常周期；不能把第一次被预处理丢弃的计数器当作失败或零值。

原生状态对照使用固定官方 Server **6.0.49 / 7.0.32 / 7.4.16** 和真实 Agent，采集未知→不可用→可用、有效但不支持的响应、再次不可用及恢复。
使用 4s / 1s / 2s 加速故障周期，回放原生状态变化并核对内部检查值；本地回归另外覆盖默认 45s / 15s / 60s 的边界。
原生数据库的异步接口标志与 `disable_until` 可能不同时落库，过时门限不被当作实际探测时刻；这组对照不是毫秒级调度一致性证明。

完整测试入口：

```sh
python3 scripts/linux-template-qualification.py
python3 scripts/zabbix-semantics.py --availability-only --version 6.0
python3 scripts/zabbix-semantics.py --availability-only --version 7.0
python3 scripts/zabbix-semantics.py --availability-only --version 7.4
```

原生测试只作为验收环境，网关正常运行不依赖 Zabbix Server。DataWay 使用用户确认允许的模拟服务，解码真实 Protobuf/gzip 数据。

验收记录：

| 检查 | 实际结果 |
| --- | --- |
| 原生 6.0 / 7.0 / 7.4 状态对照 | 三者通过；捕获及回放记录收入交付包 |
| 完整模板、真实 Agent/Agent 2 | 六个组合通过，核心检查 36 项；发现项输出分别为 9 / 9 / 18 / 18 / 18 / 18 项 |
| 模板不可用问题与恢复 | 同一 `df_fault_id`，恢复状态 `ok` |
| LLD 热更新 | 与发现无关的宏修改后，未意外清空发现实例 |
| 本机 Chrome | 预览 45s→5s、15s→1s、60s→2s，并确认应用成功；隔离测试服务版本从 1 更新至 2 |
| 两架构及恢复 | Linux arm64 / amd64 全量 race、vet、构建和镜像运行通过；待发送载荷/ID/重试状态迁移保持，v15 读者拒绝 v16 |

完整模板运行记录：`test-results/linux-templates-20261108-165932/`。本机演示服务已备份后升级为 v16，配置和 DataWay 目标保持；私有备份 `var/passive-agent-availability-upgrade/console-demo-before-v16.tar.gz` 不随交付包分发。

## 同轮修复

- 修改 `{$AGENT.TIMEOUT}` 等与发现规则无关的主机宏，不再清空该模板已有的发现实例。检查相关宏族，包括仍带 LLD 上下文的宏；真正影响规则的变更仍重建。已有投影/脱离副本测试补充了无关宏和正则上下文场景，真实模板故障测试也检查未发生意外重建。
- 采集异常事件 ID 加入技术主机名，避免多个网关中相同收件序号、item ID 和事件类型在不同主机间冲突；同一事件重试身份保持稳定，既有待发送载荷不重写。
- Agent 接口导入选择默认/main 接口，避免后面的非默认接口覆盖它。网关仍以每主机一个 Agent 端点为边界，显式引用次级 Agent 接口的检查项拒绝导入，避免向错误端点采集。

## 升级与验证边界

v16 增加被动接口状态、端点代际和调度参数读取边界。升级前停止程序，备份整个 `state_dir`（含四个 outbox 子目录）；读取 v1–v15 后先原子发布 v16 检查点。
旧 v15 程序必须拒绝读取，回退需要恢复匹配的升级前备份。指标、日志、事件和 HOST 对象的独立 WAL、至少一次投递契约继续保留。

交付验证记录在 `dist/passive-agent-availability/validation/`，包含原生捕获/回放、六个 Agent 运行组合、双架构 race/vet、镜像运行、WAL 故障与 v15→v16 迁移。
Alpine Agent 镜像缺少系统包管理器时，`system.sw.packages*` 返回原生不支持；采集异常被保留，不伪造软件包数据。

这次通过的是这些官方 Linux 模板的导入与实际运行，不等于所有 Zabbix 模板/所有语义均已认证。
多 Agent 接口逐项绑定、所有原生并发/计时组合、原生 Server 对完整模板每一个动态数值的逐样本对照，仍为未完成项；真实 Windows、24 小时运行和物理断电验证也不由本次 Linux 验收覆盖。
`fully_compatible` 保持 false。

参考：[内部检查编码](https://www.zabbix.com/documentation/7.4/en/manual/config/items/itemtypes/internal#zabbix-host-type-available)、
[不可达与不可用机制](https://www.zabbix.com/documentation/7.4/en/manual/appendix/items/unreachability)、
[服务默认参数](https://www.zabbix.com/documentation/7.4/en/manual/appendix/config/zabbix_server)、
[原生接口状态机](https://github.com/zabbix/zabbix/blob/release/7.4/src/libs/zbxcacheconfig/dbconfig.c)。
