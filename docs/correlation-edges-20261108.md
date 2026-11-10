# 关联阶段、接口宏与三级发现边界补全

本轮为 WAL v20 增量交付，`fully_compatible` 保持 false。继续使用本地 WAL 和独立 metric、logging、keyevent、object 通道；DataWay 按用户要求使用模拟服务。

## 修复与新增行为

| 范围 | 行为 |
| --- | --- |
| 关联规则执行阶段 | 新事件即可确定命中的规则先执行；涉及旧问题的条件在第一阶段保留 Unknown，不提前当作 false。随后匹配持久化的旧问题，最后提交旧问题关闭队列 |
| 同次计算 | 新产生的问题不作为旧问题；一个旧问题被关闭规则认领后，后续规则/新事件不再借它触发关闭；同一问题的恢复只产生一次 |
| 接口宏 | Agent/SNMP 原生接口分别保留 `ip`、`dns`、`use_ip`。`HOST.CONN/IP/DNS/PORT` 根据表达式中相应检查项的接口绑定展开，未绑定时使用主 Agent 接口或 SNMP 后备接口，不进行 DNS 查询 |
| 宏位置与版本 | 6.0 的越界接口宏在事件名/标签中为 Unknown。7.0/7.4 事件名称中的越界 IP/DNS/PORT 保留原 token，标签中为 Unknown；越界 CONN 为 Unknown |
| 三级 LLD | 父级已知宏固定进子孙 item/Trigger 原型字段，子行同名宏不能改写已固定字段；后备宏仍随行提供。保留嵌套规则的过滤、按步骤覆盖和 stop、上下文倍率预处理及叶子独立丢失禁用策略 |
| 过滤器宏 | LLD 过滤器内的用户宏上下文按字面量进行精确/正则匹配和默认回退，不按当前 LLD 行展开；item prototype 等允许的位置继续延迟展开 |
| 配置体验 | 修改实际 `address` 时更新所选 IP/DNS，保留未使用的原始字段；Agent 接口变更预览在两字段均存在时展示 IP/DNS，支持核对宏值的变化 |

新增回归捕获了两个旧实现缺陷：依赖旧问题的规则抢先关闭新问题，覆盖了本应先执行的新事件规则；嵌套子行同名宏改写了父级已固定的原型字段。过滤器的通用宏展开器此前会延迟带 LLD 字符的上下文，现增加明确的过滤器使用位置处理。

`address` 仍是实际网络连接目标；`ip`、`dns` 保存接口元数据，不会把未选字段用于连接。地址编辑、宏展开和 API/本地合并完成后，所选字段与实际端点一致。旧快照只保存实际端点时，不能补回此前未保存的另一字段；不能把当前来源配置借给旧收件重新解释。示例见 [事件关联配置](../examples/event-correlation.yaml)。

## 原生对照

固定官方版本 6.0.49、7.0.32、7.4.16 和镜像摘要。每版本新增 7 个关联序列，比较每一步的问题集合、关闭状态和关闭规则身份：

- 新事件阶段优先、旧问题认领、带旧条件的 OR 短路。
- Unknown + not、无旧问题时 not 的实际结果。
- 一次采样同时生成多个新问题，以及多个新问题争抢同一个旧问题。

每版本另捕获 6 种事件场景，每场景 12 个宏在事件名和标签中的结果：未绑定、非主 Agent 接口、同一表达式的两个不同接口、SNMP 检查项、仅 SNMP 的后备接口、没有接口。原生 Server 通过真实官方 Agent 和 Net-SNMP 轮询产生接口绑定事件；trapper 仅用于未绑定场景。网关回放只将 trapper 输入适配为 Agent 输入，原生接口和表达式绑定保留。

7.4 三级发现比较完整 key/status 集合、三个叶子的预处理值（6、6、3）、覆盖 stop 和丢失叶子禁用。数据包含子行同名 `{#DB}`；原生实际字段仍使用父级已固定值。过滤器同时包含默认上下文与不同的精确上下文，确认其字面量回退行为。

