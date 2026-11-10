# 兼容性扩展与验收（WAL v18）

日期：2026-11-08，Asia/Singapore。承接 [多 Agent 接口报告](agent-interfaces-20261108.md)。本轮实现六组兼容缺口并做原生对照；`fully_compatible` 仍为 false。生产采集不依赖 Zabbix Server，Server API 仅是可选配置来源。

## 新增能力与修复

| 范围 | 本轮行为 |
| --- | --- |
| SNMP 可用性 | 按接口持久化错误起点、重试时间、探测项和状态；使用独立 `snmp_availability` 策略，默认 45s/15s/60s。首次错误进入不可达阶段，达到门限后不可用，失败接口只安排一个恢复探测；健康接口继续采集。`zabbix[host,snmp,available]` 读取主接口，0/1/2 分别表示不可用/可用/未知。 |
| 配置代际 | SNMP 端点或认证变化、禁用后重新启用创建新代际；旧配置在途结果不能污染新状态，A→B→A 不复活旧状态。未改动的旧接口可沿用 v17 的 0/1 观测；旧版本没有错误计时，不能补造历史故障起点。 |
| Agent 双向认证 | `tls_connect` 选择被动连接方式；`tls_accept` 独立允许一种或多种主动连接方式。API 读取原生数值标志；旧 `transport` 继续同时设定双向默认，并保留本地覆盖 API 的行为。主机编辑、列表、详情及变更预览同步支持；兼容报告显示实际生效的双向方式，并把旧 transport 的本地覆盖来源追踪到对应字段。PSK 密钥和 API 不可读取的身份仍需本地配置。 |
| CRL | 全局 `tls.crl` 由 OpenSSL 校验撤销列表及证书链，列表缺失、无效或证书被吊销时拒绝连接；配置要求 CA，认证失败不降级。TLS 文件/全局监听策略仍需重启。证书主机继续要求显式 Subject，以绑定主机身份。 |
| 宏优先级 | API 递归读取模板技术名称及原始数字 ID；同级冲突按较小模板 ID 选择，遍历和链接排序不改变结果。更近层级和主机显式宏仍优先。文件导出不含数字 ID 时，可使用本地模板 `source_id`，或在主机上显式覆盖冲突宏；缺少可靠 ID 时拒绝猜测。 |
| JavaScript | Engine 延迟启动一个可复用的隔离 Duktape 子进程，缓存字节码，保留全局变量；每次重新创建函数对象，不保留 `arguments.callee` 的调用属性。配置链变化重新编译，过期缓存按保留的执行计划回收。脚本超时杀死子进程，下次调用启动新 VM；不会自动重试结果不确定的 HTTP 副作用。 |
| 嵌套发现 | 导入 7.4 官方平铺 `discovery_rules`、`parent_discovery_rule` 和 `NESTED`/23 类型；父行 JSON 进入子规则预处理，父宏继承、子行同名宏覆盖。支持发现主机所链接模板中的嵌套根规则。子输入与父发现/处理进度同一事务持久化，绑定配置版本；配置刷新保留后代，删除父资源级联删除后代。 |
| 默认值与预检 | 修复官方导出省略默认 IP 的接口被拒绝：未声明 IP 使用原生默认 127.0.0.1，显式空值仍报错。修复配置诊断清除发现定义后，将有效 nested 模式误报为无发现规则的问题。 |

