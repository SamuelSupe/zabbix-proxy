# LLD 回收时机与 2038 年期限

禁用和删除在归属规则处理有效发现结果时判断。到期后如果该规则没有有效结果，资源仍保留。其他规则、无效发现结果和定期 WAL 维护均不会触发回收。到期后的首个有效结果若重新发现了该资源，继续沿用其身份并清除失联状态。[Zabbix 6.0](https://github.com/zabbix/zabbix/blob/6.0.49/src/zabbix_server/lld/lld_common.c) · [Zabbix 7.0](https://github.com/zabbix/zabbix/blob/7.0.32/src/zabbix_server/lld/lld_common.c) · [Zabbix 7.4](https://github.com/zabbix/zabbix/blob/7.4.16/src/zabbix_server/lld/lld_common.c)

| 策略 | 回收边界 |
| --- | --- |
| 延迟禁用或删除 | 期限取最后一次成功发现加延迟与 `2145916800` 中的较早值。处理时间严格超过期限才执行。 |
| Zabbix 6.0 的 `lifetime: 0` | 与上次成功发现处于同一秒时仍保留，下一秒处理有效遗漏结果才删除。 |
| Zabbix 7.x 的立即禁用或删除 | 在首次有效遗漏结果中执行。 |

回收和依赖清理与本次发现、Trigger 恢复事件和收件消费在同一个 WAL 事务提交。模板解绑移除子发现规则时，同一事务清理该规则的后代主机。回收后重建的检查项、Trigger 和发现主机使用新身份。同批排队的发现会匹配已提交的实例，继续使用该实例的身份。旧 WAL 格式和失联时间记录仍可读取。

## 原生对照

OrbStack 运行 Zabbix Server 6.0.49、7.0.32、7.4.16 固定版本，每版 16 个阶段。测试进程只替换隔离容器内 LLD 工作进程读取的发现时间。Agent 样本、数据库、housekeeping 和宿主机继续使用真实时间。通过 API 检查检查项、Trigger 和发现主机的身份与启停，通过数据库读取 `lastcheck`、`ts_delete` 和 7.x 的 `ts_disable`。

每版均覆盖了失联后执行 housekeeping、无效结果、其他规则、过期后重新发现、普通期限的等号与下一秒、2038 年上限的等号与下一秒，以及 6.0 零期限和 7.x 立即删除的同秒差异。原生证据为运行目录中的 `lld-reclamation-native.json`，网关回放使用同一批样本和处理时间。

```sh
ZABBIX_SEQUENCE_CASES=lld-reclamation python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.4
```

Linux amd64 和 arm64 均通过全仓竞态测试、`go vet`、构建和示例配置检查。两个架构均回放了本轮 48 个原生阶段及前序 35 个 LLD 阶段。arm64 另通过三版本的 21 组历史原生回放，覆盖配置矩阵、主机图、模板解绑、事件关联和嵌套发现。产物、校验和与日志保存在 `dist/lld-reclamation`。

本轮验收范围是 Agent 模板中网关管理的检查项、Trigger 和发现主机。Zabbix 图形等前端对象不在本轮验收内。
