# 运行时问题修复与回归

基线为 `f0cc468`。下列用例在 Linux 上运行，覆盖 8 项 P1 和 9 项 P2。用例名可直接用于 `go test -run`。

## P1

| 编号 | 修复及回归场景 | 核验结果 |
|---|---|---|
| 1 | 小时时区偏移不是整数时，按触发器所属主机的本地日历窗口选取完整 UTC 趋势小时。运行 `TestFractionalTimezoneTimerRecovery` 并用新旧可执行文件接力打开同一 WAL。 | 旧进程在定时输入处退出。修复版两次重启均就绪，跨过下一轮定时计算，收件、发件和失败队列均为 0。Kolkata 的测试日选中 23 个完整小时。 |
| 2 | 同一主项驱动多个低级发现规则时，按顺序验证并在一个事务中合并结果。`TestSiblingDependentDiscovery`、`TestLLDCollisionsIsolateDependentChainsAndRetainHistory`。 | 一条输入生成两个规则各自的检查项，配置修订只增加一次。既有冲突隔离及历史保留用例通过。 |
| 3 | Trap 文件接收器重启时按 WAL 的设备号、inode、偏移续读已轮转文件。`TestTrapArchiveRecoveredAfterRestart`、`TestTrapFileDrainsRenamedHandleAndSkipsIncompleteTail`。 | 停机期间连续轮转两次，重开后核对四条记录的内容、顺序和条数。活动文件暂缺时仍可读完已打开的旧文件。 |
| 4 | `diff`、`change` 在指定窗口内不足两条历史时返回 Unknown。`TestChangeWithInsufficientHistory`。 | 两个函数首条均不报问题，第二个不同的值均正确触发告警。 |
| 5 | calculated、internal 和 HOST 对象根据空闲槽位分批入队，将调度标记和相应任务一并提交。`TestCalculatedCapacityMakesProgress`、`TestHostObjectScheduleFitsPartialCapacity`。 | 三个计算项共享两个槽位、三台主机共享一个槽位时，旧版两种场景都在首次调度报满。修复后两种场景都轮到全部任务。 |
| 6 | SNMP 合并轮询的提交批量受 `max_pending` 约束。`TestPollBatchFitsQueue`。 | 三个 OID、两个槽位、一个 worker 和不可达设备。旧版持续重试达 8 秒仍无入队；修复后同一用例约 0.55 秒通过，WAL 中可读到 unsupported 样本。 |
| 7 | 开放问题查询按触发器一次解码，释放存储锁后生成和排序结果。`TestProblemsUsesFrozenNamesAndLegacySingleFault`。 | 保留事件发生时的标题、旧式单条 Fault、默认名称和排序。性能对照另核对全部 2,000 条结果。 |
| 8 | Trap 文件遇到超长记录或损坏前缀时记录告警，继续寻找记录头。文件 I/O 临时错误由接收器独立重试。`TestTrapReaderResumesAtNextHeader` 及双进程投递测试。 | 用无效文件启动实际网关，再换成包含损坏前缀、140,000 字节坏记录和正常记录的文件，帧限为 1 KiB。网关保持就绪，mock DataWay 仅收到末尾一条日志，最终历史为 1，队列均为 0。 |

## P2

