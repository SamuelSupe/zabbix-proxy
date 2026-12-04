# zabbix-proxy

[文档站（简体中文 / English） · Documentation site](docs-site/README.md)

Go gateway for existing Zabbix Agent/Agent 2 and direct SNMP v1/v2c/v3 collection and ICMP reachability checks, forwarding metrics, logs, events and HOST objects to
DataWay. See the [Linux deployment guide](docs/linux-deployment.md) and [GitLab releases](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/releases) for arm64 and amd64 packages. Predictive functions, seasonal baselines, STL anomaly rates and event macros are described in
[the latest execution report](docs/preprocessing-state-20261108.md). See [the compatibility and release gates](docs/compatibility.md).

本轮补齐函数契约、逐样本时序、API 检查项身份和运行验收，见 [四项兼容补齐报告](docs/sequence-closure-20261109.md)。

WAL v25 增加收件去重压缩、旧配置和稀疏历史段回收，API 同步也会绑定继承检查项和 Trigger 的原生身份。升级和验收见 [WAL 回收与继承身份](docs/wal-retention-20261109.md)。

Agent 接收和被动轮询按配置修订复用已解码的快照，API 同步保留继承项在主机上的采集与启停策略。对照与性能数据见 [Agent 接收及主机策略](docs/agent-host-policy-20261109.md)。

主动配置下发批量读取日志游标，API 同步补齐继承 LLD 的主机级过滤和保留策略。[本轮验收](docs/lld-host-policy-20261109.md)

API 同步支持主机直接新增的检查项、Trigger 和主机原型，7.4 扩展到嵌套 LLD。按原生身份处理模板解绑保留、重新关联和清除重建。[根规则](docs/lld-lineage-20261109.md) · [嵌套规则](docs/lld-nested-sync-20261109.md)

API 同步还会读取继承检查项、Trigger 和主机原型的主机级覆盖。配置刷新保留已发现主机时使用名称索引，已知原生 ID 的同名替换使用新的运行身份。[原型策略与刷新对照](docs/lld-prototype-policy-20261109.md)

LLD 重新发现保留已有检查项、Trigger 和发现主机的启停状态，并恢复因失联自动禁用的对象。同一规则下一次有效发现时判断禁用和删除。计时从实例最后一次成功发现起算，普通期限最晚为 2038 年 1 月 1 日 00:00:00 UTC。[三版本回收对照](docs/lld-reclamation-20261110.md)

复杂 LLD 过滤、覆盖、上下文宏与多级依赖的本轮修复及原生证据见 [复杂模板组合对照报告](docs/complex-template-combinations-20261109.md)。WAL 仍为 v24，完整兼容状态未改变。

## Build and test

Linux is the supported runtime. On macOS, run in OrbStack:

```sh
make dev-image
make test
make check
make build
```

Run `make release VERSION=v0.1.0` from a committed source tree to package both Linux architectures and produce SHA-256 checksums.

The build uses Go 1.26, OpenSSL, libcurl, PCRE2, libxml2, Duktape, Net-SNMP and Guance
`cliutils/point`. `bin/zabbix-proxy` and `bin/mock-dataway` are Linux executables
for the container architecture. No services or public endpoints are installed by
these commands. `make image` packages the locally built binaries and required
runtime libraries into `zabbix-proxy:dev`; it does not download Go modules again
during image packaging. Build and package for the same container architecture.

SNMP has a separate **数据采集 → SNMP** console menu. See [SNMP setup and qualification](docs/snmp.md) and [the configuration example](examples/snmp.yaml).

集群部署使用 `run-cluster`。Agent 通过四层 LB 接入任意节点，各监控域使用独立盘上的同步主备 WAL。静态分配、入口认证和故障接管见 [主备部署说明](docs/shared-nothing-ha.md)。

The console can configure a single Zabbix Server as a configuration source under **管理 → Zabbix Server**. Connection settings use save, automatic change review and explicit apply. See [setup and synchronization behavior](docs/zabbix-server-sync.md).

## Bundled official templates

