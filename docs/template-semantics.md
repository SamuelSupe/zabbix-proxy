# 模板执行强化与原生对照

根 LLD 规则的主机新增原型和解绑身份对照见 [LLD 原型与身份](lld-lineage-20261109.md)。

三版本的函数清单、状态宏与逐样本对照见 [四项兼容补齐报告](sequence-closure-20261109.md)。

本轮复杂 LLD 过滤、覆盖与依赖项组合修复见 [复杂模板组合对照报告](complex-template-combinations-20261109.md)。WAL 格式仍为 v24；导入默认值按来源版本处理，既有不可变快照不重新解释。

当前 WAL v24 的原型身份、主机改名、手工启停、模板生命周期和持续验证见 [本轮报告](identity-closure-20261109.md)。旧报告中的相应缺口属于当时状态；完整兼容仍未宣称。

当前 WAL v23 的配置变更、原生矩阵、交付验证及剩余范围见 [集中补齐报告](configuration-matrix-20261109.md)。下文较早版本和缺口保留为当时记录。

最新 WAL v22 见 [重命名、模板解绑与覆盖组合报告](host-mutations-20261109.md)：带稳定原型 ID 的发现主机在实际发现时改名，保留检查项和问题身份；冲突只阻止对应实例改名并报告规则异常，其他行继续。模板解绑在下一次发现清除对象，重连创建新采集代际；创建启停状态不会覆盖已有主机，自动丢失禁用则可在重新发现时恢复。7.4 孙级主机组合已进行原生对照。旧报告里的未完成项是当时状态；全部配置兼容仍未完成。


最新 WAL v21 的主机原型与模板发布行为见 [主机图与宏继承报告](host-graph-20261108.md)：发现主机只复制来源主机直接定义的宏，原型显式宏优先；来源模板/全局宏仍在子主机自己的上下文解析。发布模板更新时保留未变的嵌套资源、检查项 ID 和开放问题，并保留上次发现应用的接口、宏、模板链接、标签及库存模式。来源主机/原型字段变化等下一次发现应用；不改变旧收件绑定的配置版本。旧快照没有发现行绑定时先保留实例，成功刷新配置后的正常发现补齐。多层主机原型重命名、模板解绑及所有覆盖组合仍未完整验证，完整兼容状态保持 false。示例见 [host-graph.yaml](../examples/host-graph.yaml)。


最新被动 Agent 可用性、官方 Linux 模板运行与 WAL v16 见 [可用性报告](passive-agent-availability-20261108.md)，HOST 对象见 [主机对象报告](host-object-20261108.md)；下文版本为对应阶段记录。

当前独立输出 WAL v13 见 [通道报告](output-channels-20261108.md)；日志路由见 [日志报告](logging-output-20261108.md)。下文版本号和旧输出描述保留为历史记录。

连续采样预处理、缓存生命周期及当前 WAL v11 见 [本轮报告](preprocessing-state-20261108.md)。

季节基线及当前 WAL v8 见 [本轮基线报告](seasonal-coverage-20261108.md)。

预测函数、事件宏和当前 WAL v7 见 [本轮执行语义报告](execution-coverage-20261108.md)。

后续多值标签、事件名称、采集调度、LLD 主机覆盖及 WAL v6 见
[配置覆盖报告](configuration-coverage-20261107.md)。本文件较早的版本号和缺口清单保留为历史记录。

最新 foreach、趋势、主机原型、宏函数、秘密引用、预处理及事件生命周期见
[本轮补齐报告](template-completion-20261107.md)。下文保留各历史轮次的范围及证据，
其中旧的缺口清单以最新报告为准；全量模板语义仍未验收完成。

日期：2026-11-06（Asia/Singapore）。本轮实现集中在 Agent 数据驱动的计算链路。
原定完整兼容目标继续保留；下面明确区分已实现、实际对照过的行为和仍缺失的语义。

## 已增强的能力

