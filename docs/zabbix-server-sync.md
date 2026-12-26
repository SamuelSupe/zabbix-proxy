# 从 Zabbix Server 同步配置

控制台新增 **管理 → Zabbix Server**。一个网关配置一个 Server，兼容 6.0、7.0、7.4 的 Zabbix API。
Server 仅提供配置；网关独立采集 Agent/SNMP、执行已支持的模板规则并发送 DataWay。停止同步或 Server 暂时不可用，不会直接中止已经生效的采集。

## 配置流程

1. 启用“从 Zabbix Server 同步配置”，填写网关可访问的 Server 基础地址或完整 `api_jsonrpc.php` URL。
2. 输入 API Token。已保存凭据时留空沿用。可在“使用 Token 文件”中引用网关侧的普通文件或指向普通文件的符号链接。新 Token 私有保存（0600），应用前保留当前生效凭据。
3. 点击“连接并读取主机”，按名称搜索、勾选同步范围。已选主机显示为可移除的标签；搜索回车仅搜索，不会保存配置。列表最多展示 200 项；需要时展开“手动填写主机名称”。
4. 同步周期默认为 60s，在“更多设置”中修改，最短 1s。
5. 点击“保存并查看更改”，自动检查完整配置并显示影响；核对后点击“确认应用”。检查失败时，可“返回修改”，当前生效配置不受影响。

连接测试只检查版本及主机读取权限。发布预览还会递归读取关联模板，补齐全局宏、全局正则，并校验完整计算图；测试连接成功不等于模板迁移已通过。

支持的方法权限包括 `apiinfo.version`、`host.get`、`item.get`、`trigger.get`、`template.get`、`configuration.export`、`usermacro.get`（全局宏）、`regexp.get`。勾选“更多设置 → 同步全局事件关联规则”时还需 `correlation.get` 和关联条件所引用主机组的 `hostgroup.get` 权限。Token 所属用户还需要所选主机和模板的读取权限。全局 secret/vault 宏无法通过 API 取得明文时，仍需本地明确提供可执行的值。

普通检查项和 Trigger 使用原生主机对象 ID 建立持久身份，包括从模板继承的对象。升级后先在现有配置上同步一次，再进行模板解绑、替换或修改 key。解绑保留对象时接续历史和问题，清除并重建会分配新的运行身份。配置导出与身份列表不一致时拒绝应用，保留上次有效配置。[三版本对照](wal-retention-20261109.md)

对从模板继承的普通检查项，同步也读取主机上实际生效的启停、采集周期、历史和数值趋势保留期限，以及继承 Trigger 的启停。网关的本地模板和主机显式配置仍优先。导出文件只携带模板层定义时，主机级覆盖须通过 API 同步获取。[主机策略对照](agent-host-policy-20261109.md)

继承 LLD 规则的启停、周期、自定义过滤及丢失资源保留策略从 `discoveryrule.get` 补齐。7.x 同步禁用与删除两个策略，6.0 同步删除保留期。API Token 需能读取同步主机上的发现规则。本地模板与主机上显式写入的同名字段优先。[LLD 主机策略对照](lld-host-policy-20261109.md)

根 LLD 规则上的检查项、Trigger 和主机原型从 `itemprototype.get`、`triggerprototype.get` 和 `hostprototype.get` 补齐。主机直接新增的原型及其单独引用的模板也会进入候选配置。按原型实际引用，Token 还需读取对应主机组、接口、值映射和依赖 Trigger。网关按本地发现结果生成实例。

根 LLD 规则及其原型绑定 Zabbix 主机级原生 ID。保留式解绑、重新关联和同一原型改名时，发现实例可以继续使用已有身份、历史和问题。清除后同名重建会分配新身份，即使清除和重建发生在两次同步之间。旧网关升级后应先在原配置上成功同步一次，补录缺失的原生 ID，再执行解绑或重建。[LLD 身份对照](lld-lineage-20261109.md)

Zabbix 7.4 的嵌套 LLD 还需 `discoveryruleprototype.get` 权限。同步保留嵌套规则的父子关系、主机级启停和发现状态、自定义过滤及保留策略，并补齐主机直接添加的子规则和各类原型。覆盖规则引用的模板也会递归读取。网关只读取原型定义，在本地生成实例。保留式解绑沿用已有嵌套实例的身份，删除原型会在配置生效时清理对应分支。[7.4 原生对照](lld-nested-sync-20261109.md)

