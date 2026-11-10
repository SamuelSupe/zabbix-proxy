# LLD 重新发现、启停与回收

原型的启停只决定新建检查项、Trigger 和主机的初始状态。已有实例重新发现时会更新周期、严重度等配置，并保留实例本身的启停、ID、历史和问题。因失联被 LLD 自动禁用的实例在重新发现时恢复。手动禁用或按原型禁用创建的实例保持原状态。原生状态以运行时实例为准，原型仍由同步配置管理。[Zabbix 7.4 发现生命周期实现](https://github.com/zabbix/zabbix/blob/7.4.16/src/zabbix_server/lld/lld_common.c)

7.x 的失联到期删除保护手动禁用或创建时禁用的实例。仍启用的实例和因失联自动禁用的实例可按规则删除。检查项过期删除时，关联的依赖项和同一主机上引用它的发现 Trigger 一起清理。被删除的发现主机和其后代在同一个提交中回收。6.0 使用原生的到期删除规则。[Zabbix 7.0 生命周期实现](https://github.com/zabbix/zabbix/blob/7.0.32/src/zabbix_server/lld/lld_common.c)

校验嵌套主机原型时使用独立的检查项定义副本。此前校验会改写已发布的模板目录，造成计算结果的规则定义和 WAL 中的定义不同，发现结果因此无法提交。回归测试从父规则采样，验证子主机及孙主机可正常发现，并在父实例删除时原子清理。

## 原生对照

在 OrbStack 中，Zabbix 6.0.49、7.0.32 和 7.4.16 各通过七个原生阶段。使用相同的 Agent 上报序列核对生成对象 ID、启停状态、周期、严重度、历史值和问题恢复关联。阶段包含发布原型变更、复用旧实例、新建不同初始状态的实例、手动禁用、失联、重开 WAL、重新发现和立即删除。

```sh
ZABBIX_SEQUENCE_CASES=lld-status-refresh python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.4
```

Linux amd64 和 arm64 的全仓竞态测试、vet、构建和示例配置检查均通过。原生状态对照在双架构上回放，并额外回放三版本的既有主机图与配置矩阵。日志和校验和在 `dist/lld-status-refresh`。

## 重新发现的开销

匹配前仅复制当前规则的既有发现主机，并在此集合中记录已匹配的实例。最后仍使用完整主机集合处理命名冲突和重命名。Linux arm64 的微基准重新发现 70 台主机，场景另有 1,200 台与规则无关的主机。

同一环境分别运行五次，表中为中位数。

| 指标 | 修改前 | 修改后 |
| --- | ---: | ---: |
| 重新发现计算 | 63.51 ms | 4.90 ms |
| 分配内存 | 58.44 MB | 2.27 MB |

```sh
docker run --rm -v "$PWD:/src" -v "$HOME/go/pkg/mod:/go/pkg/mod" \
  -v zabbix-proxy-go-build:/root/.cache/go-build zabbix-proxy-dev \
  go test ./internal/engine -run '^$' -bench '^BenchmarkRediscoverHostsWithUnrelatedHosts$' -benchtime=500ms -count=5
```

基准衡量发现结果计算。网络、WAL 提交和 DataWay 投递在测量范围之外。此报告的失联对照覆盖即时禁用和立即删除。延迟计时的后续对照见 [LLD 失联期限](lld-deadlines-20261109.md)。Windows 实机、全量模板组合和 24 小时长测仍待验收。
