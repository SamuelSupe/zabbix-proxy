# 原生 Zabbix 三版本对照回归

本轮针对运行时修复后尚未执行的 26 项 Go 对照用例。计数按包名和顶层用例名区分，其中 `engine/TestNativeExpansionComparison` 和 `store/TestNativeExpansionComparison` 分别验证表达式、发现与存储行为。

采用仓库固定摘要的 Zabbix Server 和 Web 镜像，运行版本分别由真实 API 返回为 6.0.49、7.0.32、7.4.16。各轮采集使用独立 PostgreSQL 数据库、网络和原生配置。比较输入来自实际采集的导出、历史、问题、事件和预处理返回值。SNMP 比较使用 Net-SNMP，API 配置快照测试直接连接所在版本的 Web API。执行环境为 OrbStack Linux/arm64。

## 逐项结果

三个版本各通过 26 项，合计 **78/78，失败 0，跳过 0**。在线 API 以实际请求及快照结果核验，其他用例以最终回放的 Go 顶层用例和所在包均通过为准。

| 包及顶层用例 | 6.0.49 | 7.0.32 | 7.4.16 |
|---|---|---|---|
| `config/TestNativeAPIConfigurationSnapshot` | 通过 | 通过 | 通过 |
| `engine/TestNativeBaselineComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeComplexCombinationsComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeConfigurationMatrixComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeEventConfigurationComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeEventEdgesComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeEventLLDComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeEventMacrosComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeExpansionComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeFunctionContractsComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeHistoryComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeHostGraphComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeHostMutationsComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeHostPrototypeComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeIdentityClosureComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeInventoryComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativePredictionComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativePreprocessingComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeSNMPComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeSTLComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeSequenceClosureComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeStatefulPreprocessingComparison` | 通过 | 通过 | 通过 |
| `engine/TestNativeTriggerLifecycleComparison` | 通过 | 通过 | 通过 |
| `gateway/TestNativeSNMPTrapComparison` | 通过 | 通过 | 通过 |
| `store/TestNativeExpansionComparison` | 通过 | 通过 | 通过 |
| `store/TestNativePassiveAvailabilityComparison` | 通过 | 通过 | 通过 |

| 原生输入规模 | 6.0.49 | 7.0.32 | 7.4.16 |
|---|---:|---:|---:|
| 基础预处理向量 | 72 | 82 | 82 |
| 扩展历史函数向量 | 46 | 50 | 51 |
| SNMP 检查项 | 5 | 7 | 7 |
| 连续样本和配置变更阶段 | 71 | 74 | 81 |

## 差异与修复

| 暴露差异的用例 | 原因 | 修复和验证方式 |
|---|---|---|
| 6.0.49 有状态预处理 | 移除差值步骤再恢复时，主动检查的配置标记已更新，预处理进程仍可能使用上一版规则。一次原始采集得到 `[10,120,130]`，其中后两条是未经差值处理的输入。 | 在一次 API 更新中发布待测规则和独立乘数探针。探针走通原生预处理且结果等于本次代数后，才向待测项送值。6.0 的连续修改跨秒发布。重新采集得到 `[10,10]`，网关逐条相符。原生预处理管理器有独立的配置缓存及按时间戳更新的历史状态。[Zabbix 6.0 实现](https://raw.githubusercontent.com/zabbix/zabbix/release/6.0/src/zabbix_server/preprocessor/preproc_manager.c) |
| 7.4.16 回退事件名中的 `{TIME}` | 一条恢复事件的采样时间是 05:32:51 UTC，原生生成事件名时是 05:32:52 UTC。旧回放器在这种 7.4 标题上使用了采样时间。 | 旧捕获可用标题中的原生时钟恢复回放时间。新的 7.4 回退标题同时捕获 `{TIMESTAMP}`，采样主动回溯 30 秒，以检验两个时间的区别。原始失败捕获和新捕获都比较完整事件标题。 |
| 7.0.32 预测函数 | 计算项在种子历史可读前已经执行，脚本把这次空历史计算的 `-1` 和后来写全的历史放进了同一份输入。 | 先禁用计算项，逐条核对所有源样本在原生历史中已可读，再启用并读取计算值。保留空历史、拟合失败、无未来交点等合法边界结果。 |
| 6.0.49、7.0.32 身份和模板变更 | 采集脚本把第一次查询的 `lastvalue=0` 写入阶段结果，却用第二次查询到的新值判断就绪，分别涉及发现项 `extra[a]` 和模板项 `template.value`。 | 就绪校验直接检查写入捕获的同一批 API 数据，保留配置重启、原生 ID、值、事件和开放问题断言。 |

扩展采集还修复了 API 会话令牌被留在结果目录的问题。临时令牌文件在在线读取配置后自动删除。三个版本均重新采集，分别通过了 `engine` 和 `store` 的扩展对照，采集结束后均确认目录内无令牌文件。

## 复测方式

完整采集由 `scripts/zabbix-semantics.py --version 6.0` 启动，其他两个版本分别使用 `--version 7.0` 和 `--version 7.4`。附加组使用 `--configuration-matrix-only`、`--sequence-closure-only`、`--event-edges-only`、`--host-mutations-only`、`--expansion-only`、`--host-graph-only`、`--complex-combinations-only`、`--inventory-only`、`--identity-closure-only`、`--event-lld-only`、`--availability-only` 和 `--function-contracts-only`。有状态预处理另按 `--stateful-only` 独立采集复测。

对同一版本独立回放时，在上述命令末尾加 `--replay-comparison <捕获目录>`。在线 API 快照测试在原生实例存活时执行，后续回放消费其输出。默认序列按原生版本能力运行，6.0.49 默认不运行已有记录的纳秒速率探针，嵌套发现序列在 7.4 执行。

Linux 编译与 `go vet ./...` 通过。基础竞态回归通过 261 项，跳过 27 项条件测试。其中 26 项原生对照已在上表逐项核验，另 1 项是上一轮单独通过的大检查点测试。远程服务器 SSH 握手超时，本轮使用本地 OrbStack 的隔离实例。