同步也会读取继承原型在所选主机上的实际设置。检查项原型包括启停、是否发现、周期、历史及趋势保留期限和标签。Trigger 原型包括启停、是否发现、严重程度、事件名称、事件模式、标签和依赖。主机原型包括启停和是否发现。网关以原型启停作为新实例的初始状态。重新发现已有实例时继续使用实例自身的启停状态，因失联被 LLD 自动禁用的实例会恢复。周期、严重度等其他变更在重新发现时应用。本地显式字段和本地替换的主机原型列表仍按现有合并规则优先。[原型策略与刷新对照](lld-prototype-policy-20261109.md)

7.x 的失联删除策略会保留手动禁用及创建时禁用的实例。父规则或被引用检查项删除时，会一并清理相关依赖对象。6.0 的失联到期删除继续适用原来的行为。[LLD 状态与回收](lld-status-refresh-20261109.md)

刷新保留的发现实例会继续沿用失联起点。同步更改延迟后，在该规则处理下一次有效发现时，按现行规则的期限和原起点判断是否到期。[LLD 回收时机](lld-reclamation-20261110.md)

地址只允许 http(s)，不接受 URL 内的凭据、查询参数或 fragment。页面不会跳过 TLS 证书验证。自签名 CA 需由部署环境信任。

## 读取、确认与生效

页面顶部显示生效来源及“同步最新配置”；检查和生效时间收在“同步状态”，待应用提示及错误仍保持可见。未应用设置由底层草稿隔离，但日常操作不需要额外管理草稿。

- `reload_mode: manual`：周期性读取最新配置，通过校验后标记待确认；采集继续使用原版本，直到人工预览并发布。
- `reload_mode: auto`：周期性读取后，通过完整校验的配置自动切换。
- “同步最新配置”始终生成一次可审阅的发布计划，不直接发布。存在已保存更改或未保存表单时，先处理这些更改，避免混淆同步范围。

`reload_mode` 延续原有部署设置，是需要重启的启动字段；此页面不会隐式改变该策略。连接地址、主机范围、周期及 Token 引用可按原有发布流程热更新。

首次启用同步或修改周期后，后台按新配置安排下一次读取。v1.0.1 发布包首次通过控制台启用同步后，可能需要重启才能开始后台轮询。本轮修复后，已运行的网关会自行启动轮询。

API 中断、权限不足、选定主机缺失、关联模板不完整或计算图失败时，保留上次有效配置。不能将失败或不完整结果当成删除指令。即使先前测试连接通过，后续权限和配置变化仍需经过每次校验。

## 配置合并和禁用

主机按技术名称、检查项按完整 Key 合并。API 为基础来源，本地导入和本地显式字段继续优先；未声明字段保留继承。单独禁用本地对象使用 `enabled: false`。

关闭同步并保存时只修改草稿。发布预览会列出失去 API 来源的对象：仅存在于 Server 的对象可能被移除；仍有完整本地定义的对象继续保留。依赖缺失时阻止发布。回滚同样先恢复到草稿、再确认发布。

新 Token 位于主配置目录下的 `.console-secrets/zabbix-*.token`；配置只保存引用，网页不回显 Token，也不写浏览器本地存储。旧文件不自动删除，以保留运行中的引用及回滚能力。直接修改已引用的外部 Token 文件会在下次读取时生效，界面操作使用新文件引用隔离草稿和运行状态。

YAML 等价配置：

```yaml
reload_mode: manual
zabbix_api:
  url: https://zabbix.example.com/zabbix/api_jsonrpc.php
  token_file: secrets/zabbix-api.token
  hosts:
    - linux-production-01
    - core-switch
  interval: 60s
  sync_correlations: false # 显式开启才读取全局关联规则
```

文件配置的 `url` 需要完整 API 端点；页面接受基础地址并在保存时补齐端点。单独编辑某个导入对象并不会写回原 Zabbix Server。

## 验证边界

配置 API 及控制台的行为回归覆盖：三版本认证格式、版本发现不携带凭据、主机搜索和列表上限、错误信息脱敏、凭据草稿隔离、0600 文件权限、本地字段优先、来源变更预览、发布、源故障保留上次有效配置和禁用同步。

