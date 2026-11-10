# LLD 主机原型与解绑验收

API 同步通过原型接口补齐根 LLD 规则上的主机级检查项、Trigger 和主机原型。检查项按原有导入规则解析类型、预处理和依赖，主机原型单独引用的模板进入同一依赖图。发布时使用 Zabbix 的主机级规则和原型 ID，将仍然存在的发现实例关联到当前配置。[原型 API](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/itemprototype/get) · [主机原型 API](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/hostprototype/get)

Zabbix 6.0.49、7.0.32、7.4.16 各执行七个身份阶段和四个主机策略阶段。三类主机新增原型均由实际 Zabbix API 配置。核对发现项及主机身份、预处理历史、Trigger 状态和问题恢复时间，并检查仅通过主机原型引用的模板能展开。保留式解绑阶段重开网关 WAL，随后用同一问题完成恢复。普通清除重建和两次同步之间的同名重建均验证新身份。[原生解绑语义](https://www.zabbix.com/documentation/7.4/en/manual/config/templates/linking)

Linux arm64 和 amd64 均通过全仓竞态测试、vet 和构建。amd64 另回放三个版本的 33 个阶段。此前确认的直接原型身份和复杂 LLD 组合均通过回放。两个架构的镜像通过非 root、只读根文件系统启动、配置发布和真实 Net-SNMP 短测。arm64 使用上一版 v25 创建 WAL，强杀后用本版接续，核对 ACK 重试、下游响应丢失和整批拒收恢复。

升级后先在原配置上同步一次，让网关记录此前缺失的规则和原型原生 ID。若旧快照尚未有原生 ID，且来源同时换成新的定义，网关缺少区分保留式解绑与同名重建的依据。WAL 仍使用 v25。

本报告覆盖根 LLD 规则。7.4 嵌套规则的主机级追加原型与解绑身份组合另见[嵌套规则对照](lld-nested-sync-20261109.md)。Windows `eventlog[]` 实机和本版 24 小时长测仍待验收。

```sh
ZABBIX_SEQUENCE_CASES=lld-unlink,lld-host-policy python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.4
```