浏览器能够访问 GitHub 官方仓库 API 和模板下载地址时，控制台在「模板」页显示「模板市场」。市场支持按 Agent 大版本和关键词选择模板。「导入配置」单独用于本地文件或粘贴内容。目录清单在
`templates/catalog.json`，分别记录 Agent 大版本、导出格式、模板名称、离线文件和固定版本的 GitHub 来源。
5.x 提供项目维护的被动 Linux 基础模板（采用 Proxy 支持的 6.0 导出格式），
6.x 和 7.x 提供对应 LTS 的官方 Linux、Windows 被动 Agent 模板。通用 SNMP 模板仍可从文件导入。
页面在浏览器中读取固定提交的 GitHub 文件并核对内置副本；离线用户可通过「导入配置」读取发布包内的模板文件。
导入前可预览，目录模板的名称带 Agent 版本，发布后在主机上绑定对应名称。
选择大版本不会升级 Agent，也不会替换已绑定的模板。同一主机绑定不同导出版本的模板时需显式指定执行语义版本。

The `templates/official/7.0/` directory contains pinned Zabbix 7.0 Linux,
Windows and generic SNMP exports. They are available in release packages and
at `/opt/zabbix-proxy/templates/` in the container image. They are not enabled
automatically; import and bind a template to the target host explicitly. Agent
version and device prerequisites still apply. See
[template provenance and example](templates/official/7.0/README.md).

## Run with the mock DataWay

`examples/proxy.yaml` includes active metrics, a text item and a Trigger. Paths are
relative to the configuration file. Replace the host name and allowed agent IPs.
The example token is only for the mock; it is not a real workspace credential.

Inside the development container, run the two commands in separate shells:

```sh
./bin/mock-dataway -listen 127.0.0.1:8080 -output /src/var/receipts.jsonl
./bin/zabbix-proxy run -config examples/proxy.yaml
```

Create `/src/var` before launching the mock. Configure an existing agent:

```ini
Hostname=demo-agent
ServerActive=<gateway-address>:10051
```

For passive checks also add the gateway to the Agent's `Server` allowlist and add
`address: agent-address:10050` plus `mode: passive` to the host/item configuration.
The CLI supports:

```sh
zabbix-proxy check-config -config /etc/zabbix-proxy/proxy.yaml
zabbix-proxy inspect-config -config /etc/zabbix-proxy/proxy.yaml
zabbix-proxy compatibility-report -config /etc/zabbix-proxy/proxy.yaml -format text
zabbix-proxy inspect-config -active -state-dir /var/lib/zabbix-proxy/state
zabbix-proxy preview-config -config /etc/zabbix-proxy/candidate.yaml -state-dir /var/lib/zabbix-proxy/state
zabbix-proxy reload-config -config /etc/zabbix-proxy/proxy.yaml -expected-hash 'PLAN_HASH'
zabbix-proxy status -config /etc/zabbix-proxy/proxy.yaml
zabbix-proxy replay-failed -config /etc/zabbix-proxy/proxy.yaml
zabbix-proxy problems -config /etc/zabbix-proxy/proxy.yaml
zabbix-proxy close-problem -config /etc/zabbix-proxy/proxy.yaml -host HOST -trigger TRIGGER_ID -fault DF_FAULT_ID
```

The admin listener defaults to loopback on port 10052, serving `/healthz`, `/readyz`
and `/metrics`. Keep it on a trusted interface. `status` and `replay-failed` use a
0600 Unix socket in `state_dir` while the service is running; offline operations
must acquire the same exclusive writer lock. Report and preview commands redact
credentials, macro values and item-key parameters. Reports distinguish a runnable
configuration from full Zabbix compatibility; the latter is not yet achieved.
See [the operator configuration workflow](docs/configuration-workflow.md).

## Web console

