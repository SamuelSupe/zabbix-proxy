---
title: 验证记录
description: 查阅现有原生对照、真 Agent、故障恢复和模板迁移的证据及复测命令。
---

以下记录来自仓库已有测试。构建文档站不刷新这些测试的结果。每次复测保留输入、镜像摘要、版本和报告，模拟回执和生产工作空间结果需分别记录。

## 原生和迁移证据

| 报告 | 覆盖 |
| --- | --- |
| [三版本原生矩阵](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/native-matrix-20261118.md) | 历史记录为 78/78；6.0.49、7.0.32、7.4.16 各 26 项。 |
| [官方模板迁移](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/compatibility.md) | 代表性的 MySQL、PostgreSQL、通用网络设备、Cisco IOS 路径及恢复。 |
| [真实 Agent](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/agent-compatibility-20261107.md) | 官方 Agent / Agent 2、主动配置刷新、日志游标与轮转。 |
| [运行回归](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/runtime-regressions.md) | 投递、状态恢复和运行时边界。 |
| [主备演练](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/shared-nothing-ha.md) | 隔离、主备接管及回执核对。 |

## 在 Linux 复测

从仓库根目录执行。脚本的运行环境、依赖镜像和参数见对应报告。Zabbix 导出/Server 差分、Agent 运输层、投递和 WAL 恢复各有独立验证。

```sh
make dev-image
make test
make check
make build
python3 scripts/agent-matrix.py --seconds 120
python3 scripts/wal-recovery.py
```

`make test` 启用 Go race detector，`make check` 运行静态分析。真实 Agent 测试需准备官方容器镜像。生成结果通常位于 `test-results/`。核对测试范围、跳过项、回执和采集输入。

## 专项资料

- Agent 接口与可用性见 [多接口](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/agent-interfaces-20261108.md) 和 [被动可用性](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/passive-agent-availability-20261108.md)。
- 模板执行见 [函数契约 JSON](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/contracts/zabbix-functions.json)、[预处理状态](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/preprocessing-state-20261108.md) 和 [模板语义](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/template-semantics.md)。
- LLD 和事件见 [嵌套规则](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/lld-nested-sync-20261109.md)、[失联回收](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/lld-reclamation-20261110.md) 和 [全局关联](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/event-correlation-lld-20261108.md)。
- 数据和持久化见 [HOST 对象](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/host-object-20261108.md)、[输出通道](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/output-channels-20261108.md) 和 [WAL 回收](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/wal-retention-20261109.md)。

[浏览仓库全部原始报告](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/tree/main/docs)
