# 全局事件关联、事件宏和嵌套发现补全

本轮为 WAL v19 的增量兼容交付，`fully_compatible` 仍为 false。网关继续独立执行规则，不依赖运行中的 Zabbix Server；API 同步仅用于配置。DataWay 按用户要求使用模拟服务验收。

## 实现范围

| 范围 | 本轮行为 |
| --- | --- |
| 全局事件关联 | 六类条件：旧标签、新标签、新主机组、标签值配对、旧标签值、新标签值；支持 AND/OR、AND、OR 和 `and/or/not` 自定义条件公式 |
| 关联操作 | 关闭匹配旧问题、关闭新问题或同时关闭；跨网关管理的主机匹配，支持多值标签和主机组子组 |
| 原生负向条件 | 旧标签“不等/不含”为不存在正向匹配，新标签“不等/不含”为存在满足负向比较的标签值；缺失新标签不能满足负向比较 |
| 配置 | 本地 YAML/JSON 与可选 `zabbix_api.sync_correlations`；按名称合并，本地显式字段优先；版本固定到接收快照 |
| 控制台 | 独立“数据采集 → 事件关联”；可编辑六类条件、计算方式、状态和操作；保存后预览具体字段，再发布；可移除本地覆盖 |
| 问题持久化 | 旧标签/标题冻结；关闭旧问题、Trigger 状态、处理进度和恢复输出在同一计算事务提交；稳定事件身份、问题关联和引发事件关联 |
| 事件宏 | 事件名和事件标签中新增 `{HOST.CONN}`、`{HOST.PORT}` 及索引形式，按表达式引用主机/检查项的连接配置解析 |
| 嵌套 LLD | 7.4 原生 `LLD_RULE_PROTOTYPE`（对象 4）识别和 discover 覆盖；使用展开后的实例名匹配；禁用规则/主机不执行嵌套输入；未变更原型主机再次发现保留嵌套图和 ID |
| API 边界修复 | 无关联模板时，`configuration.export.options.templates` 发送空数组，避免发送 `null` 被三版本原生 API 拒绝 |

原生事件宏有使用位置限制。本轮对照同时确认部分 `ITEM.KEY/NAME`、`TRIGGER.NAME/SEVERITY/VALUE`、`EVENT.STATUS/DATE` 在被测事件名/标签位置保持原文，网关按该行为保留，不做通用字符串替换。`HOST.IP/DNS` 的配置元数据和所有使用位置仍未补全。

嵌套规则丢失后，已有叶子不会仅因父规则禁用而自动禁用；各资源自己的生命周期继续生效。发现原型的对象 4 不支持 `opstatus`，不能借用普通 item prototype 的状态操作代替。新捕获同时覆盖原始名称条件未匹配和展开名称条件匹配的正反路径。

## 使用

见 [可运行配置示例](../examples/event-correlation.yaml)。条件类型和操作既可使用文档化名称，也可使用 Zabbix 数字字符串。自定义公式只接受大写条件标识、括号和 `and/or/not`，每个条件必须被引用；不会作为通用计算表达式执行。

根级 `correlations: []` 显式清空源规则；仅省略该字段仍继承 API。控制台“移除本地定义”恢复 Server 来源。状态 `0/ENABLED` 启用、`1/DISABLED` 禁用。过滤器和操作各作为完整字段覆盖；只改本地状态仍可继承源过滤器。

默认不读取 Server 全局规则。启用同步需 `correlation.get` 及引用主机组的 `hostgroup.get` 权限。最多 1000 规则、每规则 100 条件；超限、组不可读、重复 ID 或非法公式会阻止本次候选，保留上次有效版本。原生模板导出不包含全局关联，需本地配置或 API 补齐。

关联恢复写 `/v1/write/keyevent`，`df_status=ok`、`df_fault_id` 与旧问题一致，并携带 `zabbix_correlation_id`、`zabbix_correlation_event_id`、`zabbix_correlation_name` 和恢复原因。独立 metric/logging/keyevent/object WAL 不变；输出仍承诺至少一次。

## 验证方法与证据

Linux 验证使用 OrbStack。amd64 在 Apple Silicon 上仿真。原生 Server/Web 镜像使用固定摘要，精确版本为 6.0.49、7.0.32、7.4.16。

- 原生关联：每版本 20 个配置/输入序列，覆盖六类条件、四种逻辑、关闭旧/新/两者、缺失标签、多值负向比较和主机组排除。逐步比较问题发生顺序及关闭状态。
- 原生宏：每版本 14 个宏在事件名称和 14 个标签值中的实际展开结果。连接使用配置 DNS 名称和非默认端口。
- 原生 7.4 嵌套：原型导出原样导入，比较发现、丢失禁用、再次发现后的完整 key/status 集合；另验证展开名称 discover 覆盖。
- 真实 API：每版本读取未关联模板的主机、全局关联和引用主机组，执行网关配置检查。此前的空列表请求错误在此暴露并修复。
- 事务恢复：跨主机关联在计算提交前重启不改变已持久问题；同一收件重算事件身份稳定，提交后只留下正确的未关闭问题。
- 本机 Chrome：新建/保存、条件详情预览、发布、重启后重新编辑通过；Server 同步开关操作通过，未连接生产 Server。最终页面 error/warn 为空。
- 模拟 DataWay：真实 Protobuf/gzip 接收问题和关联恢复，核对旧 fault、新 cause、恢复状态及连接宏。
- 两种架构：Go race/vet、嵌入页面和前端模型测试；发布镜像以 UID 10001、只读根运行，验证鉴权发布和真实 Net-SNMP 采集。
- 迁移/恢复：v18→v19 四通道积压的 ID、payload、stream 和重试状态保持，v18 程序拒绝读取 v19；Agent ACK 丢失、SIGKILL、DataWay 响应丢失回放；官方 Linux 模板六个 Agent/Agent2 配置继续采集和产生关联恢复。