| 原生证据 | 位置 |
| --- | --- |
| 6.0 新序列、接口宏 | `test-results/semantics-6.0-20261108-202434-52356` |
| 7.0 新序列、接口宏 | `test-results/semantics-7.0-20261108-202434-52357` |
| 7.4 新接口宏、三级发现 | `test-results/semantics-7.4-20261108-203529-58960` |
| 7.4 关联原始捕获 | `test-results/semantics-7.4-20261108-202434-52358/edges-correlation-progress.json`；在后续捕获中显式复用，不冒充重新采集 |

新序列与上一轮每版本 20 个关联向量均在 Linux arm64/amd64 的 race 模式回放通过，共每版本 27 个关联序列。新版回放修正了主机版本配置传递；6.0 的位置差异按 6.0 配置执行。测试中等待原生异步发现/配置缓存稳定，不把尚未完成的初始发现集合当作最终状态。原始进展记录保留，交付只收录成功结果和必要原始来源。

## 其他验证

- 两架构全量 `go test -race ./...`、`go vet ./...` 和构建通过。新增常规回归保护关联阶段/队列、字面量过滤器上下文及接口地址编辑；既有嵌套 WAL 重启测试现在保护父宏固定后的正确 key。
- Vite 构建和 9 项前端模型测试通过。
- 本机 Chrome，`http://127.0.0.1:18102/console/`，桌面视口：主机编辑 → 地址修改 → 保存 → 展开 IP/DNS 预览 → 发布 → 刷新后重新编辑通过。页面内容、导航、资源和操作结果正常，未出现框架错误页，error/warn 为空。未验证移动端和其他浏览器。
- 模拟 DataWay 实收标题：`192.0.2.10 new-agent.example new-agent.example:10056`，确认编辑后保留原 IP、更新 DNS 和端口。Chrome 验证后的唯一运行代码变化是过滤器字面量上下文修复，前端资源及接口宏路径相同；当时程序身份保留在证据中。
- 最终两种架构镜像以 UID 10001、只读根运行，验证嵌入页面、受保护发布、DataWay 凭据隔离和真实 SNMP。
- 官方 Linux 模板六个 Agent/Agent2 配置继续验证采集、LLD 及问题/恢复。WAL 验证 Agent ACK 丢失、SIGKILL、DataWay 接收后响应丢失；v19→v20 四通道积压迁移核对 payload、ID、stream 和重试状态，旧读者拒绝新版本。

最终构建、镜像、成功结果及哈希见 `dist/correlation-edges/manifest.json` 和 `validation/`。源码档已解包校验。升级前须完整备份 `state_dir`；回滚使用匹配版本备份。主演示环境在备份后升级，不向其写入测试规则。

## 仍未完成

- 原生旧问题查询未规定 SQL 行顺序。多个旧问题/多规则完全同等命中时的赢家，不能承诺跨数据库执行计划都一致；本轮覆盖固定实例上的可复现序列。
- 同一检查项一次计算产生多个事件已对照；不同收件项在原生 history syncer 中的任意并行分批、亚秒级时序仍不保证等价。
- 全部宏位置、IPMI/JMX 接口优先级（非本产品采集范围）、所有无效索引和宏函数组合仍未穷举。
- 多层 host prototype、规则/模板更改、丢失后重新发现及所有 overrides 组合仍需扩大原生对照。完整模板语义尚未完成。
- 关联仍扫描当前配置 Trigger/开放问题，未测量大规模容量。Windows/eventlog、24 小时、真实断电和真实 DataWay 入库不是本轮验证结果。

官方契约：[宏位置](https://www.zabbix.com/documentation/7.4/en/manual/appendix/macros/supported_by_location)、[LLD 宏位置及过滤器例外](https://www.zabbix.com/documentation/7.4/en/manual/config/macros/lld_macros)、[全局关联](https://www.zabbix.com/documentation/7.4/en/manual/config/event_correlation/global)、[嵌套发现](https://www.zabbix.com/documentation/7.4/en/manual/discovery/low_level_discovery/discovery_prototypes)。