The optional embedded console provides host/template/item/discovery/Trigger editing,
private preprocessing and LLD trials, guarded preview/publication, field provenance,
release records, rollback drafts and on-demand diagnostics. Host/template-scoped rule navigation,
compact filters, pagination for large lists and contextual details keep configuration
work focused. Template rules reuse the item/discovery/Trigger editors, with checkbox
template bindings and editable macro/tag rows. Editors separate unsaved forms from
persisted drafts; publication shows local template changes as well as host impact,
and rejects unchanged configurations without creating release records. The DataWay page
configures the target, existing token file or a new private credential, batch size,
and real metric/event test writes. Enable `console.enabled` with
an administrator `token_file`, then open `/console/` on the admin listener. It has
one administrator and uses same-origin signed-cookie sessions. See
[console setup and publishing permissions](docs/web-console.md) and
[the local demo configuration](examples/console.yaml). Run `make web` after frontend
changes; checked-in embedded assets let normal Go builds run without Node.js.

## Configuration

Local hosts overlay API hosts by technical `host` name, items by complete `key`.
API definitions are overlaid by imports in list order, then by explicitly declared
local fields. Empty lists/strings and numeric zero can explicitly override fields;
`enabled: false` disables an item. Field-level winning and overridden sources are
available through inspect-config.
Template inheritance and macro substitution happen before the snapshot is activated.
Source refresh failures retain the durable snapshot. Local YAML/import changes
are watched every second. `reload_mode: auto` applies valid changes; `manual` stages
them for reload-config or SIGHUP. Unchanged discovery rules retain their instances
through unrelated reloads; previews show retained/reset counts and reject conflicts.
Pending plans become stale when the active graph revision changes.
Bootstrap changes require restart. DataWay URL, token-file reference and batch size
can be published without restart; unacknowledged backlog and replayed failures use
the new target. The console requires explicit confirmation for destination/auth
changes, and can send one metric and one event to test the form configuration.
API access is read-only.

```yaml
imports:
  - templates/linux.yaml
zabbix_api:
  url: https://zabbix.example/api_jsonrpc.php
  token_file: secrets/zabbix-token
  hosts: [server-01, server-02]
  interval: 60s
```

Each imported/API host still needs local authentication configuration. TLS-PSK:

```yaml
hosts:
  - host: server-01
    transport: psk
    psk_identity: server-01-key
    psk_file: secrets/server-01.psk
```

Use the same hex key and identity in Agent `TLSPSKFile`/`TLSPSKIdentity`, with
`TLSConnect=psk` and (for passive checks) `TLSAccept=psk`. Certificates use global
`tls: {ca: ..., cert: ..., key: ...}` and per-host `transport: cert`, `subject`
and optional `issuer`. Names use OpenSSL RFC2253 DN formatting. Authenticate
hosts explicitly; plaintext has no cryptographic identity and requires `allowed_ips`.

PSK supports TLS 1.2 and TLS 1.3 with SHA256 suites (AES-128-GCM and
ChaCha20-Poly1305). The listener can accept certificates and PSK together without
losing the authenticated PSK identity. PSK paths must resolve to regular files.
The standalone listener shares a PSK directory across handshakes for up to one
second per configuration snapshot. Agent requests recheck the current host key.
An unreadable or invalid key affects only the hosts using it. After the TLS handshake,
the gateway verifies the authenticated key against the host named in the request.
See the [qualification and Windows procedure](docs/compatibility-extension-20261107.md).

## Delivery contract

Storage uses a local checksummed, segmented WAL, with no SQL database dependency.
Configure `state_dir: /var/lib/zabbix-proxy/state`; this replaces the earlier
`database` option. See [WAL durability, recovery and migration](docs/storage.md).

Accepted samples are transactionally persisted before success ACK. Conversion uses
the stored configuration revision. Unknown/disabled item failures are reported in
Zabbix's processed/failed counts. A storage failure rejects the whole uncommitted
batch. Duplicate session/value IDs are counted as accepted without re-enqueueing.

Numeric samples use the item key prefix before the first dot as the measurement,
and the key plus nonempty parameters as the field. For example,
`system.cpu.load[all,avg1]` becomes measurement `system`, field
`system.cpu.load.all.avg1`. Discovery prototype parameters containing LLD
macros become tags: `net.if.in[{#IFNAME},bytes]` discovered as
`net.if.in[eth0,bytes]` becomes measurement `net`, field `net.if.in.bytes`
and tag `ifname=eth0`. The full actual key remains in the `item_key` tag.
Quoted and nested parameters are parsed as a single parameter. Empty parameters
are skipped. Host/item tags take precedence over discovered tags; explicit
`measurement` and `field` settings override the generated names. Numeric types
and capture timestamps are retained. Identity tags `host` and `item_key` take
priority when tag limits apply. An `item_key` longer than 1024 bytes uses a
UTF-8 prefix and a hash suffix. Do not place secrets in keys or labels.