成功捕获目录：

| 原生版本 | 完整原生捕获与 arm64 回放 |
| --- | --- |
| 6.0.49 | `test-results/semantics-6.0-20261108-200256-42000` |
| 7.0.32 | `test-results/semantics-7.0-20261108-200256-41999` |
| 7.4.16 | `test-results/semantics-7.4-20261108-200256-42001` |

三组同样在 amd64 race 模式回放。已有 v18 的模板宏/JavaScript/嵌套原生向量在两种架构回放通过。前端构建及 9 项模型测试通过。主演示环境完成完整状态备份后由 v18 升至 v19，原配置、DataWay 目标和已有检查项 ID 保持不变。

最终程序 SHA 和镜像身份记录在 manifest。官方 Linux 六配置、WAL 响应丢失与积压迁移验证的程序是 `0273f81d…9708a4d8a`；随后唯一运行代码变更是只读 `ActiveReport` 增加持久关联规则展示，在两种架构的结构化报告回归及最终镜像运行验证中通过。Chrome 验证早于 API 空列表修复，前端资源相同，其当时程序身份单独保留；不冒充最终程序的整套浏览器复跑。

最终成功结果及确切程序身份收在交付目录 `dist/event-correlation-lld/validation/` 和 `manifest.json`。早期失败运行保留在本地，未包装成成功证据。完整测试序列、导出模板和比较日志随交付保留，可用 `scripts/zabbix-semantics.py --event-lld-only --replay-comparison <目录>` 复现。本轮最终整套捕获不复用前序关联序列。脚本可用 `ZABBIX_EVENT_LLD_RESUME` 恢复研究中的捕获，但交付采用各版本独立的完整成功运行。

## 仍未对齐的边界

- 原生 Server 的旧问题关闭和主机删除清理是异步过程，`event.get` 可先于处理器完全稳定，删除测试主机也不能替代关闭其问题。最终捕获在每例结束时手工关闭未恢复问题并等待清空，再删除主机，避免跨例残留；在“同时关闭新旧”第三条输入前也确认无开放问题并等待 10 秒。早期未隔离捕获出现了额外关闭，未把该结果包装为通过。多规则竞争、同批新事件和亚秒并发顺序仍未穷举，不能据此宣称完整全局关联等价。
- 只能关联网关所管理的问题，无法操作原 Server 或未同步主机的问题。同步所有全局规则不扩大主机范围。
- 完整宏使用位置、`HOST.IP/DNS`、所有跨接口/多主机引用组合和 vault 仍有缺口。
- 更深层嵌套、主机原型与 override 的全部组合、规则变更及跨版本完整资源生命周期仍需扩大原生对照。本轮对照通过不等于任意复杂模板迁移均可预判。
- 关联在新问题产生时扫描当前配置 Trigger/开放问题，支持取消，不持有 WAL 写锁执行匹配；未进行容量测量，不承诺大规模关联吞吐。
- Windows/eventlog、24 小时持续运行、真实断电及真实 DataWay 入库仍未由本轮验证。

升级前停止服务并完整备份 `state_dir`。v19 读取边界阻止旧程序误执行新增关联语义；回滚须使用匹配版本备份。主演示环境升级证据另存，不将测试关联配置写入其原有配置。

官方契约：[全局关联](https://www.zabbix.com/documentation/7.4/en/manual/config/event_correlation/global)、[条件对象](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/correlation/object)、[宏位置](https://www.zabbix.com/documentation/7.4/en/manual/appendix/macros/supported_by_location)、[发现原型](https://www.zabbix.com/documentation/7.4/en/manual/discovery/low_level_discovery/discovery_prototypes)。

后续 WAL v20 补全见 [关联阶段、接口宏及三级发现报告](correlation-edges-20261108.md)：新事件直接命中的关联规则先执行，涉及旧问题的规则再匹配并排队关闭；同次计算中新产生的问题不作为旧问题。Agent/SNMP 接口导入保留原始 `ip`、`dns`、`use_ip`，事件名和标签支持 `HOST.IP/DNS` 及按引用项绑定的索引宏。地址编辑会更新选中的 IP/DNS 字段并保留未使用字段，预览中同时展示二者。嵌套原型中父级已展开的字段保持固定；子行仍能提供其他宏的后备值。LLD 过滤器里的用户宏上下文按字面量查找及回退，不随当前行展开。这些是新确认的语义，更早报告中的缺口和父子宏描述是当时的记录。