| 链路 | 本轮实现 |
| --- | --- |
| 宏 | 确定性单次展开；静态上下文优先、PCRE2 正则上下文、无上下文默认值回退；上下文引号和空白规则；LLD 上下文延迟到发现后展开 |
| 字段展开 | item key、名称、master、时间、预处理参数及错误替代值、标签、计算公式常量；计算公式的 item 引用不展开用户宏 |
| LLD | 自定义 JSONPath 宏路径；AND、OR、AND/OR、自定义条件公式；匹配、不匹配、存在、不存在；生成后检查依赖图；旧配置积压不覆盖新配置图；Trigger 原型及原型依赖展开；按步骤执行 overrides 和 stop |
| JSONPath | 确定路径、带引号属性、通配符、索引联合、负索引、切片、递归查询、名称后缀；算术/比较/布尔/PCRE2 过滤；first、length、sum、avg、min、max 及函数串联；拒绝尾随 JSON |
| 预处理 | CHECK_NOT_SUPPORTED 的任意错误、匹配、不匹配及自定义处理；捕获组替代；无符号值小数截断并保留 uint64 整数精度 |
| 计算项 | CALCULATED 导入及本地配置；按更新时间周期执行；与依赖项一起检测环；按依赖顺序入队；未知值产生不支持状态，不使用零代替 |
| Trigger | 编译后的引用校验、跨主机引用、递归依赖抑制；依赖解除后等待自身新样本；Unknown 保留原问题状态；禁用与 NONE 恢复模式；count/find 匹配条件 |
| 状态与身份 | 计算调度和入队标记原子持久化，重启不重复排队；处理提交同时清除标记；同模板跨主机事件身份包含主机 |

表达式编译缓存最近两个配置版本，兼顾当前配置与旧队列。LLD 动态配置生成前先校验完整
候选计算图；规则冲突、未解析依赖和环变成采集异常，不发布错误配置。

