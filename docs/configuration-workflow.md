# 配置检查、迁移预览与热更新

API 直接定义的普通检查项按原生 ID 绑定。成功绑定后，改 key 或主机改名可保留已有历史；接收后尚未处理的样本继续使用收件时的配置。详见 [配置与积压回归](sequence-closure-20261109.md#配置切换与积压)。

本轮复杂 LLD 过滤、覆盖与依赖项组合修复见 [复杂模板组合对照报告](complex-template-combinations-20261109.md)。WAL 格式仍为 v24；导入默认值按来源版本处理，既有不可变快照不重新解释。

最新 WAL v22 见 [重命名、模板解绑与覆盖组合报告](host-mutations-20261109.md)：带稳定原型 ID 的发现主机在实际发现时改名，保留检查项和问题身份；冲突只阻止对应实例改名并报告规则异常，其他行继续。模板解绑在下一次发现清除对象，重连创建新采集代际；创建启停状态不会覆盖已有主机，自动丢失禁用则可在重新发现时恢复。7.4 孙级主机组合已进行原生对照。旧报告里的未完成项是当时状态；全部配置兼容仍未完成。


最新 WAL v21 的主机原型与模板发布行为见 [主机图与宏继承报告](host-graph-20261108.md)：发现主机只复制来源主机直接定义的宏，原型显式宏优先；来源模板/全局宏仍在子主机自己的上下文解析。发布模板更新时保留未变的嵌套资源、检查项 ID 和开放问题，并保留上次发现应用的接口、宏、模板链接、标签及库存模式。来源主机/原型字段变化等下一次发现应用；不改变旧收件绑定的配置版本。旧快照没有发现行绑定时先保留实例，成功刷新配置后的正常发现补齐。多层主机原型重命名、模板解绑及所有覆盖组合仍未完整验证，完整兼容状态保持 false。示例见 [host-graph.yaml](../examples/host-graph.yaml)。


后续 WAL v18、嵌套发现、接口默认值、SNMP 恢复和双向 TLS/CRL 的实际范围见 [兼容扩展报告](compatibility-expansion-20261108.md)。以下版本号及验收描述为本阶段历史记录。


多 Agent 接口使用 `agent_interfaces`（id / main / address），被动检查项及 LLD 原型用 `agent_interface` 绑定；未指定时使用主接口。接口按 ID 合并，控制台支持编辑、绑定与具体变更预览。旧 `address` 写法保留，两者同时声明时显式覆盖主接口地址。详见 [接口配置与验证](agent-interfaces-20261108.md)。

最新标签、事件名称、采集调度及 LLD 主机覆盖见 [配置覆盖报告](configuration-coverage-20261107.md)。
此前的模板、导入审计和秘密引用结果见 [补齐报告](template-completion-20261107.md)。
当前检查点为 WAL v17（见 [接口报告](agent-interfaces-20261108.md)）；下文各历史交付中的版本指当时状态，不能作为当前降级依据。

可选的 [Web 控制台](web-console.md) 提供配置编辑、试跑、草稿及受保护发布。
本服务提供候选配置和实际生效配置两个视图，操作员可以直接查看来源、覆盖、阻断原因和变更。
配置能通过检查，表示当前检查范围内允许应用；不代表完整 Zabbix 兼容已经完成。

## 先生成兼容报告

```sh
zabbix-proxy compatibility-report -config /etc/zabbix-proxy/proxy.yaml -format text
zabbix-proxy compatibility-report -config /etc/zabbix-proxy/proxy.yaml > report.json
```

报告包含：

- `status`：`ready` 或 `blocked`，有阻断项时退出码非零。
- `fully_compatible`：当前始终为 `false`，完整三版本语义和发布验收仍未完成。
- `capabilities`：协议、配置、宏、LLD、预处理、计算项、Trigger、WAL、DataWay 和排除范围。
  `partial`、`mock_verified` 和 `out_of_scope` 分别表示部分实现/验证、模拟服务验证、产品范围外。
- `implemented_preprocessing` 和 `implemented_expression_functions`：直接来自执行器支持集合。
- `diagnostics`：独立对象错误、来源位置及建议动作。导入报告会列出多个独立错误。含参数的检查项会隐藏参数，并保留错误类型，例如 `key http.secret[<redacted>]: unsupported item type HTTP_AGENT`。
- `graph_validation`：最终完整计算图检查是否完成。有源文件/导入错误时保持 `not_run`。
- `objects`、`counts`：已成功解析并展开的对象，包含启用状态、字段来源和稳定的 `ref`。
  被拒绝导入的对象在 diagnostics 中列出，不冒充已经成功展开的对象。

能力栏中的 evidence 是项目已有验证范围的说明。运行报告命令不会启动原生 Zabbix，
也不会重新执行真实 Agent、Windows 或 24 小时验收。完整缺口见 [兼容清单](compatibility.md)。

## 查看来源和覆盖链

```sh
# 文件/API 当前生成的候选配置
zabbix-proxy inspect-config -config /etc/zabbix-proxy/proxy.yaml

# WAL 中实际生效的配置；文件损坏、导入失败或 API 中断时仍可查看
zabbix-proxy inspect-config -active -state-dir /var/lib/zabbix-proxy/state
zabbix-proxy status -state-dir /var/lib/zabbix-proxy/state
```

来源按 **API → imports 列表顺序 → 主配置显式字段** 合并；同层模板继承按声明顺序展开，
主机定义覆盖继承项。主机按技术名称、检查项按完整原始 key、Trigger 按 ID 或名称匹配。
每个字段的 `winner` 指明最终来源，`overridden` 按顺序列出被覆盖的定义。

每个来源包含种类、文件或 API 标识、版本和可用的摘要。位置包含结构路径及可用的行号。
XML 转换后的 YAML 行号不冒充原始 XML 行号；XML 通过原始结构路径定位。
未显式设置的运行默认项标为 `built-in defaults`。来源元数据随配置快照原子持久化。

本地显式空字符串、空预处理列表、空恢复表达式、空依赖列表及严重程度 `0` 可以覆盖下层。
标签和宏字典逐键合并；显式空字典清空该层下方的字典。检查项使用 `enabled: false` 禁用，
不能用“本地没写”表示删除 API 项。删除一个本地覆盖字段会恢复下层继承值。
同一主配置内重复主机、模板或检查项会成为诊断错误，不能依赖它们的出现顺序。

根和主机可设置 `semantics_version: '6.0' | '7.0' | '7.4'`，主机覆盖根默认值。
省略时按完整来源版本推导，无版本来源使用 7.4；混合版本来源要求显式根默认值。
这决定计算语义并写入快照，与连接进来的 Agent 版本无关。升级后首次重新编译可能因
新增固定语义字段生成配置版本，原 item ID 和旧收件引用保持不变。

`regular_expressions` 配置全局正则组，本地同名组整体覆盖 API 的 `regexp.get` 结果；
显式空字典清空 API 组。API 账号还需要读取全局正则的权限，读取失败会保留上次有效
配置。组定义进入每个主机的计算上下文；相关发现规则在下次发现时使用新定义。
配置格式和已对照范围见 [兼容扩展报告](compatibility-extension-20261107.md)。

报告隐藏宏值、凭据及检查项方括号参数；复杂变更值也会显示为 `<redacted>`。
用 `ref`、来源文件、行号和结构路径定位原始定义。脱敏只影响诊断显示，不修改采集配置。

## 先预览，再应用

默认 `reload_mode: auto` 会自动应用有效文件变更。希望在编辑后先审核时，使用：

```yaml
reload_mode: manual
```

该模式启动时正常加载配置；后续文件或 API 变化只校验并更新 `status.configuration.pending`，
保持已生效配置，直到执行 `reload-config` 或发送 SIGHUP。

将候选文件放在同一配置目录，使相对的模板和凭据路径保持一致：

```sh
zabbix-proxy preview-config \
  -config /etc/zabbix-proxy/candidate.yaml \
  -state-dir /var/lib/zabbix-proxy/state > preview.json

# 检查 preview.json 的 changes、diagnostics、restart_required 和 plan_hash。
# 将审核过的同一文件原子替换到服务原来的配置路径。
mv /etc/zabbix-proxy/candidate.yaml /etc/zabbix-proxy/proxy.yaml
zabbix-proxy reload-config \
  -config /etc/zabbix-proxy/proxy.yaml \
  -state-dir /var/lib/zabbix-proxy/state \
  -expected-hash '<preview.json 中的 plan_hash>'
```

`plan_hash` 绑定候选语义、当前有效字段的覆盖声明和生效配置版本。即使当前数值相同，
显式设置 0/空值和继续继承也不能共用计划。暂存文件改名、注释或行号移动不会仅因
文件名或行号变化而使语义相同的计划失效；
候选语义或生效版本发生变化时必须重新预览。应用前再次核对所有源文件摘要，并在 WAL
提交锁内核对活动版本，过期计划不会部分生效。`can_hot_reload` 表示能否热应用到当前基线。

预览列出主机、检查项、Trigger 的新增、删除和字段变化，并单独列出要求重启的服务字段。
候选有效但需要重启时，报告仍可为 ready，热加载会拒绝。

预览和 WAL 应用共用同一套配置投影，按技术名称和原始 key 保持已有 ID。有效规则及原型
仍存在时，配置发布保留对应的动态检查项、Trigger、问题身份、历史和丢失计时。规则定义
或相关宏的修改随下一次实际发现应用。修改普通检查项、主机地址或纯来源元数据也保留
未受影响的实例。

`discovered_objects_retained`、`discovered_objects_reset` 给出保留/重置对象数；
`discovery_changes` 逐规则解释原因：

| action / reason | 含义 |
| --- | --- |
| retain / unchanged_rule | 规则及宏上下文不变，保留实例 |
| retain / rule_changed | 规则有效定义改变，保留仍受管理的实例，等待重新发现 |
| retain / macro_context_changed | 规则使用的宏上下文改变，保留仍受管理的实例，等待重新发现 |
| partial / prototype_removed | 发布时移除已删除原型的实例，保留其余实例 |
| reset / rule_removed | 原规则已不存在 |
| reset / host_removed | 原主机已不存在 |

保留后还会校验完整计算图。与新静态 key/Trigger 身份冲突，或保留实例引用了候选中已
删除的 master/依赖时，报告变为 blocked，`can_hot_reload=false`、`plan_hash` 为空，
整次应用被拒绝。不得把配置文件本身能编译当作已验证运行时的完整投影图。

活动检查报告中的动态对象通过 `effective.discovery_parent` 和 `discovery_rule_ref`
关联原规则，字段来源标为 discovery，而不是误标为内置默认值。这是规则级来源，
不冒充已经完成每个 LLD 字段到原型字段的精确映射。

已经接收的收件仍绑定旧快照，新配置不会重新解释已确认的数据。变更规则后的实例重算、
资源移除时的完整问题恢复语义及全部来源版本差异仍属于后续兼容工作。

服务未运行时，可以显式指定文件基线进行只读预览：

```sh
zabbix-proxy preview-config -config candidate.yaml -against previous.yaml -format text
```

如果 WAL 目录存在而服务未运行，也没有指定 `-against`，命令明确报告基线不可用，
不会把现存配置当作空配置。检查、候选/活动检查及预览不打开旁路 WAL 写入器。
`reload-config` 必须连接运行服务；不会绕过独占写锁直接改 WAL。

## 自动热更新和 SIGHUP

```yaml
reload_mode: auto
```

这是默认值。服务每秒校验主配置及当前候选导入文件的内容摘要；检测到变化后，重新读取、
获取 API 完整结果、合并、校验、编译并原子切换。候选准备期间再次变化会被拒绝。
写文件宜使用同目录临时文件加 rename。临时语法错误或尚未写完的导入不会覆盖上一份配置。
失败配置每 15 秒重试；修复已知主文件/导入文件会立即在下一次轮询触发检查。
API 按配置 interval 同步。API 返回缺少或多余的主机、错误的模板集合、缺少主机的导出，
都不能作为成功配置应用。

也可显式触发：

```sh
zabbix-proxy reload-config -config /etc/zabbix-proxy/proxy.yaml
kill -HUP <gateway-pid>
```

`reload-config` 返回可检查的事务结果；SIGHUP 异步执行，需查看 status 确认最终结果。
SIGHUP 不重启进程，适用于 auto 和 manual 模式。

可热更新的配置包括主机与检查项、模板、宏、预处理、计算项、Trigger、Agent 主机认证绑定、多 Agent 接口与检查项/原型绑定，
以及 API 来源配置、DataWay 地址、Token 文件引用和发送条数。以下启动字段变化会拒绝整份热更新，并列在 `restart_required`：

| 字段 | 重启的原因 |
| --- | --- |
| console | 启用控制台、会话令牌文件或公开 origin |
| reload_mode | 变更自动/人工应用策略 |
| listen、admin | 重新绑定监听端口 |
| state_dir | 切换持久状态和独占锁 |
| workers、max_frame、max_pending | 重建工作池或启动时资源策略 |
| tls | 变更全局 CA/证书/私钥文件路径 |

原路径上的 DataWay/API token 内容更新会在后续请求读取；全局 TLS 文件内容由后续连接读取。
DataWay 配置随活动快照提交到 WAL，发布后切换发送器，下一个批次使用新配置；队列载荷不被重新计算。
这是当前网关的全局投递策略，不是按每条数据固化目的地：尚未确认的积压、之后产生的输出及失败队列重放都使用新目标。
已取出的批次或在途请求可能仍在原目标完成；发送结果不确定时仍遵循至少一次语义。
跨工作空间切换可能使已有问题与后续恢复分处两个工作空间，迁移前应先完成旧工作空间投递并保存配置/状态备份。

Web 发布地址或 Token 文件引用变更时，需要同时确认这一积压切换规则；CLI reload、SIGHUP 或 auto 模式沿用运维人员直接应用配置的语义。
仅保存 Web 草稿、测试写入不改变发送器。原先“DataWay 变更需要重启”的开发版边界由此规则替代。
`status.configuration.dataway` 展示实际发送器使用的地址、Token 文件引用和条数，不包含 Token 内容。

## 观察失败和恢复

`status.configuration` 包含活动 hash/版本、最近尝试和成功时间、最后错误、具体诊断、
是否继续使用上一份有效配置、待应用计划及需重启的字段。恢复成已生效内容后，
人工模式会清除 pending，且不写入配置事务。待应用计划记录 `pending_revision`；
发现结果改变活动版本后，状态显示 `pending_stale=true` 并隐藏旧的 pending_plan_hash，
需要重新预览。活动来源来自 WAL，候选失败
不会冒充已经生效。时间字段使用带时区的 RFC3339 UTC 时间。

`zabbix_proxy_config_sync_error` 为 1 表示最近加载失败。只要 WAL 仍能可靠接收，
配置加载失败不会让 readyz 因此停止服务。监听本机的管理 socket 权限为 0600；
CLI 操作通过本地 socket；可选 Web 控制台在认证和同源检查后提供预览与发布，失败队列重放没有 TCP 接口。

离线 status/replay-failed 仍遵循原来的独占锁和存储升级行为；它们与只读的预览不同。
冷启动对短暂锁竞争最多等待 5 秒，不抢占已有写入器。离线 status 的成功输出不代表服务
已在线；运行验证应确认输出包含 configuration，或查询 readyz。
升级和备份要求见 [WAL 存储说明](storage.md)。

## 验证范围

可运行 `python3 scripts/configuration-workflow.py` 在 OrbStack 中启动真实 Linux 服务和
模拟 DataWay，验证来源覆盖、暂存文件预览和计划加载、过期计划拒绝、配置损坏时继续采集、
SIGHUP、主文件/导入热更新、目的地热更新、积压恢复及诊断脱敏。该脚本通过 Agent wire 请求推动
运行服务，还覆盖 LLD 身份和问题/恢复关联保留、动态/静态冲突拒绝、重置原因预览、
人工模式恢复原配置和发现更新使计划过期。真实 Agent 回归另外使用
`scripts/agent-matrix.py`，二者不是同一种验证。

Go 回归覆盖 API/import/local 三层来源、显式清空、YAML 别名与严格字段校验、多个独立迁移
错误、凭据脱敏、待处理收件保持旧语义、无效候选保留旧版本，以及新导入修复后的自动恢复。
这些结果不替代完整三版本模板语义、Windows eventlog 或 24 小时验收。


## 本轮实际结果（2026-11-06，Asia/Singapore）

| 验证 | 结果与边界 |
| --- | --- |
| 运行中的配置操作流程 | 9/9 通过；`test-results/configuration-20261106-201506/result.json` |
| 真正的 Agent/Agent 2 三版本三传输回归 | 90/90 输出到模拟 DataWay；`test-results/matrix-20261106-200354/result.json` |
| WAL 强杀、ACK 重发和下游响应丢失 | 通过；`test-results/wal-20261106-200354/result.json` |
| Linux arm64 / amd64 race 测试 | 均通过；amd64 在 Apple Silicon 的 OrbStack 模拟环境执行 |
| `go vet ./...` | 通过，属于静态分析 |
| 原生语义记录回放 | 24 个预处理向量及原型/Trigger 对照记录回放通过，使用此前官方 7.0.32 的实测记录；没有将此记为新启动三版本 Server 验收 |
| 运行镜像 | UID 10001、只读根目录及 Duktape 执行通过；`test-results/package-20261106-201613/result.json` |
| 两个配置示例 | 兼容报告 JSON/文本生成及离线变更预览通过 |
| 完整语义、Windows、24 小时容量 | 本轮没有完成，仍保留在兼容报告和发布门槛中 |

本地产物在 `dist/configuration-ops/`，包含双架构开发二进制、源码、操作文档、示例报告和
校验和。镜像标签为 `zabbix-proxy:configuration-ops`，未推送远程注册表。
当前 WAL 仍为版本 3；本轮只增加可选的配置来源元数据，没有新增数据库或独立状态存储。

## 后续优化结果（2026-11-07，Asia/Singapore）

本轮修复普通配置更新清空全部发现实例的问题。预览和提交共用投影逻辑；不变规则的实例、
持久身份、历史、问题关联和丢失计时可以保留。候选静态对象与保留实例冲突、保留对象依赖
缺失时，整份更新被拒绝。候选签名同时绑定显式覆盖声明，避免相同当前值掩盖不同继承策略。
人工模式恢复原配置会清除 pending；发现更新后的旧计划显示 pending_stale，必须重新预览。

WAL 强杀回归暴露了离线 status 与服务冷启动的写锁竞态，现已增加可取消的 5 秒有界等待，
并在运行脚本中确认管理 socket 在线后才继续。现有写入器始终独占目录。

| 验证 | 结果与边界 |
| --- | --- |
| 运行中的配置操作流程 | 13/13 通过；`test-results/configuration-20261107-024230/result.json` |
| 真正的 Agent/Agent 2 三版本三传输回归 | 90/90 输出到模拟 DataWay；`test-results/matrix-20261107-023623/result.json`；此检查在随后启动锁修复之前执行 |
| WAL 强杀、ACK 重发和下游响应丢失 | 使用最终二进制通过；`test-results/wal-20261107-024230/result.json` |
| Linux arm64 / amd64 race 测试 | 最终源码均通过；amd64 使用 OrbStack 模拟环境；新增回归覆盖启动锁等待及取消 |
| `go vet ./...` | 通过，属于静态分析 |
| 原生语义记录回放 | 此前官方 7.0.32 的 24 个预处理向量及原型/Trigger 对照记录回放通过；本轮未重新启动官方 Server |
| 最终运行镜像 | UID 10001、只读根目录及 Duktape 执行通过；`test-results/package-20261107-024301/result.json` |
| 完整语义、Windows、24 小时容量 | 本轮没有完成；规则变更后的重新计算与完整删除事件语义仍属发布缺口 |

新产物在 `dist/configuration-round2/`，包含双架构开发二进制、源码、文档、示例预览、
验证记录和校验和。运行镜像为本地 arm64 标签 `zabbix-proxy:configuration-round2`，
没有推送远程注册表。WAL 格式继续为版本 3，没有新增数据库。

配置来源短暂缺失时最多等待 100ms。若文件重新出现时仍为空，网关在同一个等待窗口内重读。权限错误、语法错误和持续缺失仍会报告，网关继续使用上次有效配置。读取诊断保留操作和系统错误原因。

## 日志输出配置

日志类型检查项提供 source/service 表单，发现原型可在发现规则 JSON 中配置相同字段，支持宏、继承和本地覆盖。保存后经过原有预览、确认、发布流程生效。DataWay 测试分别发送指标、日志、事件三个通道。具体优先级和升级规则见 [日志输出](logging-output-20261108.md)。

2026-11-08 事件关联补全：控制台“数据采集 → 事件关联”支持六类原生条件、全部/任一/按类型组合/自定义表达式和关闭旧/新问题。保存、具体条件预览、发布及来源覆盖使用现有配置流程；“管理 → Zabbix Server → 更多设置”可选择同步全局规则。事件名及事件标签新增 `{HOST.CONN}`、`{HOST.PORT}` 及索引形式；未支持的位置不会盲目替换。7.4 嵌套 LLD 识别原生 `LLD_RULE_PROTOTYPE` 的 discover 覆盖，禁用规则不执行嵌套输入，原型主机再次发现保留未变更的嵌套资源。支持范围、异步边界和验收证据见 [事件/LLD 报告](event-correlation-lld-20261108.md)。

后续 WAL v20 补全见 [关联阶段、接口宏及三级发现报告](correlation-edges-20261108.md)：新事件直接命中的关联规则先执行，涉及旧问题的规则再匹配并排队关闭；同次计算中新产生的问题不作为旧问题。Agent/SNMP 接口导入保留原始 `ip`、`dns`、`use_ip`，事件名和标签支持 `HOST.IP/DNS` 及按引用项绑定的索引宏。地址编辑会更新选中的 IP/DNS 字段并保留未使用字段，预览中同时展示二者。嵌套原型中父级已展开的字段保持固定；子行仍能提供其他宏的后备值。LLD 过滤器里的用户宏上下文按字面量查找及回退，不随当前行展开。这些是新确认的语义，更早报告中的缺口和父子宏描述是当时的记录。

主机与原型改名迁移、持久手工启停见 [身份迁移操作](identity-closure-20261109.md#操作)。API 主机选择按已经绑定的原生 ID 延续；改名不会使本地允许 IP 策略转移到复用旧名称的其他主机。

### 控制台探针与脚本

服务端可在 `console.probe_urls` 中列出允许从控制台探测的 DataWay 或 Zabbix API 完整 URL。当前生效地址同时可探测。Zabbix API 地址包含 `/api_jsonrpc.php` 时按完整路径匹配。更换目标时应录入新 Token，控制台只会把已保存的 Token 发送给绑定的服务及 URL。外部宏和 Vault 连接由服务端配置文件维护，控制台样本试跑中的 JavaScript 不可发起 HTTP 请求。

正常采集中的 JavaScript 可通过进程环境变量 `ZABBIX_PROXY_JAVASCRIPT_HTTP_ORIGINS` 限制出网。使用逗号分隔的小写 HTTP/HTTPS 源站，例如 `https://collector.example.net,https://api.example.org:8443`。启用后，脚本必须直接访问这些地址，重定向、代理、环回、链路本地和常见云实例元数据地址均被拒绝。设置为空字符串可禁用所有脚本 HTTP。省略该变量时沿用现有采集脚本的网络行为。