| 编号 | 修复及回归场景 | 核验结果 |
|---|---|---|
| 9 | 主节点复制维护标记，备节点整理自己的稀疏 WAL 段并发布检查点。`TestStandbyCompactsSparseWAL`、`TestSynchronousWALRecoversLostReplicaReplyAndPromotesColdSeed`。 | 主备都释放了原有大段，备节点仅用自己的目录重开后可以读取保留的样本。丢失复制响应、冷拷贝及提升用例通过。 |
| 10 | `nodata` 在时间索引上判断窗口内是否存在样本，并计入计算批次内的暂存样本。`TestNodataWithDenseHistory`。 | 两天窗口中有 100,001 条历史时返回 0。旧版在同一数据上返回 Unknown。 |
| 11 | CSV 转 JSON 使用分隔符、引号和表头标志。`TestHeaderlessCSVWithCustomQuotes`。 | 无表头输入保留第一行，列名从 1 起，自定义引号中的逗号和成对引号还原正确。 |
| 12 | 逻辑运算前按数值语义解释数值文本。`TestNegationOfNumericText`。 | 对 `not last(//running)`，文本 `"1"` 不报警，文本 `"0"` 报警，后续非数值文本不会错误关闭该告警。 |
| 13 | DataWay 按 JSON 对象内容识别成功响应。`TestDatawayContractAndAcknowledgements`。 | 带空白或换行的空对象成功；`null`、未知对象、错误码和非成功 HTTP 状态仍报错。 |
| 14 | 计算计划为检查项建立触发器反向索引，保留拓扑顺序及定时选择。`TestTriggerDependencyWaitsForFreshDependentSamples`、`TestTriggerUnknownPreservesProblemAndReleasesDependencies`、`TestTrendOnlyTriggerWaitsForCalendarBoundary`。 | 跨级依赖等待新数据、Unknown 与恢复事件、跨日定时评估的行为均通过。对照另测 10,000 个无关触发器的单样本耗时。 |
| 15 | 独立的被动接口可用性更新保留无关的在途计算批次。`TestPassiveObservationPreservesUnrelatedBatch`、`TestPassiveAvailabilityTransitionsPersistAndPinScheduledValues`。 | 一次接口观测插入 32 条计算和提交之间，批次一次提交，历史 32 条，收件积压为 0。 |
| 16 | 检查点封段后在锁外编码、同步和回收；覆盖旧历史前按需复制。`TestCheckpointReplaysConcurrentLateSamplesAndPrune`、`TestDiskFullCheckpointKeepsPreviousIndexAndSegments`、`TestCheckpointLargerThanTransactionLimitRecoversLiveQueues`。 | 并发乱序写入和裁剪后，重开 WAL 恢复了全部应保留的值及顺序。磁盘写满时保留上一次检查点。超过 256 MiB 的检查点也能恢复活动队列。 |
| 17 | 单机监听器按配置快照缓存 PSK 目录，原生握手按身份取一把密钥，每次 Agent 请求仍校验目标主机当前密钥。`TestStandaloneTLSDirectoryRefreshesFilesAndSnapshots`、`TestStandaloneBadPSKDoesNotBlockOtherHosts`。 | 正常主机通过实际握手并取得主动检查；损坏密钥的主机被拒绝。握手后、发请求前轮换密钥，旧连接的请求同样被拒绝。另验证刷新和删除身份。 |

## 性能对照方法

两个版本使用同一 OrbStack Linux/arm64 容器、Go 1.26.7、相同依赖、2 CPU、5 GiB 内存、`GOMAXPROCS=2` 和容器本地临时盘。分别从空 WAL 写入同样的数据，沿用项目的 fsync 与同步主备确认。运行三轮，每轮两版依次执行，第二轮交换顺序。表中取三轮中位数。

每轮开放问题查询返回并核对 2,000 条。触发器计时预热后处理同一输入 200 次。密集历史计时运行 5 次。混合计算从已入队的 32 条开始，直至收件清空并核对历史条数。检查点测试写入 1,000 个检查项各 1,000 条历史，在维护开始持锁时并发提交一笔真实 Agent 收件，每轮取 3 次平均。TLS 测试建立 3,000 个独立 PSK 文件，预热一次，随后测量 40 次本机 TCP 加 OpenSSL 双端握手。备节点磁盘数字只统计主 WAL 段文件，测试保留一条小历史，执行三轮维护。

| 同一负载下的指标 | 修复前 | 修复后 |
|---|---:|---:|
| 2,000 个开放问题，完整列表 | 1.587 s | 1.334 ms |
| 10,000 个无关触发器，处理单个输入 | 1.280 ms | 1.807 µs |
| 100,001 条历史，单次 `nodata` | 61.827 ms，Unknown | 2.050 µs，返回 0 |
| 32 条收件及一次被动观测，计算到清空 | 8.171 ms，2 次尝试 | 4.582 ms，1 次尝试 |
| 100 万条历史，显式检查点期间的持久化收件确认 | 311.422 ms | 1.667 ms |
| 同一次显式检查点的总用时 | 311.490 ms | 327.083 ms |
| 100 万条历史，周期维护期间的持久化收件确认 | 285.545 ms | 16.592 ms |
| 同一次周期维护的总用时 | 285.574 ms | 304.285 ms |
| 3,000 个独立 PSK，完整 TLS 握手 | 13.108 ms | 0.392 ms |
| 回收后备节点 WAL 段大小 | 2,099,538 B | 278 B |
| 相同场景主节点 WAL 段大小 | 259 B | 278 B |