同时修复了来源映射中的顺序问题：模板的 `name` 与 `template` 等输入映射到同一字段时，先前可能随机选择来源，造成相同配置偶尔出现不同预览签名。现在按确定顺序保留来源，重复读取不再因该问题误判为过期。发布的版本校验仍保留，真实配置变化会使旧计划失效。

原生端到端复现：

```sh
make dev-image
make build
python3 scripts/zabbix-sync-qualification.py --version 7.4 --keep
# 另行运行其他版本时使用不同的子网及控制台端口
python3 scripts/zabbix-sync-qualification.py --version 7.0 --subnet 172.29.253.0/24 --console-port 18097
python3 scripts/zabbix-sync-qualification.py --version 6.0 --subnet 172.29.254.0/24 --console-port 18098
```

脚本使用隔离的官方 Server/Web 和 PostgreSQL，验证真实 API、模板递归、本地覆盖、定时暂存、手动刷新、受保护发布、Server 中断恢复及网关重启。`--keep` 保留环境供 Chrome 验证，结果位于 `test-results/server-sync-*/`。API 同步成功不代表全部模板语义兼容；整体缺口见 [兼容清单](compatibility.md)。


## 本次实际验证（2026-11-07）

| 验证 | 结果与证据 |
| --- | --- |
| 官方 Server / Web | 6.0.49、7.0.32、7.4.16 均通过；`test-results/server-sync-{6.0,7.0,7.4}-20261107-183144/result.json`，镜像固定摘要 |
| 原生 API 行为 | 连接/搜索、递归模板、限定主机、本地覆盖、凭据草稿隔离、变更预览、定时暂存、显式发布、故障保留及恢复、WAL 重启均通过；未变更刷新不产生待发布状态 |
| 本机 Chrome | 独立菜单、连接配置、真实主机搜索及跨搜索保留勾选、保存/预览/发布、无变更刷新、错误凭据及重置通过；控制台 error/warn 为空；`test-results/server-sync-7.4-20261107-182057/console-result.json` 及截图 |
| Go 与前端回归 | Linux arm64、amd64 的全量 `go test -race ./...`、`go vet ./...` 通过；前端配置模型 8 项通过 |
| 打包镜像 | `package-20261107-183602-17513`（arm64）、`package-20261107-183602-17512`（amd64）通过：UID 10001、只读根、真实 SNMP、嵌入控制台鉴权/发布及私有 DataWay 凭据 |

Linux 验证使用 OrbStack；amd64 为跨架构仿真。Chrome 验证桌面 1512×805，未验证移动端。本次使用隔离的官方 Zabbix Server，未连接用户的生产 Server；DataWay 使用用户允许的模拟服务。模板全量语义、Windows、硬件设备及长时间容量验收仍按各自兼容报告记录，不能由本次配置同步验证替代。

源码、两种架构二进制、镜像、校验和与验证副本位于 `dist/server-sync/`。现有演示环境更新后仍使用原来的本地配置（v5）及 DataWay 目标，未为其启用测试 Server。

2026-11-08 后续增强见 [兼容扩展报告](compatibility-expansion-20261108.md)：SNMP 接口故障/恢复、Agent 双向 TLS 与 CRL、模板来源 ID 宏优先级、JavaScript 复用及 7.4 嵌套发现。主机编辑器将“连接到 Agent”与“允许 Agent 连接”分开；旧 transport 仍兼容。API 同步补齐模板 ID 与主机 TLS 标志；PSK 密钥及不可读的身份仍需本地配置。更早的缺口/版本号是历史记录，以本轮明确验证范围为准。

事件关联按名称合并，本地显式字段优先。状态使用 `0/ENABLED`、`1/DISABLED`，本地未声明不表示禁用。关联条件与操作分别作为一个完整字段覆盖，单独覆盖状态可继承源条件与操作。根级 `correlations: []` 显式清空 API 规则；控制台“移除本地定义”恢复 Server 来源。配置导出不包含 Server 全局关联，文件模板导入不能代替 API 或本地 `correlations` 配置。API 关联读取最多 1000 条；超限、重复 ID、主机组不可读会使本次候选失败，保留上次有效配置。全局规则只处理网关所选主机产生的问题，不能关闭原 Server 或未同步主机的问题。详见 [本轮报告](event-correlation-lld-20261108.md)。

