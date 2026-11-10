# 故障修复与性能优化（2026-11-07）

本轮聚焦采集调度、下游坏数据隔离、停机以及最新历史值读取。继续使用单节点本地 WAL，不改变持久化格式、提交/ACK 边界或前端操作流程。

## 可复现的问题与修复

| 问题 | 旧行为与复现 | 修复后行为 |
| --- | --- | --- |
| 被动轮询顺序不公平 | 单 worker 中，前面的慢检查项完成时已再次到期，会排在从未获得 worker 的项之前；回归观察到 `slow → slow` | Agent/SNMP 到期任务按应执行时间稳定排序，从未采集的任务优先；保持有界 worker、SNMP 合并及同项不重叠 |
| 坏数据连带隔离 | 3 条输出含 1 条坏数据，DataWay 返回 400/422 时，正常 2 条也被整批放入失败队列 | 400/413/422 的多条批次逐步缩小，再隔离单条被拒数据；测试中正常 2 条送达，仅 1 条隔离。失败问题对其恢复事件的阻塞契约保留 |
| 空闲连接拖延停机 | 已进入协议读取的 Agent TCP 连接不随服务 context 取消，只能等待原有 10s 连接截止时间；1s 取消回归失败 | 取消服务时关闭入站 TCP，解除 TLS 检测/协议读取等待；现有绝对超时仍保留 |
| 最新历史值查询大量分配 | `limit=1` 仍复制、排序全部匹配历史引用，在 Store 锁内产生大对象 | 扫描历史时只保留最佳引用，避免整段复制排序；窗口、纳秒以及相同时间按 WAL 到达顺序取值不变 |

坏数据拆分会增加拒绝批次的请求次数，正常成功批次不变。400/422 若由整体格式问题导致，最后可能逐条隔离；可用失败队列检查并重放。401/403 继续暂停保留，429/5xx 继续退避，未改变至少一次投递承诺。

最新值优化仍是 O(N) 引用扫描，未引入额外常驻历史索引或 WAL 格式迁移。其他窗口/多值查询沿用既有路径。

## 性能测量

OrbStack Linux arm64，同一宿主机、相同基准、每组 5 次、`-benchtime=200ms`，取中位数。预置 1,000 或 100,000 条历史，每条 WAL 计算记录包含 100 个样本；查询中间时间窗口的最新一个值，包含真实 WAL 记录读取与解码。

| 历史条数 | 修复前耗时 | 修复后耗时 | 加速 | 修复前 B/op | 修复后 B/op | 分配字节下降 |
| --- | --- | --- | --- | --- | --- | --- |
| 1,000 | 107.747 μs | 57.367 μs | 1.88× | 92,870 | 27,751 | 70.12% |
| 100,000 | 2.278071 ms | 0.272586 ms | 8.36× | 15,945,976 | 27,726 | 99.83% |

这是单个查询路径的微基准，不代表网关端到端吞吐或容量。原始结果与中位数汇总：`test-results/stability-20261107-190602/history-{before,after}.log`、`benchmark.json`。

```sh
# 在已构建的开发镜像中运行
make test
make check
docker run --rm -v "$PWD:/src" -v "$HOME/go/pkg/mod:/go/pkg/mod" \
  -v zabbix-proxy-go-build:/root/.cache/go-build zabbix-proxy-dev \
  go test ./internal/store -run '^$' -bench '^BenchmarkLatestHistory$' -benchmem -benchtime=200ms -count=5
```

## 回归保护

- `TestPassiveSchedulingDoesNotStarveUnpolledItems`：真实 TCP Agent 应答、单 worker、慢项再次到期；先证明未采集项得到下一个 worker。
- `TestIdleAgentConnectionStopsOnCancellation`：确认连接处理已进入等待，再取消 context，要求及时结束。
- `TestPoisonedBatchIsolatesOnlyRejectedPoint`：真实 HTTP/gzip 接收，400/413/422 分别验证正常输出送达、仅坏输出进入失败队列。
- `TestLatestHistoryRespectsWindowAndArrivalOrderAcrossRecovery`：乱序、纳秒、同一事务和跨事务同时间样本、窗口边界、检查点与重启。

新加的前三个场景均先在旧实现复现失败（413 原有行为通过），修复后通过；调度、停机和坏数据回归以 race detector 连续重复 10 次通过。未增加仅核对文案或代码形状的测试。

## 验证范围

结果和产物记录见本报告后续验收表。测试使用 OrbStack；amd64 为跨架构仿真。DataWay 按用户要求使用模拟服务。
未执行 24 小时持续容量验收或物理 amd64 验收；本轮的 Agent、SNMP 和固定语义回归不代表完整模板兼容已经完成。


| 实际验证 | 结果与证据 |
| --- | --- |
| Go 全量 race / vet / 构建 | arm64、amd64 通过；新故障回归连续 10 次通过；日志在本轮 stability 目录 |
| 三版本 Agent / Agent 2 | 90/90 观察点通过，主动/被动、明文/证书/PSK、依赖及计算输出；`matrix-20261107-190444-35197` |
| TLS 1.3 PSK | 六组 Agent/Agent 2 的真实协商证据通过；Agent 2 6.0 使用其默认 ChaCha20，其余指定 AES128；约束保存在矩阵结果 |
| WAL 故障恢复 | 强杀、Agent ACK 丢失重发、下游故障及响应丢失；最终待发送为 0，重试载荷稳定；`wal-20261107-190444` |
| 真实 Net-SNMP | 标量、walk、LLD、Trap、可用性、采集错误/恢复、v3 凭据和热更新、重启通过；`snmp-20261107-190444` |
| 官方 7.4.16 语义对照 | 40 预处理向量、16 扩展历史向量、计算项/LLD/Trigger 生命周期、7 个 SNMP 项与 Trap 通过；`semantics-7.4-20261107-190601` |
| 非 root 运行镜像 | 两种架构均通过 UID 10001、只读根、实际 SNMP 和控制台鉴权/配置应用；package-20261107-190822-37651（arm64）、package-20261107-190822-37650（amd64） |
| 现有演示更新 | 主控制台 v5、Server 同步演示 v9、SNMP 演示 v6；源文件摘要和 DataWay 目标保留，readyz 正常；`runtime-updates.json` |

Linux 构建、镜像及各集成环境使用 OrbStack。源码、两种架构二进制/镜像、验证副本及 SHA256SUMS 位于 `dist/stability/`；只在本机交付，未推送远程。

演示 SNMP 实例更新后还核对了接收文件增长及最新 uptime、walk、依赖项、LLD 实例和可用性样本，确认恢复实际投递；该证据不只依赖 readyz。