前台确认延迟降幅主要来自缩短持锁时间。显式检查点和周期维护的总用时分别增加约 5.0% 和 6.6%。收件耗时止于 WAL 确认，DataWay 投递与生产端到端吞吐需另行测量。

## 验证范围

`go vet ./...`、Linux 网关编译和 `go test -race -count=1 ./...` 通过。按顶层用例计，竞态测试通过 261 项，跳过 27 项。其中 256 MiB 格式边界用例另开进程运行并通过，另外 26 项需要原生 Zabbix 对照数据或环境。磁盘写满用例在 2 MiB tmpfs 上实际运行。前端模型测试通过 9 项。Trap 文件接收、模拟 DataWay 入账及恢复使用独立进程验证。此次未连接生产 DataWay，也未执行跨物理主机的切换和长时间满载测试。

随后已对这 26 项补跑三个原生版本，78 项组合全部通过。逐项结果和对照工具修复见[原生三版本回归报告](native-matrix-20261118.md)。

## v1.0.1 发布包复测

在 OrbStack Linux/arm64 上使用原版发布二进制演练升级和回退。v1.0.0 产生 64 个检查项的 10,240 条历史和同等数量的待投递数据。冷备后分别启动 v1.0.1 和从备份恢复的 v1.0.0。两条路径逐条核对检查项、秒、纳秒和值，各收到 10,240 条匹配收据，发件和失败队列均归零。升级后重发 Agent 批次保持历史和积压计数。v1.0.1 可重开含打包历史的检查点，v1.0.0 会拒绝该格式，回退需要旧格式备份。

复测发现两处运行时回归，分别为[嵌套 LLD 过滤条件误用父宏上下文](correlation-edges-20261108.md)和[首次启用 Server 同步后后台轮询未启动](zabbix-server-sync.md)。修复后，对照新采集的原生 Zabbix 7.4.16 三级发现，并在原版 v1.0.1 留下的 WAL 上确认下一次发现纠正了实例。Server 同步使用官方 Server、Web 与 PostgreSQL 验证自动暂存、显式发布、中断保留和恢复。

发布包的 5 分钟稳定性测试确认接收 143,838 个值。模拟 DataWay 中断 60 秒期间观察到 23,213 条积压，恢复后队列清空。四域带载切换逐条核对 43,992 条已确认样本，缺失 0 条，下游观察到 284 条重复收据，符合至少一次投递语义。

## v1.0.3 发布前端到端验证

在 OrbStack Linux 上用 v1.0.2 生成 64 个检查项的 10,240 条历史和等量待投递写入，分别升级到候选版和从冷备回退。两条路径都逐条核对检查项、秒、纳秒和值，各收到 10,240 条匹配收据，发件和失败队列清零。候选版通过打包历史检查点重启，v1.0.2 也能打开该检查点。

对照三个原生版本的 42 组已有样本，并以新采集的 Zabbix 7.4.16 数据复核事件关联和多层发现。三版官方 Zabbix Server 同步、Agent TLS、Net-SNMP、模板迁移和 HA 切换均使用真实容器。四域切换逐条核对 30,648 条已确认样本，缺失 0 条，模拟接收端观察到 284 条重复收据。

SNMP 回归脚本记录实际报告接口掉线的检查项，复测匹配同一检查项的恢复事件，并独立验证设备恢复后继续采集 uptime。24 MiB 文本在 JSON 转义后使 WAL 写入达到 144 MiB。该测试的等待上限调至 90 秒以适应竞态模式的 I/O 开销，仍校验收件耗尽、历史仅存一条和基线大小上限。

## v1.1.0 发布前验证

2026-12-14 在本地 OrbStack Linux 环境验证 PR #1 及后续修复。测试使用隔离的实例、临时状态目录和模拟 DataWay。真实接收端包括 Zabbix Server 和 Prometheus，未在生产观测云工作空间查询。