## 试运行阶段双写回 Zabbix Server（`zabbix_forward`）

为便于试运行阶段保留原有 Zabbix Server，网关支持独立可热更新开关 `zabbix_forward`（也可在控制台 **管理 → Zabbix Server → 双写回 Zabbix Server（试运行）** 中开关、测试连通性并预览发布）。

注意区分网关内两类 Zabbix Server 转发能力：

| 配置项 | 协议与定位 | 队列与目标要求 |
| --- | --- | --- |
| `dataway.zabbix_server`（v1.1.0） | Zabbix Sender 协议，持久化指标输出通道 | 独立输出 WAL（共享 `max_pending`）；覆盖 Agent/SNMP/HTTP Stream 的预处理前原始数值，要求目标 Server 上存在同名主机与 **Trapper** 监控项。 |
| `zabbix_forward`（v1.2.0） | Zabbix Active Agent 协议，试运行阶段异步双写 | 独立非阻塞有界内存队列；将已确认的 Active Agent `agent data` 与 `active check heartbeat` 异步回写原 Server，**无需新建 Proxy 或改建 Trapper**。 |

`zabbix_forward` 关键边界：

- **协议与零改造边界**：使用 Zabbix Active Agent 协议将网关已确认的 `agent data` 与 `active check heartbeat` 异步转发回原 Zabbix Server 的 Trapper 端口（默认 `10051`），无需在原 Server 新建 Proxy 或修改主机归属；Passive Agent / SNMP / ICMP 仍由原 Server 自行采集。
- **跨版本兼容（6.0 / 7.0 / 7.4）**：转发时剥离网关本地 `itemid`，统一按 `host` + `OriginalKey`（保留用户宏、已展开 LLD 宏）发送，兼容静态与 LLD 发现的 Active 监控项；自动跳过网关为 DataWay 注入的 `HostObjectItem` 合成项；遇 Zabbix 6.0 返回 `active check heartbeat` 不支持时自动停用心跳转发且不计入错误。
- **故障隔离与有界内存**：双写使用独立的异步有界内存队列（按主机保序、单主机串行防乱序、全局同时受 `max_queue` 条数上限与 `32 MiB` 总字节上限约束、单批上限 `4 MiB`、满队淘汰最旧条目、空闲主机队列 `10m` 回收、失败指数退避最多重试 4 次且退避上限 `30s`），在向 Agent 返回 ACK 后非阻塞入队；原 Server 宕机、超时或拒绝时绝不阻塞 Agent 响应、主 WAL、DataWay 投递或 `/readyz`。
- **安全约束与 TLS 校验**：控制台连通性探测仅允许当前生效地址或 `console.probe_urls` 中显式授权的 `host:port` / `tcp://host:port`；`tls_mode: psk` 使用的 `psk_file` 须来自服务端已有配置；`tls_mode: cert` 按 `zabbix_forward.address` 校验服务端证书主机名/IP SAN 与 SNI，`tls_mode: host` 的证书分支按主机配置的 `subject` / `issuer` 校验对端证书身份（未设置 `subject` 时回退为主机名/IP SAN 与 SNI 校验）。
- **可观测性**：`GET /metrics` 暴露 `zabbix_proxy_forward_enabled`、`zabbix_proxy_forward_queued`、`zabbix_proxy_forward_sent_total`、`zabbix_proxy_forward_rejected_total`、`zabbix_proxy_forward_dropped_total`、`zabbix_proxy_forward_failed_total`、`zabbix_proxy_forward_errors_total`、`zabbix_proxy_forward_heartbeats_sent_total`；`zabbix-proxy status` 与控制台状态接口同步展示 `zabbix_forward` 运行状态。

YAML 示例：

```yaml
zabbix_forward:
  enabled: true
  address: 192.168.1.10:10051
  timeout: 5s
  max_queue: 10000
  batch: 250
  workers: 4
  forward_heartbeat: true
  tls_mode: unencrypted # unencrypted | host | psk | cert
  hosts: []             # 可选主机白名单；留空转发全部 Active Agent 主机
```
