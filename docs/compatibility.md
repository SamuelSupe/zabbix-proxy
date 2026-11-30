# Compatibility and release gates

原型启停变更、失联和重新发现、手动禁用保护与依赖清理的三版本原生对照见 [LLD 状态与回收](lld-status-refresh-20261109.md)。

延迟禁用和删除只在同一规则处理有效结果时执行。已对照三版原生 Zabbix 的期限等号、2038 年上限及同秒删除行为。[LLD 回收时机](lld-reclamation-20261110.md)

继承检查项、Trigger 和主机原型的主机级覆盖，同名替换和旧快照身份迁移见 [原型策略与刷新对照](lld-prototype-policy-20261109.md)。

7.4 嵌套 LLD 的 API 同步、主机级追加原型、解绑和清除重建已通过七阶段原生对照。[嵌套规则对照](lld-nested-sync-20261109.md)

继承 LLD 主机级策略和主动配置下发的新验证见 [本轮报告](lld-host-policy-20261109.md)。

根 LLD 上的主机新增原型、模板保留式解绑、同名重建及 WAL 重启的三版本对照见 [LLD 原型与身份](lld-lineage-20261109.md)。

当前 Agent 接收、真实 Agent 矩阵和主机级继承策略对照见 [本轮报告](agent-host-policy-20261109.md)。

WAL v25 的状态回收、三版本继承项身份与恢复证据见 [本轮验收](wal-retention-20261109.md)。

最新函数契约、逐样本时序、API 检查项身份与长测状态见 [四项兼容补齐报告](sequence-closure-20261109.md)。

本轮复杂 LLD 过滤、覆盖与依赖项组合修复见 [复杂模板组合对照报告](complex-template-combinations-20261109.md)。WAL 格式仍为 v24；导入默认值按来源版本处理，既有不可变快照不重新解释。

当前 WAL v24 的原型身份、主机改名、手工启停、模板生命周期和持续验证见 [本轮报告](identity-closure-20261109.md)。旧报告中的相应缺口属于当时状态；完整兼容仍未宣称。

最新 WAL v23 见 [配置变更与 LLD 集中补齐报告](configuration-matrix-20261109.md)：补齐同批循环改名、无 UUID 主机原型 API 身份、LLD 变更保留、单原型删除 / 重建、禁用规则与模板冲突隔离。三版本原生矩阵分别记录实现和验收边界；下列旧报告里的保守重置和未完成项是对应阶段状态。完整兼容仍为 false。

最新 WAL v22 见 [重命名、模板解绑与覆盖组合报告](host-mutations-20261109.md)：带稳定原型 ID 的发现主机在实际发现时改名，保留检查项和问题身份；冲突只阻止对应实例改名并报告规则异常，其他行继续。模板解绑在下一次发现清除对象，重连创建新采集代际；创建启停状态不会覆盖已有主机，自动丢失禁用则可在重新发现时恢复。7.4 孙级主机组合已进行原生对照。旧报告里的未完成项是当时状态；全部配置兼容仍未完成。


最新 WAL v21 的主机原型与模板发布行为见 [主机图与宏继承报告](host-graph-20261108.md)：发现主机只复制来源主机直接定义的宏，原型显式宏优先；来源模板/全局宏仍在子主机自己的上下文解析。发布模板更新时保留未变的嵌套资源、检查项 ID 和开放问题，并保留上次发现应用的接口、宏、模板链接、标签及库存模式。来源主机/原型字段变化等下一次发现应用；不改变旧收件绑定的配置版本。旧快照没有发现行绑定时先保留实例，成功刷新配置后的正常发现补齐。多层主机原型重命名、模板解绑及所有覆盖组合仍未完整验证，完整兼容状态保持 false。示例见 [host-graph.yaml](../examples/host-graph.yaml)。


最新多 Agent 接口绑定与 WAL v17 见 [接口报告](agent-interfaces-20261108.md)；此前被动 Agent 可用性、官方 Linux 模板运行与 WAL v16 见 [可用性报告](passive-agent-availability-20261108.md)，HOST 对象见 [主机对象报告](host-object-20261108.md)；下文版本为对应阶段记录。

