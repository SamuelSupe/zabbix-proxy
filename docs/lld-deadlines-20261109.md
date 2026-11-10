# LLD 失联期限

检查项、Trigger 和发现主机只有在有效发现结果遗漏它们时才标记失联。延迟从最后一次成功发现的服务端处理起始时间算起。其后的有效发现可以更新同一规则下其他实例的时间，但失联实例保留原起点。正数延迟在当前时间严格超过期限后到期。[Zabbix 6.0](https://github.com/zabbix/zabbix/blob/6.0.49/src/zabbix_server/lld/lld_common.c) · [Zabbix 7.0](https://github.com/zabbix/zabbix/blob/7.0.32/src/zabbix_server/lld/lld_common.c) · [Zabbix 7.4](https://github.com/zabbix/zabbix/blob/7.4.16/src/zabbix_server/lld/lld_common.c)

## WAL 与升级

- 一条规则每个处理秒最多写一条最后发现记录。检查项身份只在变动时写入，已失联对象只在首次失联时写标记。正常重新发现时，自动补充的主机对象采集项会纳入配置比较，避免为相同发现结果生成重复快照。
- 保留实例的配置刷新和 WAL 重放都沿用原起点。重新发现会清除失联标记，已准备但尚未提交的旧回收计划随即失效。被移除规则的时间记录在 WAL 维护时回收。
- WAL 格式无需升级。旧 WAL 的检查项可沿用其已保存的最后发现时间。旧 Trigger 和发现主机如果已经失联，继续使用已保存的起点。成功重新发现该实例后开始保存准确时间。旧记录缺少最后发现时间时，网关沿用首次遗漏作为回退。

## 验证范围

OrbStack 对照 Zabbix 6.0.49、7.0.32 和 7.4.16。每版先发现两组检查项、Trigger 和主机，再用一次发现移除其中一组。采集样本时间比实际处理时间早一小时。原生数据库中的失联删除期限均为最后发现后两小时，7.x 的禁用期限为最后发现后一小时。网关用相同输入回放，在原生期限前后检查禁用与删除计划。证据见各次运行目录中的 `lld-deadline-native.json` 和 `gateway-test.log`。

```sh
ZABBIX_SEQUENCE_CASES=lld-deadline python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.4
```

Linux amd64 和 arm64 均通过全仓竞态测试、vet、构建和示例配置检查。两个架构都回放了本轮 6 个原生阶段和既有 29 个状态刷新、原型策略与嵌套发现阶段。产物、校验和与日志保存在 `dist/lld-deadline`。

此报告覆盖期限起点和常规正数延迟。随后补齐了回收时机和 2038 年上限，见 [三版本回收对照](lld-reclamation-20261110.md)。Windows 实机、全部模板组合和 24 小时长测未在本轮验证。
