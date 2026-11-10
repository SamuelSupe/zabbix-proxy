后续被动 Agent 可用性与官方 Linux 模板阻断已在 [v16 可用性报告](passive-agent-availability-20261108.md) 中补齐；本文保留对应交付阶段的结果。

# 配置兼容性：库存、值映射与导入边界

日期：2026-11-08。本轮沿用本地 WAL、四个输出通道和独立运行方式。
本报告补充 [HOST 对象报告](host-object-20261108.md)，当前读取边界为 WAL v15。

## 已实现

- 主机 `inventory_mode` 支持 DISABLED / MANUAL / AUTOMATIC 以及 API 的 -1 / 0 / 1；本地 YAML 和 7.4 导出未声明时禁用。6.0 / 7.0 主机导出以及主机直接定义的原型，缺省为 MANUAL；模板中的原型缺省禁用。这个版本差异由原生导出对照发现并修复。
- `inventory` 保留全部 70 个标准字段；`inventory_link` 接受导出枚举、API 一基编号和本地字段名。未知字段、错误模式、超长手工值和同一主机有效检查项中的重复字段关联阻断配置发布。
- 自动库存使用成功预处理、类型转换后的数值、字符串及文本；无历史保留也更新。丢弃、不支持、发现文档和 log 不更新库存。库存不是额外的指标、日志或 HOST 硬件事实来源。
- 导入并绑定命名值映射，保留单位。库存显示支持精确值、上下界、范围、PCRE2、默认值，以及字节/速率、禁止缩放、秒数、uptime、unixtime 等单位。指标和历史继续保存原始数值，不改成显示字符串。TEXT 不应用值映射，与原生格式化规则一致。
- `{INVENTORY.*}` 及编号形式在事件标签展开，支持现有宏函数；Trigger / 事件名称保留这些宏文本。当前输入触发事件时先使用尚未按库存列长度截断的格式化值，持久库存按字段长度截断。
- API 同步在完整配置导出之外读取 `host.get.selectInventory`，本地按字段覆盖。导入支持 YAML / JSON / XML；XML 增加 valuemaps / mappings 容器解析。
- 7.4 的 `wizard_ready`、`readme`、用户宏 `config` 是向导展示元数据，允许导入，不再作为未知执行字段拒绝；其他未建模的执行字段仍然阻断导入。

配置示例：[inventory.yaml](../examples/inventory.yaml)。库存可通过配置文件、导入或同步管理；本轮没有新增专用库存编辑表单。

## 持久化和配置切换

库存更新和收件消费、历史、事件及待发送引用共用一次计算提交，重启后保留。
每个库存字段携带配置代际：修改某字段不会清空其他字段的自动值；A → B → A 不复用 A 的旧状态。
积压输入按接收时的配置更新对应代际，不覆盖较新配置中已编辑的字段。
MANUAL / AUTOMATIC 切换保留已有值，禁用后重新启用从配置重新初始化。
原有四条输出 WAL 的提交与重试机制保持现有契约。

升级前停止进程并备份整个 `state_dir`，包括 `outbox`。v15 读取 v1–v14 后原子发布升级检查点；离线 `status` 也会升级。
v14 及更早程序必须拒绝 v15；回退时恢复匹配的升级前备份。不能用旧程序直接读取升级目录。

## 验证范围

在 OrbStack 使用固定官方 Server 6.0.49 / 7.0.32 / 7.4.16 作为语义对照，生产运行不依赖这些 Server。
测试通过原生 API / 6.0 sender 注入同一数据序列，然后由网关支持的 Agent 输入路径回放；对照服务的 trapper 仅为输入工具，不代表新增 trapper 采集器。

每个版本覆盖三种库存模式、30 次顺序输入、预处理、history=0、丢弃、Unicode 截断、9 条问题/恢复事件和 63 个格式化/值映射向量。
额外对照关联库存的同一输入直接触发问题/恢复，检查当前格式化值与后续库存列值的区别。
本地回归还覆盖重启、空字符串覆盖、A → B → A、旧配置输入、模式切换、API 补全及本地覆盖、三种导入格式。
全量 race 测试、vet、Linux arm64 / amd64 构建和运行验证结果以交付目录中的验证记录为准。

验证记录：

| 检查 | 记录 |
| --- | --- |
| 6.0.49 原生对照 | `test-results/semantics-6.0-20261108-155959/` |
| 7.0.32 原生对照 | `test-results/semantics-7.0-20261108-155959/` |
| 7.4.16 原生对照 | `test-results/semantics-7.4-20261108-155004/` |
| 两架构 race / vet / 构建、镜像运行、故障恢复、真实 SNMP | `dist/configuration-inventory/validation/` |
| v14 → v15 待发送载荷、ID、重试状态和旧读者拒绝 | 交付验证资料中的 `migration.json` |
| 本机 Chrome | 主机列表、生效配置 v8、运行状态与无错误控制台记录；本轮未修改前端资源 |

本机演示服务已备份后升级到 v15；原配置文件、DataWay 目标与已有 item ID 保留。升级前完整备份在 `var/configuration-inventory-upgrade/console-demo-before-v15.tar.gz`，权限 0600，不随交付包分发。

自动库存缓存被原生 Server 配置同步替换的精确时刻，与网关配置发布周期不同；极短跨输入间隔的缓存可见性、所有单位/浮点舍入组合、所有宏函数位置仍未完成穷举对照。
因此兼容报告中库存能力仍标记 `partial`，不能将这组测试解释成全量 Zabbix 配置兼容。

## 本轮发现但尚未完成的独立阻断项

对未修改的官方 Linux by Zabbix agent 模板重新检查：6.0 / 7.0 / 7.4 的库存字段和向导元数据阻断已消除，但三者仍包含尚未实现的
`zabbix[host,agent,available]` 被动 Agent 可用性内部检查。
它需要按 Agent 接口可达性和不可达重试/判定周期计算，不能借用主动心跳、返回固定成功或删掉检查项来通过导入。
当前仍明确拒绝这三个完整模板；缺失模板提示是导入失败后的连带诊断，不是另一个模板丢失问题。

现有完整模板语义、其他内部检查、非 Agent/SNMP 采集器、全局关联、真实 Windows 验收和长时间故障资格不因本轮工作而变成已完成。
详细分类继续使用 `compatibility-report`，`fully_compatible` 保持 false。

参考契约：[主机库存字段](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/host/object#host-inventory)、
[库存自动更新](https://www.zabbix.com/documentation/7.4/en/manual/config/hosts/inventory)、
[原生库存同步](https://github.com/zabbix/zabbix/blob/release/7.4/src/zabbix_server/cachehistory/cachehistory_server.c)、
[原生值格式化](https://github.com/zabbix/zabbix/blob/release/7.4/src/libs/zbxexpression/evalfunc.c)。
