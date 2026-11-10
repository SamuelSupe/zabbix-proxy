# 多 Agent 接口绑定与隔离验收

后续 WAL v18、嵌套发现、接口默认值、SNMP 恢复和双向 TLS/CRL 的实际范围见 [兼容扩展报告](compatibility-expansion-20261108.md)。以下版本号及验收描述为本阶段历史记录。


日期：2026-11-08。当前 WAL 版本为 17，承接 [被动可用性报告](passive-agent-availability-20261108.md)。本轮补齐此前限制为单 Agent 端点的执行链路。

## 配置与执行

- 主机使用 `agent_interfaces` 配置多个 `id / main / address`；被动检查项、发现规则及检查项原型使用 `agent_interface` 绑定。未指定时使用主接口，没有显式主接口时使用列表首项；不能同时声明多个主接口。
- Zabbix 文件导入及 API 同步共用导出解析流程，保留全部 Agent 接口及 `interface_ref`，不再拒绝次级接口。接口按 ID 合并，本地显式字段覆盖导入/API 字段。未知引用、重复 ID、无效地址或端口阻断发布。
- 旧主机 `address` 写法继续可用；与接口列表同时声明时，它显式覆盖主接口地址。控制台把旧端点转换为接口列表时清除该覆盖，避免修改主接口后被旧地址覆盖。
- 接口地址支持用户宏，发现主机接口支持 LLD 宏和 IPv6。发现主机未声明自定义接口时继承父主机的全部接口。各接口共享主机级传输与认证设置，主动连接身份验证流程保持独立。
- 查询、失败门限、单探测调度和持久状态均按接口隔离。即使两个接口地址相同，状态也不合并。改变其中一个端点、禁用后重新启用或 A→B→A 切换，不能复活旧状态；旧配置在途响应只更新原代际。
- `zabbix[host,agent,available]` 仍只读取主 Agent 接口：0 不可用、1 可用、2 未知。次级接口故障不影响主接口状态。主接口没有有效被动检查项时返回未知。
- UI 支持添加/编辑接口、选择主接口、为检查项选择接口。列表和详情显示端点，变更预览显示具体接口地址及绑定，来源报告保留逐字段覆盖关系。

配置示例：[agent-interfaces.yaml](../examples/agent-interfaces.yaml)。迁移检查中遗留的单端点必填规则已一并修复；只有接口列表的有效配置现在可直接预览和发布。

## 实际验证

| 范围 | 结果与证据 |
| --- | --- |
| 原生 Server 6.0.49 / 7.0.32 / 7.4.16 | 三版本真实 Agent 主接口 + Agent 2 次级接口：分别停止任一端点，另一个持续采集；内部检查只跟随主接口。保留原生 JSON 导出、接口状态及内部值。 |
| 网关导入与执行 | 逐版本导入上述原始 JSON，通过本地 ID 覆盖测试地址。检查主/次接口故障隔离、次级接口 LLD 原型输出、不可用状态跨进程重启保留、主接口恢复；三个版本均通过。`test-results/agent-interfaces-20261108-173127/`。 |
| 官方 Linux 模板回归 | 6.0 / 7.0 / 7.4 × Agent / Agent 2，六个明文组合，36 项核心检查，均有发现项实际输出；7.4 Agent 2 的原模板问题/恢复关联同一 `df_fault_id`。`test-results/linux-templates-20261108-173127/`。 |
| 边界回归 | 同地址不同接口隔离、主接口切换、A→B→A、旧配置在途结果、重启、每接口恢复探测、错误响应分类、API 同步绑定和导入本地覆盖通过。 |
| Linux arm64 / amd64 | 全量 `go test -race ./...`、`go vet ./...`、构建通过；两架构镜像使用非 root、只读根目录，真实 SNMP 和认证控制台发布通过。 |
| WAL | 收件重试、崩溃/不确定投递恢复通过；真实 v16→v17 迁移保持积压载荷、ID、流标识与重试状态，v16 读者拒绝新状态，四个通道均恢复投递。 |
| 本机 Chrome | 隔离测试地址 `http://127.0.0.1:33469/console/`：从旧单端点转换双接口，绑定 `agent.ping` 到 agent2，核对具体变更并成功应用至版本 2。页面及交互通过，无框架错误遮罩；未收集开发者控制台日志，也未做移动端验证。 |

原生证据目录分别为 `test-results/semantics-6.0-20261108-172402/`、`test-results/semantics-7.0-20261108-172402/`、`test-results/semantics-7.4-20261108-172354/`，其中 `multi-interfaces.json` 记录故障阶段，`multi-interface-export.json` 是原始导出。原生可用性计时采用 4s / 1s / 2s 加速周期，不证明所有并发调度组合及毫秒级时序等价。六组 Linux 模板的故障阶段继续使用报告中说明的本地加速覆盖。

可复现入口：

```sh
python3 scripts/zabbix-semantics.py --availability-only --version 6.0
python3 scripts/zabbix-semantics.py --availability-only --version 7.0
python3 scripts/zabbix-semantics.py --availability-only --version 7.4
python3 scripts/agent-interface-qualification.py
python3 scripts/linux-template-qualification.py
```

前三条生成原生多接口证据，第四条使用各版本最近一次通过的原始导出和固定镜像摘要。报告中的核心/发现输出是观测结果，不表示完整模板每个动态数值都已与 Server 逐样本对照。

## 升级与剩余范围

升级前停止服务并备份整个 `state_dir`，包括四个输出子目录。旧单端点 v16 的队列、状态及代际保持可读；接口列表及独立代际需要 v17，旧程序必须拒绝。回退须恢复匹配的备份。演示服务已备份后升级，配置文件、DataWay 目标和既有 item ID 保持，健康与就绪检查均为 200；私有备份 `var/agent-interface-upgrade/console-demo-before-v17.tar.gz` 不随交付包分发。

本轮真实采集矩阵使用明文；没有重新执行多接口的证书/PSK 全矩阵，也未重新执行真实 Server 的实时同步发布流程（同步解析路径有 API 回归）。Windows/eventlog、24 小时运行、物理断电、测量容量以及所有模板的逐样本原生对照仍未完成。DataWay 使用用户接受的模拟服务。`fully_compatible` 保持 false。

参考：[主接口可用性契约](https://www.zabbix.com/documentation/7.4/en/manual/config/items/itemtypes/internal#zabbix-host-type-available)、[接口默认选择](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/hostinterface/object)、[检查项接口绑定](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/item/object)。

后续 WAL v20 补全见 [关联阶段、接口宏及三级发现报告](correlation-edges-20261108.md)：新事件直接命中的关联规则先执行，涉及旧问题的规则再匹配并排队关闭；同次计算中新产生的问题不作为旧问题。Agent/SNMP 接口导入保留原始 `ip`、`dns`、`use_ip`，事件名和标签支持 `HOST.IP/DNS` 及按引用项绑定的索引宏。地址编辑会更新选中的 IP/DNS 字段并保留未使用字段，预览中同时展示二者。嵌套原型中父级已展开的字段保持固定；子行仍能提供其他宏的后备值。LLD 过滤器里的用户宏上下文按字面量查找及回退，不随当前行展开。这些是新确认的语义，更早报告中的缺口和父子宏描述是当时的记录。