This changes the default output schema. Pending inputs use the new naming when
processed, while already encoded outbox entries keep their original names.
Existing dashboards and queries may need updates; explicit per-item names can
retain a previous schema.

Do not put credentials in item keys or labels. Every `log` item (including SNMP Trap)
uses `/v1/write/logging` with `message`; `text`/`string` use keyevent `df_message`.
Log `source` is the point name and `service` is a scalar tag. Both are configurable
in the item editor or discovery prototype JSON and support macros. See [routing, precedence and migration](docs/logging-output-20261108.md)
and [the example](examples/logging-output.yaml). Collection failures and Trigger
transitions remain correlated keyevents, including failures of log items.

DataWay receives Protobuf/gzip on `/v1/write/metric`, `/v1/write/logging` and
`/v1/write/keyevent` and `/v1/write/object`, with independent senders. Tokens
are read from a file at send time and are not placed in queue payloads or HTTP error
logs. HTTP acceptance (including `dataway.cached`) is distinct from final ingestion.
Delivery is at least once: an accepted request with a lost response can be replayed.

The outbox retains rejected points, so inspect `status` and logs before replaying.
HTTP 400/413/422 batches are reduced to isolate rejected points without quarantining
healthy neighbors; 401/403 and transient failures retain their pause/retry behavior.
Batches are limited by both item count and 8 MiB of uncompressed Protobuf; an
oversized single point is sent alone. Independent output WALs under `state_dir/outbox/{metric,logging,keyevent,object}` retain
payloads and delivery state; a coordinated checkpoint preserves atomic computation.
See [channel durability and v13 migration](docs/output-channels-20261108.md) and
[the runtime regression and performance results](docs/runtime-regressions.md).
Per-category ordered indexes avoid scanning
another category's backlog. Legacy passive check responses preserve JSON text
as item content.
Passive polling first negotiates the 7.x JSON protocol with the item's timeout,
and falls back to the legacy key protocol for 6.0. Old interfaces are reprobed
hourly; changing their configured address or identity starts fresh negotiation.
An Agent 2 JSON result without a value is skipped, rather than becoming a zero
sample or a collection recovery. Native TLS honors the absolute connection deadline.
The current quota is a record-count admission bound, not a disk-byte or output-fanout
bound. Snapshots and dedup keys are retained; long-term reclamation remains a release
gate. A destination change retargets unacknowledged backlog and future data; the
console requires confirmation of that impact before applying it.

## Official-agent checks

```sh
# Pull the corresponding official images before running.
python3 scripts/agent-matrix.py --seconds 120
# Stateful log/rotation, refresh, reconnect and authentication qualification:
python3 scripts/agent-deep.py
python3 scripts/wal-recovery.py
# After make image:
python3 scripts/packaged-smoke.py --image zabbix-proxy:dev
```

The script creates only its own isolated Docker network/containers, records image
digests, requires real metric/text receipts, and removes its containers afterward.
`--subnet` can select a free test subnet if Docker's default pools are exhausted.
Artifacts are in `test-results/`; transient startup failures remain in those logs.
No test result should be described as full Zabbix semantic compatibility.

Current execution evidence is recorded in [the validation report](docs/validation.md).
The latest real-Agent investigation and fixes are described in
[the deep compatibility report](docs/agent-compatibility-20261107.md).

## Linux deployment examples

The binaries are dynamically linked. Debian Bookworm runtime packages are
`ca-certificates libssl3 libcurl4 libpcre2-8-0 libxml2 libduktape207 libsnmp40 iputils-ping`; the Docker image
installs these and runs as UID 10001. Mount a writable persistent `state_dir`
owned by that UID and a readable configuration/token directory.