当前独立输出 WAL v13 见 [通道报告](output-channels-20261108.md)；日志路由见 [日志报告](logging-output-20261108.md)。下文版本号和旧输出描述保留为历史记录。

连续采样预处理、缓存生命周期及当前 WAL v11 见 [本轮报告](preprocessing-state-20261108.md)。

季节基线及当前 WAL v8 见 [本轮基线报告](seasonal-coverage-20261108.md)。

预测函数、事件宏和当前 WAL v7 见 [本轮执行语义报告](execution-coverage-20261108.md)。

后续多值标签、事件名称、采集调度、LLD 主机覆盖及 WAL v6 见
[配置覆盖报告](configuration-coverage-20261107.md)。本文件较早的版本号和缺口清单保留为历史记录。

This checkout is an implementation in progress, not a completed implementation of
the approved full-compatibility plan. Runtime support and validation evidence are
separate below. The final release must not be tagged until the remaining gates pass.
The latest implementation, differential results and remaining semantic gaps are recorded in the
[template completion report](template-completion-20261107.md). Earlier TLS/eventlog evidence is retained in the
[transport report](compatibility-extension-20261107.md).

The scope now also includes direct SNMP collection; see [SNMP capabilities and qualification](snmp.md).
Subsequent performance and boundary corrections are recorded in the
[deep optimization report](deep-optimization-20261107.md); these do not close the full semantic release gates.

## 官方模板迁移回归

[scripts/template-migration-qualification.py](../scripts/template-migration-qualification.py) 使用 Zabbix 7.4.16 的 MySQL Agent 2、PostgreSQL Agent 2、Network Generic Device by SNMP 和 Cisco IOS by SNMP 导出文件，并校验每个文件的 SHA-256。在 Linux 测试机上执行 `make dev-image build` 后运行 `python3 scripts/template-migration-qualification.py`，也可用 `--templates` 指定已下载的原文件目录。运行需要 Docker、MySQL 8.4、PostgreSQL 16 和官方 Agent 2 7.4 镜像。

回归覆盖真实 MySQL 复制延迟、PostgreSQL 校验和失败率、两种数据库自动发现后的库大小、通用设备接口状态、Cisco CPU 发现以及三个默认 ICMP 检查。Cisco 专有 OID 来自 Net-SNMP 测试端点。测试停止并恢复四个目标，检查实际采样、官方触发器及其恢复事件的故障 ID。部分检查项在主机上覆盖为五秒周期，保留模板的触发阈值和恢复条件。导入报告、采集回执与结果写入独立的测试结果目录。

导入支持官方预处理名 `MATCHES_REGEX`、`NOT_MATCHES_REGEX` 和 `CHECK_REGEX_ERROR`，并兼容已有本地名称。前两者校验匹配结果，后者从匹配中提取错误。普通正则替换继续使用 `REGEX`。

## Implemented paths

- ZBXD bounded ordinary/large frames, zlib input, legacy and item-ID active data,
  active configuration/revision responses, heartbeat, JSON passive polling with
  per-item timeout, 6.0 fallback and hourly upgrade negotiation. Empty JSON results
  do not create samples or recovery events; legacy JSON/text remains item content.
- SNMP v1/v2c/v3, UDP/TCP polling, combined GET/get/walk/dynamic index/discovery,
  three SNMP preprocessing operations, authenticated Trap/Inform and canonical Trap files.
  Independent SNMP device menu, interface credentials and live draft probes. See [the bounded qualification](snmp.md).
- OpenSSL TLS 1.2/1.3 PSK and certificate connections with host binding and absolute
  handshake/I/O deadlines; explicit plain IP allowlists.
- Checksummed local WAL receive transaction with dedup and log cursor, immutable snapshots,
  independent processing transaction, durable per-category DataWay outbox, index
  checkpoints, segment reclamation and exclusive local management socket.
- Per-category outbox indexes, incremental status counters, bounded received-record
  caching and byte-limited batches; runtime corruption freezes acknowledgements.
- Legacy passive JSON/text values are preserved without response-envelope guessing.
- Local YAML, Zabbix YAML/JSON/XML exports, recursively linked template/API configuration,
  explicit host API selection, global plain macros/regular expressions, local host/item overlays,
  pinned source semantic profiles (partial version-dependent behavior).