| 范围 | 结果 |
| --- | --- |
| HTTP Stream 与转发 | Zabbix 7.4.16 Connector 发送数值后，在 Prometheus 2.53.3 查询到相同值，并核对了模拟 DataWay 收件。另一条带 key 的样本同时写到三个目标，Zabbix 历史值、秒和纳秒一致。关闭全部目标后返回 503 和 `Retry-After: 1`。 |
| 故障边界 | 回归覆盖 Remote Write 重启后保持重试顺序、监听地址占用时拒绝保存、拒绝无效转发端口，以及发现 gzip 尾部截断时保留上次模板快照。 |
| 代码与界面 | `go vet`、模块校验和竞态检查通过。常规竞态套件通过 603 个顶层测试，34 个依赖外部环境的测试另行验证。前端通过 12 项测试。Chrome 验证三语导航、监听冲突和保存重启、模板搜索预览及转发目标持久化。 |
| 兼容性 | Zabbix 6.0、7.0、7.4 的 Agent 和 Agent 2 实测得到预期的 90/90 个结果。按三个版本回放 42 组原生对照数据，另跑官方 7.4.16 间隔、基线和 STL 样例。实测 MySQL、PostgreSQL、通用 SNMP、Cisco 模板以及 SNMP v2c/v3。 |
| 持久化 | 运行 256 MiB 检查点和两项有容量限制的 tmpfs 写满恢复测试。从 v1.0.3 冷备升级及还原后分别核对 10,240 条记录，两个方向均无缺失或额外收件。回退须使用原始冷备。 |
| 中断恢复 | 5 分钟稳定性测试包含下游中断 60 秒，共确认 150,912 个值，积压峰值 30,376，最终清空。独立的四域故障切换测试核对 54,832 个已确认样本，无缺失，下游存在 288 条重复收件。交付语义为至少一次。 |

测试结果仅适用于上述负载和单机容器环境。生产容量评估还需考虑实际网络、磁盘、目标数量及积压时间。

## v1.2.0 发布前验证（Go 1.27.5 与审计加固）

在 `v1.1.0` 基线（`2950ff5`）之上整合 Active Agent 试运行双写（`zabbix_forward`）、49 项安全与稳定性审计修复，并将 Go 工具链与容器构建镜像升级至 **Go 1.27.5**（`golang:1.27.5-bookworm`），全部保留 `v1.1.0` 的 HTTP Stream、Prometheus Remote Write、Zabbix Sender、仪表板、Proxy 运维、资源表单、离线模板目录及三语界面与文档。所有构建与测试均在 OrbStack Linux 环境中执行。

| 范围 | 修复与核验摘要 |
| --- | --- |
| Go 1.27.5 兼容 | 适配 Go 1.27 `encoding/json` 对非法 UTF-8 字节输出 3 字节 `U+FFFD`（原 6 字节 `\ufffd`）的字节估算变化（`internal/store/history_compaction.go`、`internal/engine/json_size.go`、`internal/native/xml.go`），确保 WAL/JSON 大小预算与实际序列化字节数完全一致。 |
| 试运行双写（`zabbix_forward`） | 新增独立有界异步转发器（按主机保序、`max_queue` + `32 MiB` 全局字节上限、`4 MiB` 单批上限、10 分钟空闲队列回收、最多 4 次指数退避重试、Zabbix 6.0 心跳降级、TLS 主机名/SNI 与 Subject/Issuer 校验、`console.probe_urls` 探测白名单、`zabbix_proxy_forward_*` 指标及控制台配置与差异预览）。 |
| 安全与运行时加固（49 项） | 覆盖 `store`/`config`/`assessment`（宏延迟展开、预览脱敏与 Secret 收集、类别索引校验）、`engine`/`native`/`snmp`（零值语义、触发器严重度边界、C/JS/XML 资源限制与回归）、`gateway`/`cmd`/`dataway`（Linux `SO_PEERCRED` 控制套接字对端身份校验、控制台草稿敏感字段 `<redacted>` 脱敏与占位还原、注销即时吊销会话、登录按 IP 10 次限速返回 429、`X-Frame-Options: DENY` 与 `object-src 'none'` CSP、Prometheus 传输错误 Token 脱敏、生产镜像移除 `mock-dataway` 并移除 `ping` suid/filecaps）与 `web`/`webui`（异步请求竞态保护、401 统一会话清理、`<redacted>` 防误写、三语 896 键 100% 一致、嵌入式目录列举拦截）。 |
| 验证范围 | 在 OrbStack Linux（Go `1.27.5` `linux/arm64`）运行全量 `go mod tidy`、`go vet ./...`、`go build -trimpath`、`go test -race -count=1 ./...`（646 项通过、0 项失败、34 项依赖外部环境的用例跳过，0 竞态、0 C 编译器告警）、前端 `npm test`（20/20）与 `npm run build`、以及三语文档站 `astro build` 与 `check-site.py`（51 页全量链接与搜索索引校验）。多架构发布包（`linux/arm64`、`linux/amd64`）由发布打包步骤（`make release VERSION=v1.2.0`）构建与校验。 |
