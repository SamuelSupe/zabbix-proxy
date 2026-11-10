# 继承原型的主机级策略与配置刷新

API 同步读取继承的检查项、Trigger 和主机原型在所选主机上的实际策略。检查项的启停、是否发现、周期、历史和趋势保留期限及标签用于生成实例。Trigger 支持主机级启停、是否发现、严重程度、事件名称、事件模式、标签和依赖。主机原型同步启停及是否发现。本地显式覆盖按配置优先级生效。[Zabbix 原型接口](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/triggerprototype/get)

启停作为新实例的初始状态，重新发现保留已有实例的状态。失联禁用、恢复及删除的后续验证见 [LLD 状态与回收](lld-status-refresh-20261109.md)。

发布配置时，对已验证为同一声明的 Trigger 原型保留已记录的原生 ID。已知原生 ID 的同名替换会移除旧实例和旧 Trigger 的运行状态，后续发现使用新身份。之前从未记录原生 ID 的旧快照，应先在原配置上同步一次，再执行解绑或重建。[原生解绑语义](https://www.zabbix.com/documentation/7.4/en/manual/config/templates/linking)

上轮首次失败的记录来自旧 7.4.16 快照，原先误记为 7.0.32。旧 7.4 样本的继承 Trigger 原型仅有模板 UUID，解绑后只剩主机级原生 ID，现有快照无法判断两者是否同一个对象。仅在旧样本首个快照补入缺失的原生 ID 后，原样回放七个解绑阶段全部通过。回归测试还覆盖同一声明再次发布和连续同名替换。

## 配置刷新开销

保留发现主机时按索引定位所属主机，追加一台主机只更新该主机的索引项。OrbStack Linux arm64 上保留 1,000 台既有发现主机，基准各运行五次，表中为中位数。

| 指标 | 修改前 | 修改后 |
| --- | ---: | ---: |
| 主机保留计算 | 48.37 ms | 3.84 ms |
| 分配内存 | 49.08 MB | 5.17 MB |
| 分配次数 | 18,913 | 3,063 |

```sh
docker run --rm -v "$PWD:/src" -v "$HOME/go/pkg/mod:/go/pkg/mod" \
  -v zabbix-proxy-go-build:/root/.cache/go-build zabbix-proxy-dev \
  go test ./internal/config -run '^$' -bench '^BenchmarkProjectDiscoveredHosts$' -benchtime=600ms -count=5
```

基准涵盖配置发布中保留发现主机的步骤。它的测量范围包括发现主机索引、原型匹配和已发现对象追加。

## 原生对照

原生场景在真实 Zabbix 上更新继承原型，用相同 Agent 上报重放。比较发现的检查项及主机启停、禁用发现、历史及趋势保留期、标签、依赖和多问题恢复序列。

Zabbix 6.0.49、7.0.32 和 7.4.16 的新增场景均通过。在本轮原生场景之外，另回放此前的 33 个根 LLD 阶段和本轮的七个 7.4 嵌套 LLD 阶段。Linux amd64 和 arm64 全仓竞态测试、vet、构建和示例配置检查通过。构建与日志在 `dist/lld-prototype-policy`。

Windows 实机、全量模板组合和 24 小时持续运行仍待验收。

```sh
ZABBIX_SEQUENCE_CASES=lld-prototype-policy python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.4
```
