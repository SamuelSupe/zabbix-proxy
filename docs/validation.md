# 验证记录（2026-11-06）

2026-11-18 的 26 项原生对照用例和三版本逐项结果见[原生回归矩阵](native-matrix-20261118.md)。

继承 LLD 三版本对照和主动检查 TCP 基准见 [本轮报告](lld-host-policy-20261109.md)。

主机新增的三类原型及模板解绑后的实例身份、历史和问题对照见 [LLD 原型与身份](lld-lineage-20261109.md)。

最新三版本主机策略、真实 Agent 和大配置负载证据见 [本轮报告](agent-host-policy-20261109.md)。

当前 WAL v25 的继承身份、旧版升级、整理恢复和长测进度见 [本轮验收](wal-retention-20261109.md)。

本轮双架构验证、原生逐样本结果及最终二进制 24 小时进度见 [四项兼容补齐报告](sequence-closure-20261109.md)。

本轮复杂 LLD 过滤、覆盖与依赖项组合修复见 [复杂模板组合对照报告](complex-template-combinations-20261109.md)。WAL 格式仍为 v24；导入默认值按来源版本处理，既有不可变快照不重新解释。

当前 WAL v24 的原型身份、主机改名、手工启停、模板生命周期和持续验证见 [本轮报告](identity-closure-20261109.md)。旧报告中的相应缺口属于当时状态；完整兼容仍未宣称。

当前 WAL v23 的配置变更、原生矩阵、交付验证及剩余范围见 [集中补齐报告](configuration-matrix-20261109.md)。下文较早版本和缺口保留为当时记录。

连续采样预处理、缓存生命周期及当前 WAL v11 见 [本轮报告](preprocessing-state-20261108.md)。

季节基线及当前 WAL v8 见 [本轮基线报告](seasonal-coverage-20261108.md)。

预测函数、事件宏和当前 WAL v7 见 [本轮执行语义报告](execution-coverage-20261108.md)。

后续多值标签、事件名称、采集调度、LLD 主机覆盖及 WAL v6 见
[配置覆盖报告](configuration-coverage-20261107.md)。本文件较早的版本号和缺口清单保留为历史记录。

最新性能和边界修复见 [深度优化报告](deep-optimization-20261107.md)，与历史阶段的测量分开记录。

最新模板执行、WAL v4、三版本原生对照、双架构与运行镜像验证见
[模板补齐报告](template-completion-20261107.md)。下文保留各历史阶段结果。

最新调度、坏数据隔离、停机与历史查询优化及回归见 [稳定性报告](stability-20261107.md)。

新增 SNMP 实现、独立菜单及真实协议对照见 [SNMP 说明](snmp.md)。

2026-11-07 后续 TLS 1.3 PSK、eventlog 和三版本语义扩展见
[扩展报告](compatibility-extension-20261107.md)。当天较早的真实 Agent 深度验证、复现和修复见
[Agent 兼容性报告](agent-compatibility-20261107.md)。本页以下保留早期验收快照，
其“尚未覆盖”范围和版本结果以最新专题报告为准。