For systemd, see `deploy/zabbix-proxy.service`. Create the `zabbix-proxy` service
account, place the binary in `/usr/local/bin`, and set the service configuration's
`state_dir` to `/var/lib/zabbix-proxy/state`. The unit's write restrictions only
allow `/var/lib/zabbix-proxy`; the relative development example path is unsuitable
when copied unchanged under `/etc`. Review host authentication and listen addresses
before starting the service. Nothing in the build installs or starts the unit.

The first optimization round and measured limits are documented in [the optimization report](docs/optimization-round1.md).

Agent template execution includes contextual macros, LLD filters/macro paths,
item and Trigger prototypes, ordered overrides, periodic calculated items and
recursive Trigger dependencies. JSONPath supports filters, slices, recursive
queries and chained aggregate functions. See the
[execution semantics and native comparison](docs/template-semantics.md) and
[Linux configuration example](examples/template-semantics.yaml). Foreach, trends,
host prototypes, secret references, JavaScript extensions and tag/manual event
lifecycles are described in the [latest completion report](docs/template-completion-20261107.md).
Multi-valued tags, compiled event names, custom collection intervals and LLD host overrides
are described in the [configuration coverage report](docs/configuration-coverage-20261107.md).
Host inventory, linked fields, display units/value maps and inventory event tags are described in the
[configuration compatibility report](docs/configuration-inventory-20261108.md) and
[configuration example](examples/inventory.yaml). Passive Agent availability and the six real-Agent official Linux template runs are described in the
[availability report](docs/passive-agent-availability-20261108.md). Multiple Agent interfaces and item/prototype bindings are covered by the
[interface report](docs/agent-interfaces-20261108.md) and [example](examples/agent-interfaces.yaml). The [compatibility expansion report](docs/compatibility-expansion-20261108.md) covers SNMP recovery, directional TLS/CRL, template-ID macro precedence, reusable JavaScript and 7.4 nested discovery. The [event correlation and nested LLD report](docs/event-correlation-lld-20261108.md) covers six global correlation conditions, local/API/UI configuration, event connection macros and nested lifecycle fixes. See the [example](examples/event-correlation.yaml). The [correlation phases and macro boundary report](docs/correlation-edges-20261108.md) adds phased rule execution, separate interface IP/DNS and ancestor macro freezing in nested prototypes. The [host graph and macro inheritance report](docs/host-graph-20261108.md) adds direct-owner macro inheritance, non-destructive template publication and multi-level host lifecycle comparison. See the [host graph example](examples/host-graph.yaml). The [rename, unlink and override report](docs/host-mutations-20261109.md) extends stable-ID host lifecycle handling and nested discovery qualification. The [configuration mutation matrix](docs/configuration-matrix-20261109.md) adds cyclic renames, API host prototype identities, incremental LLD edits and template-link conflict handling. See the [LLD edit example](examples/lld-updates.yaml). The [identity and lifecycle closure](docs/identity-closure-20261109.md) adds native item/trigger prototype IDs, tracked API selections through rename, explicit offline migration and durable discovered status overrides. Checkpoint state upgrades to version 24 before accepting new transactions; back up the state directory
before upgrade and use its matching backup for rollback to an old binary.

The latest scheduling, poison-batch isolation, shutdown and measured history-query
improvements are documented in [the stability report](docs/stability-20261107.md).
The subsequent [deep optimization report](docs/deep-optimization-20261107.md) covers
indexed history/admission, pinned processing snapshots, timer coalescing,
same-timestamp Trigger evaluation, typed trials, large trends and Retry-After boundaries.

Agent hosts also publish DataKit-compatible `HOST` objects through an independent object WAL. Standard Agent checks are supplemented automatically by default; configure `host_objects.enabled` / `interval` as needed. See [fields, collection and v14 migration](docs/host-object-20261108.md) and [the example](examples/host-object.yaml).

SNMP endpoints publish DataKit-compatible `snmp_object` device inventory through the object WAL. Configure the interval, namespace and collection switch in `snmp_objects`. [SNMP device objects](docs/snmp.md#网络设备对象)