本轮原生捕获确认：6.0.49、7.0.32、7.4.16 的 JavaScript 调用错误计数以 `>3` 判断失效，即连续第四次调用失败后重建 VM；连续三次抛错后成功调用仍保留全局状态。编译失败与调用失败分别处理。这里以固定版本的实际行为为准，不能把“任意三次错误重置”作为实现。参见 [官方实现](https://github.com/zabbix/zabbix/blob/7.4.16/src/libs/zbxembed/embed.c) 与 [JavaScript 文档](https://www.zabbix.com/documentation/7.4/en/manual/config/items/preprocessing/javascript)。

嵌套发现遵循 [官方父行输入与宏继承契约](https://www.zabbix.com/documentation/7.4/en/manual/discovery/low_level_discovery/discovery_prototypes)。网关采用最多 64 层、每次最多 10000 行/实例及 32 MiB 展开预算；这些资源边界不代表原生无限制语义。JavaScript 单次默认 10 秒、512 MiB 堆，进程通信输入/结果各限制 32 MiB；预处理 VM 和全局变量不会随 WAL 恢复。

配置示例：[compatibility-expansion.yaml](../examples/compatibility-expansion.yaml)。SNMP 设备仍在独立菜单管理，四个输出 WAL 和本地字段优先规则保持。

## 实际验证结果

所有 Linux 运行验证在 OrbStack 中执行；amd64 是 Apple Silicon 上的执行环境，不等于物理 amd64 主机。

| 验证 | 实际结果与边界 |
| --- | --- |
| 原生三版本新增对照 | 6.0.49、7.0.32、7.4.16：模板 ID 冲突优先级、每版 13 步 JavaScript 全局/成功中断/三次及四次错误序列、SNMP 两轮故障恢复状态轨迹均通过。7.4 额外比较官方嵌套导出、三项实例及父资源删除级联。实时 API 的递归模板读取及默认 TLS 标志导入通过。 |
| 新原生捕获回放 | 上述三个固定捕获分别在 arm64、amd64 的实际引擎和存储中回放通过。原生 Server 本身为 arm64。 |
| 既有原生语义回归 | arm64 回放三版本既有预处理、历史函数、主机原型、事件/恢复、预测、基线和 STL 捕获通过；它是固定历史捕获回归，不冒充本轮重新捕获全部原生结果。 |
| 常规真实 Agent | 三版本 × Agent/Agent 2 × 明文/PSK/证书，主动、被动及依赖/计算输出，90/90 项到达模拟 DataWay。 |
| 双向混合 TLS | 同样三版本/两 Agent：主动明文+被动 PSK、主动 PSK+被动证书、主动证书+被动明文，90/90 项通过。 |
| TLS 1.3 PSK | 三版本/两 Agent，30/30 项通过，实际协商日志无缺项。Agent 2 6.0 无 TLSCipherPSK13 选项，验证其默认 ChaCha20；其他组合按 AES128-GCM-SHA256 验证。 |
| 官方 Linux 模板 | 六个真实明文 Agent 组合，36 项核心检查到达，全部有动态发现输出；7.4 Agent 2 的原模板问题/恢复关联同一 `df_fault_id`。保留模板内容摘要及故障阶段 1s/3s 本地加速覆盖。不是所有动态数值的逐样本 Server 对照。 |
| 真实 SNMP | Net-SNMP v2c 采集、依赖/发现、Trap 日志、触发器、不可用状态、故障期间重启、恢复、v3 试采集/凭据热更新、503 重试通过。此次没有重新进行双 SNMP 接口的真实故障隔离矩阵。 |
| 有意义的边界回归 | CRL 有效证书通过，被吊销及缺失 CRL 被拒绝；脚本无限循环超时后可继续运行；缓存函数对象不泄漏；父子宏同名、发现主机模板继承、父发现提交后重启再处理子行、热更新保留/删除后代通过。 |
| 双架构检查 | 完整 race 测试、vet、编译通过；前端构建及 9 个管理模型测试通过。嵌入页面最后调整后，两架构再次验证受影响网关/命令包；随后新增嵌套队列重启测试也在两架构通过。 |
| 发布镜像 | 两架构以 UID 10001、只读根目录运行，真实 SNMP、JavaScript、内嵌页面、认证发布、DataWay 目标/私有凭据热更新通过。 |
| WAL 与迁移 | ACK 丢失、SIGKILL、下游响应丢失、相同载荷重试通过。真实 v17→v18 保留 metric/logging/keyevent/object 四条积压的载荷、ID、流和重试状态，四通道恢复投递；v17 实际程序拒绝 v18。 |
| 本机 Chrome | 隔离地址 18123：独立设置被动证书/主动 PSK，保存、核对字段差异、应用、服务重启、重新打开仍正确；逐个复选框的可访问名称正确。未收集开发者控制台日志，未验证移动端。Chrome 所用界面构建与最终资源相同；之后补正的来源报告有双架构结构化回归及最终镜像管理接口验证。 |

本轮 arm64 程序 SHA256：`4ad1ad12c091cc1ed9871cb8817e5101a84f37b3e2106fb2505e74bc8fb61b62`。镜像及 amd64 身份以交付 `manifest.json` 为准。

新增原生捕获目录：

- `test-results/semantics-6.0-20261108-183642/`
- `test-results/semantics-7.0-20261108-183554/`
- `test-results/semantics-7.4-20261108-184051-99774/`

最终真实验收：`matrix-20261108-185921-9145`（TLS 1.3）、`matrix-20261108-185921-9146`（常规）、`matrix-20261108-185921-9147`（双向混合）；`snmp-20261108-185921`、`linux-templates-20261108-185921`、`wal-20261108-185921`。均位于 `test-results/`，四通道迁移及主演示升级结果分别位于 `var/compat-expansion-migration/result.json`、`var/compat-expansion-upgrade/result.json`。

复现入口：

```sh
python3 scripts/zabbix-semantics.py --expansion-only --version 6.0
python3 scripts/zabbix-semantics.py --expansion-only --version 7.0
python3 scripts/zabbix-semantics.py --expansion-only --version 7.4
python3 scripts/agent-matrix.py --semantics
python3 scripts/agent-matrix.py --semantics --directional
python3 scripts/agent-matrix.py --semantics --modes psk --tls13
python3 scripts/snmp-qualification.py
python3 scripts/linux-template-qualification.py
```

## 升级、交付与仍未完成的范围

WAL v18 在首次写入之前原子升级检查点；旧程序不能读取。升级前停止服务，备份完整配置、凭据和 state_dir（包括 outbox）。回退须恢复匹配备份，不能直接用 v17 打开新队列。旧积压保留配置修订，但不会冻结旧版计算二进制；升级后由修正后的实现计算。JavaScript 的字节码/全局变量和差值等临时缓存遵循进程重启重置边界。

主演示 `http://127.0.0.1:18092/console/` 已备份后升级至 v18，重新编译配置后修订 9→10；配置文件、DataWay 目标和既有 item ID 保持，healthz/readyz 均为 200。私有备份 `var/compat-expansion-upgrade/console-demo-before-v18.tar.gz` 为 0600，不随交付包分发。最终来源报告补正后，主演示再次以匹配备份升级到最终程序，配置文件/既有 ID 保持、就绪通过；记录见 `var/compat-expansion-final-upgrade/result.json`。其他历史演示未升级。

源码、Linux arm64/amd64 程序与镜像、配置/systemd 示例、摘要和验证证据位于 `dist/compatibility-expansion/`；未推送远程。DataWay 按用户要求使用可解码真实 Protobuf Points 的模拟服务。

仍未完成：所有模板函数/参数/内置宏及位置组合、长窗口语义；嵌套 LLD 的全部禁用/覆盖/主机原型组合与原生异步时序；全部 JavaScript 辅助对象保护及并发调度语义；全局事件关联和所有 Server 配置对象；完整证书密码套件/吊销拓扑矩阵；真实 Windows/eventlog、24 小时稳定性、物理断电及测量容量。上述缺口不能用“检查时拒绝”替代功能完成，不能宣称任意 Zabbix 导入配置均能正确执行。