配置操作流程的最新结果见 [配置与迁移操作说明](configuration-workflow.md)。本报告主体记录初始 WAL 开发实现的实际结果。最新模板增强、90/90 Agent 回归及存储版本 3 验证见 [模板语义报告](template-semantics.md#本轮验收记录覆盖增强二)；较早优化见 [第一轮优化报告](optimization-round1.md)。它不是完整兼容或生产发布报告。
DataWay 按用户最新要求使用模拟服务，不要求真实工作空间验收。
存储按用户最新要求使用本地 WAL，原 SQLite 方案已被替换。

## OrbStack Linux arm64

| 检查 | 结果 | 验证边界 |
| --- | --- | --- |
| `make test` | 通过 | Go race detector；配置、协议、引擎基础语义、投递、WAL 行为 |
| `make check` | 通过 | `go vet` 静态检查，不作为运行验证 |
| `make build` | 通过 | Linux arm64 可执行文件，依赖原生运行库 |
| 三版本真实 Agent / Agent 2 | 54/54 | 每种版本/Agent/传输组合各 2 个主动项、1 个被动项 |
| WAL 持久边界强杀 | 通过 | 收件、计算、投递确认、检查点完成后 SIGKILL，重启核对 |
| WAL 半条记录 | 通过 | 只恢复完整事务；只截断最后一段末尾的不完整记录 |
| WAL 损坏及缺段 | 通过 | 校验失败、有效载荷缺失、非末段不完整记录拒绝启动 |
| WAL 检查点及回收 | 通过 | 有引用的载荷继续可读，投递/历史到期后无引用旧段被回收 |
| WAL 独占及写失败 | 通过 | 第二个写入器被拒绝，写失败不发布收件/去重/游标 |
| 真实 ENOSPC | 通过 | 独立 2 MiB tmpfs 写满；收件与检查点写失败均保留先前已确认数据 |
| 401/503 发送退避 | 通过 | 暂停故障类别，后续积压不连续请求同一故障端点 |
| 重启与端到端重试 | 通过 | Agent ACK 遗失等效重发、网关强杀、下游断开、DataWay 响应丢失 |

真实 Agent 使用官方镜像的实际版本为 6.0.49、7.0.32、7.4.16，分别验证明文、
OpenSSL PSK 和证书传输。检查项是主动 `system.uptime`、主动 `agent.version`、
被动 `agent.ping`。数值必须以 metric 实际到达 mock，文本必须以 value 事件实际到达；
采集错误或恢复事件不能代替成功样本。所有镜像摘要及容器日志保存在测试目录。

完整基础矩阵：`test-results/matrix-20261106-153711/result.json`。
这次实测发现并修复 Agent 2 6.0 的主动配置 `delay` 字符串类型，以及无压缩帧中非零
保留长度字段兼容问题。通过的是这三个具体补丁版本的基础数据链路，并未覆盖同系列
所有补丁版本、日志轮转、配置刷新和完整语义。

端到端 WAL 恢复：`test-results/wal-20261106-155134/result.json`。
网关在下游不可用时持久化 2 条输入并生成 2 条输出。强杀重启后保留 2 条输出，Agent
以相同 session/value ID 重发未重复入队。mock 对首次 metric 与 keyevent 请求先落盘
再关闭连接；网关重试后最终队列为 0，mock 共收到 4 条记录，每类重试载荷完全相同，
事件 ID 保持稳定。此处有意观察到至少一次投递造成的重复。

## 构建产物与运行镜像

- `dist/linux-arm64/` 和 `dist/linux-amd64/`：两套 Linux 动态链接开发可执行文件。
- amd64 在 OrbStack 的 amd64 执行环境中构建，并通过 `go test -race ./...`；
  宿主机为 Apple Silicon，不能把该结果称为物理 amd64 主机验收。
- `zabbix-proxy:wal-dev`：本地 arm64 运行镜像。`scripts/packaged-smoke.py` 验证
  UID 10001、只读根文件系统、独立可写 WAL 目录、实际收件和 Duktape 子进程计算。
  结果：`test-results/package-20261106-160423/result.json`。
- 镜像 ID：`sha256:8a2d1fbb238052f23fe8319235622f97f3383ee3a37924107323cd12c8385fd1`。
- 产物是 `wal-dev` 开发快照，没有发布到远程仓库或容器注册表。

## 明确保留的未完成项

- 官方 Zabbix Server 的完整预处理、LLD 和 Trigger 语义对照尚未建立。
- 全套模板执行能力尚未实现；具体缺口见 [兼容清单](compatibility.md)。
- Windows Agent / `eventlog[]` 未验证；Linux 测试不替代 Windows。
- 未完成 24 小时持续运行、吞吐/内存/磁盘增长容量报告。
- 检查点任意指令点崩溃、宿主机断电、硬件损坏及恢复迁移等完整故障矩阵尚未完成。
- amd64 生产运行镜像、正式双架构发布及远程容器分发未完成。

相关实现与操作限制见 [WAL 存储说明](storage.md)。

2026-11-08 后续增强见 [兼容扩展报告](compatibility-expansion-20261108.md)：SNMP 接口故障/恢复、Agent 双向 TLS 与 CRL、模板来源 ID 宏优先级、JavaScript 复用及 7.4 嵌套发现。主机编辑器将“连接到 Agent”与“允许 Agent 连接”分开；旧 transport 仍兼容。API 同步补齐模板 ID 与主机 TLS 标志；PSK 密钥及不可读的身份仍需本地配置。更早的缺口/版本号是历史记录，以本轮明确验证范围为准。
