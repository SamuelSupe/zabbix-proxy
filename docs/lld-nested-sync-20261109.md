# Zabbix 7.4 嵌套 LLD 同步与实例保留

API 同步按父规则重建嵌套发现树。读取主机实际生效的启停状态、发现状态、过滤器和保留策略，并补齐主机新增的嵌套规则、检查项、Trigger、主机原型和覆盖规则引用的模板。批量查询只读取原型定义，生成的实例由网关按收到的数据维护。本地显式字段仍优先。[原型读取契约](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/discoveryruleprototype/get)

网关按原生 ID 关联已有发现实例。保留式解绑和重新关联继续使用原有 ID、历史和问题。发布配置时会清理被删除原型的子树，保留同一父规则下仍然存在的对象。同名规则清除重建后使用新身份，即使两次操作发生在同步之间。旧版本升级后先在现有配置上成功同步一次，让网关记录新增的原生 ID，再操作解绑或重建。

## 原生对照

OrbStack 中的 Zabbix 7.4.16 通过真实 API 配置三个发现层级。用相同的 Agent 数据序列比较发现规则、检查项和主机 ID、预处理历史、Trigger 状态以及问题和恢复关联。场景包含主机级过滤、覆盖规则单独关联的模板、保留式解绑期间重开 WAL、重新关联、删除局部分支、清除和两种同名重建。

| 版本 | 对照内容 | 阶段 |
| --- | --- | ---: |
| 6.0.49 | 本轮原生采样并回放根规则主机策略及解绑 | 11 |
| 7.0.32 | 本轮原生采样并回放根规则主机策略及解绑 | 11 |
| 7.4.16 | 回放此前的根规则主机策略及解绑原生采样 | 11 |
| 7.4.16 | 本轮原生采样并回放多级发现、子分支删除和身份变更 | 7 |

Linux amd64 和 arm64 均完成全仓竞态测试、vet、二进制构建和示例配置检查。两个架构均通过上述对照。后续核对发现，首次失败来自旧 7.4.16 样本，其配置快照尚未记录一个继承 Trigger 的原生 ID。旧 7.0.32 样本在同一批回放中通过。[后续定位和升级验证](lld-prototype-policy-20261109.md)

```sh
ZABBIX_SEQUENCE_CASES=lld-nested-sync python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.4
ZABBIX_SEQUENCE_CASES=lld-unlink,lld-host-policy python3 scripts/zabbix-semantics.py --sequence-closure-only --version 6.0
ZABBIX_SEQUENCE_CASES=lld-unlink,lld-host-policy python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.0
```

## 单轮发现的开销

嵌套原型展开复用已经复制的定义，同一条发现记录的 JSON 在过滤、子规则和主机生成之间按需复用。Linux arm64 微基准使用 180 条发现记录，每条展开一个包含 24 个后续检查项原型的子规则。各运行五次，表中为中位数。

| 指标 | 修改前 | 修改后 |
| --- | ---: | ---: |
| 单轮发现计算 | 20.70 ms | 14.29 ms |
| 分配内存 | 17.95 MB | 10.13 MB |
| 分配次数 | 69,807 | 48,165 |

```sh
docker run --rm -v "$PWD:/src" -v "$HOME/go/pkg/mod:/go/pkg/mod" \
  -v zabbix-proxy-go-build:/root/.cache/go-build zabbix-proxy-dev \
  go test ./internal/engine -run '^$' -bench '^BenchmarkNestedRowMaterialization$' -count=5
```

基准只衡量发现规则展开，不包含网络、持久化和投递。本轮未进行 Windows `eventlog[]` 实机、全量模板组合和 24 小时持续运行验收。