上下文正则重叠且匹配到不同值时明确报错，避免依赖未定义的匹配次序。宏值不按 Go map
遍历顺序递归替换。参考 [上下文宏规则](https://www.zabbix.com/documentation/7.4/en/manual/config/macros/user_macros_context)。

计算项使用公式中的历史函数，在周期到期后计算；采集到新值本身不触发它立即计算。
参考 [计算项规则](https://www.zabbix.com/documentation/7.4/en/manual/config/items/itemtypes/calculated)。
调度标记保存在 WAL，已排队计算不会重叠入队。无法求值（包括除零或缺少函数必需的历史）
会保留计算失败状态；规则修改之后的任务使用新的配置，旧任务仍使用接收时的配置。

依赖问题抑制下游 Trigger 状态改变，上游恢复后只在下游自身新样本到达时再判断。
Unknown 依赖不再被当作一个确定的问题继续抑制下游。参考
[Trigger 依赖规则](https://www.zabbix.com/documentation/7.4/en/manual/config/triggers/dependencies)。

## 原生 Zabbix 7.0.32 对照

`scripts/zabbix-semantics.py` 启动专用网络中的 PostgreSQL、官方 Server 与 Web 容器，
取得真实原生输出后，运行网关引擎对照。所有测试容器在结束时删除。网关自身运行仍只需
本地 WAL；PostgreSQL 只用于测试官方 Server。

Server 镜像固定为：
`zabbix/zabbix-server-pgsql@sha256:6ca4aa514c4eca1629f21336cb7a2e36309cffe1ece9e1aeacd5f8860e240d9d`。
Web 镜像固定为：
`zabbix/zabbix-web-nginx-pgsql@sha256:c45d4bdc1cc226bea047d05f8ae1cd50fbe8d56e30e2b5024e2e85b9dc2814c9`。

已通过的结果保存在 `test-results/semantics-20261106-170203/`：

| 对照对象 | 官方 Server 与网关一致的结果 |
| --- | --- |
| JSONPath 通配求和、负索引 | `5`、`3` |
| 无符号小数截断、最大 uint64 | `17`、`18446744073709551615` |
| PCRE2 后行断言提取 | `42` |
| 不支持错误按正则捕获替代后转换 | `timeout 17` → `17` |
| 百分比计算项 | `80 / 200 * 100 = 40` |
| 只有 1 条历史时使用 #20 窗口 | count(gt 50) = `1`，avg = `80` |
| 依赖 Trigger 状态序列 | `(1,0) → (0,0) → (0,1) → (0,0)` |
| 问题／恢复事件序列 | root 问题、root 恢复、child 问题、child 恢复 |
| LLD 宏路径和 AND/OR 过滤 | 仅 `size[/]`、`size[/data]` |
| LLD 上下文宏参与倍率预处理 | 默认 `/` 得到 `10`，`/data` 得到 `20` |

该目录包含原生向量、状态与事件、镜像摘要、网关测试日志及容器日志。后续在原生记录上
回放网关测试也已通过。标准 `make test` 跳过需要原生记录的专用用例；完整复现命令为：

```sh
python3 scripts/zabbix-semantics.py
```

此结果只证明表内行为在固定 7.0.32 下对照通过。6.0 和 7.4 的导出结构有解析及编译回归，
其原生 Server 语义对照仍未完成；Agent 协议矩阵与模板语义对照分别验收。

## 集成与交付复测

- arm64 和 amd64 的完整 race 测试通过；两种执行环境均回放了上述真实原生结果。
  amd64 在 Apple Silicon 的 OrbStack 环境执行，物理 amd64 主机验收仍未完成。
- 真实 Agent 三版本基础矩阵 54/54：`test-results/matrix-20261106-170929/result.json`。
- 新增 `scripts/agent-matrix.py --semantics --versions 7.0 --variants agent2`：
  在明文、PSK、证书三种传输下，依赖项与计算项真实到达 mock DataWay，15/15 通过。
  结果：`test-results/matrix-20261106-172242/result.json`。
- 强杀、去重和丢 DataWay 响应恢复：`test-results/wal-20261106-170945/result.json`。
- arm64 运行镜像、非 root、只读根目录和 Duktape 子进程：
  `test-results/package-20261106-172753/result.json`。
- 版本 1 升级保留收件／去重／游标通过测试；旧的 round1 二进制实际拒绝新检查点：
  `test-results/semantics-upgrade-reader/result.json`。
- 当前产物在 `dist/semantics/`，包括源码、双架构二进制、arm64 镜像及 SHA256SUMS。
  本地镜像：`zabbix-proxy:semantics`；镜像 ID：
  `sha256:ddba025d4baf4e9ea130ab83708c3d1b01b59cee6d2594328029a6241db8e40c`。

## 示例和运行边界

[配置示例](../examples/template-semantics.yaml) 使用真实 Linux Agent keys，演示文件系统
发现、类型过滤、上下文阈值、计算项及普通 Trigger 依赖。修改主机名、允许地址与 DataWay
配置后使用。`fs.used.headroom[...]` 为使用率距配置上限的百分点余量。

本轮还设置了明确的运行边界：表达式最长 64 KiB、解析深度 128、节点数 4096；LLD 每份
文档最多 10,000 行／实例、宏标量最多 64 KiB、单个生成 item 最多 1 MiB、生成定义总量
最多 32 MiB。超过边界生成异常并保留现有配置，不静默截断。计算项周期为整数秒。
这些边界是实现的保护限制，不是已经测得的容量保证。

## 存储升级

当前 checkpoint 状态版本为 **5**，WAL 帧校验布局保持不变。版本 2 引入持久化计算任务，
版本 3 增加发现 Trigger、丢失资源及退休水位；版本 4 增加趋势、发现主机、标签问题状态及手工关闭任务的语义屏障。
版本 5 增加删除时的配置版本围栏，防止在途旧采集重开已删除的 Trigger 问题。
新程序接受版本 1/2/3/4，恢复原有队列后先发布版本 5 检查点，再允许新事务；旧程序拒绝新检查点，避免忽略新增语义。
离线 `status` 打开旧目录也会触发升级。
升级前停止服务并备份完整 `state_dir`。回退到旧程序须恢复匹配的备份，不能让旧程序直接
打开升级后的目录。既有收件、去重和游标的升级恢复有回归测试。

## 仍未完成

- LLD host prototypes、trends/tags/template/inventory 覆盖、所有版本的禁用/删除策略和状态手工修改后的完整生命周期、LLD 转义与宏函数。
- JSONPath 全部类型/转义/组合边界的完整三版本对照；完整预处理操作和 JavaScript 扩展。
- 全局正则同步、完整宏继承优先级冲突、secret/vault 和来源版本语义配置。
- foreach、趋势、时间偏移、完整历史／数学／字符串函数、全部参数与浮点比较边界。
- 多问题模式、标签关联、手工关闭及完整事件生命周期对照。
- history=0 等所有导出字段的保真导入、完整兼容性预检报告。
- 官方 Server 三版本完整对照、Windows eventlog 和 24 小时容量验收。

这些缺口仍是完整兼容发布的阻断项，不以“识别并拒绝”替代实现。


## 后续覆盖增强

LLD 支持规则级及嵌套在 item prototype 下的 Trigger 原型，宏展开后构建引用图，
生成的检查项与 Trigger 在同一 WAL 计算事务中发布。Trigger 身份由主机、规则、
原型和实际引用 key 决定；发现行中的阈值变化不会换掉已有问题的身份。
共享模板在主机绑定前深复制，防止前一主机改写后一主机的原型引用。

Overrides 支持 item/trigger 对象、名称等于/不等于/包含/不包含/正则匹配/不匹配条件，
操作按 step 顺序执行，后续操作覆盖前值，匹配 stop 的行不继续处理后续规则。
名称条件使用展开 LLD 宏之后的实例名称。已支持 enabled、discover、delay、history、
severity；普通源 disabled 项仍按既有配置规则处理。官方导出的扁平 action 字段和 API
使用的 opstatus/opperiod 等嵌套字段统一转换。未实现的覆盖操作仍明确拒绝。
规则说明见 [官方 LLD overrides](https://www.zabbix.com/documentation/7.0/en/manual/discovery/low_level_discovery#override)。

一次有效发现遗漏资源时才标记失联。延迟禁用和删除从该资源最后一次成功发现的网关处理时间起算，并在同一规则的有效结果中检查。停止上报、无效结果和其他规则不会触发回收。重新发现会清除失联标记，即使此时已经超过旧期限。普通期限最晚为 2038 年 1 月 1 日 00:00:00 UTC，等于期限时仍保留。发现变更、禁用或删除、恢复事件和消费进度在同一个 WAL 事务提交。退休收件水位在计算和提交时检查，防止旧结果重新打开已删除的问题。[三版本回收对照](lld-reclamation-20261110.md)

JSONPath 的过滤器支持 $ 根引用、@ 当前元素引用、带引号属性及嵌套索引，支持
数值字符串比较、缺失属性、算术、PCRE2、逻辑组合，语法与遍历都有资源限制。
不同于 Trigger 的求值规则，JSONPath 保留原生的字符串排序和 IEEE 除零比较行为。
布尔值按 `true`/`false` 文本比较；对象与数组作为 JSON 文本参与过滤；名称后缀可串联函数，重复索引先去重再决定结果类型。
对象属性遍历顺序不保证与原生相同；递归查询的对照显式比较值集合，其他向量保持
严格比较。参考 [官方 JSONPath 语义](https://www.zabbix.com/documentation/7.0/en/manual/config/items/preprocessing/jsonpath_functionality)。


## 本轮验收记录（覆盖增强二）

- 原生记录：`test-results/semantics-20261106-191501/`，固定官方 Server 7.0.32。
  24 个预处理向量通过，其中 22 个正常输出、2 个无匹配/错误语法拒绝；递归对象查询
  按官方允许的属性无序规则比较值集合。其他向量严格比较结果或拒绝行为。
- 原型配置来自官方 `configuration.export`，没有用网关自造配置代替官方导出。
  为向原生 Server 输入确定数据，数值源使用 trapper；回放到网关时仅将该传输类型
  转为 active Agent，并把 trapper 的零 delay 规范为 Agent 的 60s。interval 原型
  保持 passive，15s/30s 覆盖值直接与原生对比。这不是 trapper 协议支持的声明。
- 7 个检查项与 6 个 Trigger 的身份名称、启用状态、覆盖后间隔/严重程度一致。
  `/skip` 不生成对象；`/skip-item` 仅生成 interval，不生成 sensor 及其 Trigger。
  后续覆盖、stop 和展开后名称选择均由原生输出确认。
- 两个主问题都输入超过子 Trigger 阈值的值（30、50），原生与网关都抑制依赖的
  Critical 事件；仅输出 High /、High /data 的问题及对应恢复，顺序一致。
- `go test -race ./...`：arm64、amd64 均通过；amd64 为 OrbStack 模拟环境。
  `go vet ./...` 和示例 `check-config` 通过，后两者属于静态/配置验证。
- 三版本 Agent/Agent 2 × 三种传输 × 5 个输出：模拟 DataWay 实际收到 **90/90**。
  其中包含 active/passive、依赖项及计算项；不是全部复杂模板/日志轮转的验证。
  记录：`test-results/matrix-20261106-191601/result.json`。
- WAL 强杀/ACK 重发/下游接收后断连：通过，记录
  `test-results/wal-20261106-191649/result.json`。版本 1/2 升级到 3 有回归测试；
  实际版本 2 二进制拒绝读取版本 3 目录，再次使用新程序仍可读取，记录
  `test-results/template-coverage2-reader/result.json`。
- 非 root、只读根目录运行镜像及 Duktape 子进程：通过，记录
  `test-results/package-20261106-191649/result.json`。
- 本地产物：`dist/template-coverage2/`；本地 arm64 镜像
  `zabbix-proxy:template-coverage2`。未推送远程，没有标记完整兼容发布。

本轮生命周期清理的重启、读写竞争和退休水位属于网关回归验证；不等于所有版本的
LLD 生命周期原生对照通过。6.0/7.4 全语义、Windows 和 24 小时验收继续保留。

2026-11-08 后续增强见 [兼容扩展报告](compatibility-expansion-20261108.md)：SNMP 接口故障/恢复、Agent 双向 TLS 与 CRL、模板来源 ID 宏优先级、JavaScript 复用及 7.4 嵌套发现。主机编辑器将“连接到 Agent”与“允许 Agent 连接”分开；旧 transport 仍兼容。API 同步补齐模板 ID 与主机 TLS 标志；PSK 密钥及不可读的身份仍需本地配置。更早的缺口/版本号是历史记录，以本轮明确验证范围为准。

2026-11-08 事件关联补全：控制台“数据采集 → 事件关联”支持六类原生条件、全部/任一/按类型组合/自定义表达式和关闭旧/新问题。保存、具体条件预览、发布及来源覆盖使用现有配置流程；“管理 → Zabbix Server → 更多设置”可选择同步全局规则。事件名及事件标签新增 `{HOST.CONN}`、`{HOST.PORT}` 及索引形式；未支持的位置不会盲目替换。7.4 嵌套 LLD 识别原生 `LLD_RULE_PROTOTYPE` 的 discover 覆盖，禁用规则不执行嵌套输入，原型主机再次发现保留未变更的嵌套资源。支持范围、异步边界和验收证据见 [事件/LLD 报告](event-correlation-lld-20261108.md)。

后续 WAL v20 补全见 [关联阶段、接口宏及三级发现报告](correlation-edges-20261108.md)：新事件直接命中的关联规则先执行，涉及旧问题的规则再匹配并排队关闭；同次计算中新产生的问题不作为旧问题。Agent/SNMP 接口导入保留原始 `ip`、`dns`、`use_ip`，事件名和标签支持 `HOST.IP/DNS` 及按引用项绑定的索引宏。地址编辑会更新选中的 IP/DNS 字段并保留未使用字段，预览中同时展示二者。嵌套原型中父级已展开的字段保持固定；子行仍能提供其他宏的后备值。LLD 过滤器里的用户宏上下文按字面量查找及回退，不随当前行展开。这些是新确认的语义，更早报告中的缺口和父子宏描述是当时的记录。