- Recursive export auditing rejects unknown execution fields with object/source paths;
  API synchronization resolves templates linked independently by host prototypes.
  Multi-valued tags, groups and trends are retained.
- Optional embedded Web console with token authentication, private drafts, field-level
  editing, host/template-scoped rule editors, template binding and macro/tag forms,
  combined filters/paged lists, private preprocessing/LLD
  trials in real host macro contexts, unsaved-edit protection, local template change
  review, guarded publication, no-op rejection and rollback drafts; see
  [console setup](web-console.md). Single administrator; no RBAC or SSO yet.
- Structured migration compatibility report, field-level source/override chains,
  durable active inspection, guarded change previews, local/import hot reload,
  manual staging/SIGHUP, last-good fallback and explicit restart boundaries.
  Unchanged discovery graphs survive unrelated reloads; preview and commit share
  projection, retained graphs are validated, and pending plans track active revisions.
  See [the operator workflow](configuration-workflow.md).
- PCRE2, XPath, Duktape (isolated subprocess with deadline and heap budget), JSONPath
  paths/wildcards/unions/filters/slices/recursive queries/chained functions, unsupported-value handling and numeric conversion,
  arithmetic/change/throttle/string/range/CSV preprocessing, dependent items.
  CSV accepts a delimiter, a quote character and a header flag. With flag `0`, the
  first row is data and column keys start at `"1"`. Omitting the flag retains the
  existing YAML header default. See [Zabbix CSV to JSON](https://www.zabbix.com/documentation/7.4/en/manual/config/items/preprocessing/csv_to_json).
- LLD macro paths and boolean/PCRE2 filters, contextual macros, item/Trigger prototypes,
  ordered item/Trigger overrides, automatic lost-resource disable/rediscovery and deletion policies with correlated recovery; deterministic identities and unchanged discovery
  do not force configuration revisions. Discovery documents are not exported as events.
- Expression operators/Unknown, shifted history windows, last/first/avg/min/max/sum/count/countunique/change/diff/strlen/nodata,
  log metadata functions, nested string/math/aggregate functions,
  problem/recovery expressions, Unknown state, recursive trigger dependencies, NONE
  recovery mode, MULTIPLE problem associations and severity mapping, timer input.
  Windowed `diff` and `change` return Unknown until two samples are available.
  `nodata` checks for a sample in the requested window, including staged batch
  values, independently of the history aggregation row limit.
- Periodic calculated items, durable scheduling, compiled references and graph cycle
  validation. See [the semantic qualification report](template-semantics.md).
- Compiled foreach selection and vectors, group/item-tag filters, histogram functions,
  extended statistics/strings/bit operations, exact uint equality and hourly WAL trends.
  Calendar boundaries use the configured IANA timezone. Hourly trends include
  complete UTC buckets inside that local calendar period, including in zones
  with fractional UTC offsets. Zone data is bundled in the binary.
- Macro functions with source-version gates, nearest-template macro inheritance,
  local file/environment secrets and HashiCorp/CyberArk adapters. Unresolved masked
  secrets or ambiguous same-depth template macros require explicit local values.
- LLD host prototypes with linked-template compilation, groups, stable identities,
  inherited authentication and disable/rediscovery/deletion; item trends/tag overrides.
- Prometheus pattern/JSON preprocessing and XML-to-JSON; JavaScript HttpRequest,
  XML, crypto, logging/sleep and supplementary Unicode return conversion.
- Trigger tag recovery correlation and durable manual closure through the protected
  local CLI; open problem identities and tags survive restart.
- Typed Protobuf/gzip metrics and events, stable event IDs and fault correlation,
  retries, 413 splitting, failure retention and replay, ordering per problem stream
  across retry delays and quarantined problems. The console can configure/test DataWay
  and publish its target/credential reference/batch size without restart. Mock DataWay decodes real Points.

The [WAL v18 expansion](compatibility-expansion-20261108.md) adds per-interface SNMP recovery, directional Agent TLS, CRLs, numeric template-ID macro priority, reusable JavaScript bytecode/global state and 7.4 nested discovery. Bounded native and real-Agent validation is recorded there.

## Remaining implementation gates

- Complete nested discovery/host-prototype combinations, disabled-prototype lifecycle,
  nested removal timing and all lifecycle differences between source versions.
- Full function/parameter/typing coverage and long-window qualification;
  complete event macro locations and arbitrary concurrent history-batch timing equivalence for global correlation. Predictive/seasonal/STL functions and custom event names have bounded native comparisons.
- Full JSONPath type/escaping/combination qualification, remaining preprocessing
  boundaries, exhaustive JavaScript cache/helper/concurrency combinations, HTTP authentication qualification and RSA key variants.
- Full global-regexp Unicode/combination qualification, exports without numeric template IDs, complete built-in/time-format macros, real vault integration and semantic profiles.
- Export/import fidelity for every relevant configuration field; strict rejection of
  unknown execution fields prevents silent loss but does not implement those fields.
- Full exported-default/inheritance fidelity, template conflict profiles, complete
  changed-rule discovery recalculation and complete resource-removal event semantics.
- Full certificate expiry/revocation/cipher/version qualification beyond the tested CRL cases. Wrong trusted subject, unknown CA, missing client certificate,
  wrong PSK identity/secret and plaintext downgrade are tested; this is not the
  complete transport-security matrix.
- Dedup/config snapshot reclamation with in-flight safety, byte-based disk reservations,
  migration qualification and restore/upgrade tests. DataWay uses an explicitly confirmed
  global target policy, not per-record destination binding; queued retries/replay follow the
  newly applied target, and cross-workspace problem/recovery continuity is not guaranteed.
- Per-record failed-queue inspection and selective replay.
- Saturation admission by post-processing fanout, dataflow
  scheduling efficiency, health accounting and capacity qualification.

Unsupported operations that are recognized during validation are rejected. This is
not evidence that the missing capabilities have been implemented. Ordinary runtime
collection/preprocessing failures generate events; storage failures stop successful ACKs.

## Required evidence

- `make test`: focused regression tests with the Go race detector in OrbStack.
- `make check`: Go vet (static analysis, not runtime validation).
- `python3 scripts/agent-matrix.py`: official Linux Agent/Agent 2 version/transport
  matrix and mock DataWay receipt assertions; image digests are recorded in result.json.
  Latest matrix with dependent/calculated smoke checks: 90/90 passed.
- `python3 scripts/agent-deep.py`: real log/logrt rotation, configuration refresh,
  restart/cursor/reconnect qualification plus synthetic protocol/authentication
  boundary cases. See [the current investigation](agent-compatibility-20261107.md).
- Targeted official 6.0.49/7.0.32/7.4.16 semantic differential tests: PASSED;
  see [the current scoped report](template-completion-20261107.md).
- Full 6.0/7.0/7.4 native semantic qualification: NOT COMPLETE.
- Windows Agent/eventlog validation: NOT RUN; requires Windows.
- WAL boundary SIGKILL, incomplete-tail recovery and real ENOSPC recovery: PASSED.
- 24-hour soak and comprehensive crash/disk fault campaigns: NOT COMPLETE.
- amd64/arm64 builds and race tests: PASSED in OrbStack (amd64 emulated).
- arm64 and emulated amd64 non-root/read-only runtime image smoke: PASSED,
  including embedded assets and authenticated configuration/DataWay publication.
- Real DataWay is not required for this task: user explicitly selected a mock.

The [WAL v19 event/LLD expansion](event-correlation-lld-20261108.md) implements the six global correlation condition types and close-old/close-new operations, optional API sync and a dedicated console editor. It adds event-name/tag HOST.CONN/PORT and fixes disabled nested execution and discovered-host graph retention. This is bounded coverage; full compatibility remains false.

The [WAL v20 boundary expansion](correlation-edges-20261108.md) qualifies new-only-before-old correlation phases, old-problem claims within a shared input, item-bound Agent/SNMP interface IP/DNS macros and three-level 7.4 discovery with frozen ancestor fields, overrides, contextual item preprocessing and lost leaves. SQL query-plan tie winners, cross-input history batching and the full macro-location matrix remain unqualified.
