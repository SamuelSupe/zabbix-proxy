# SNMP 采集与独立控制台

网关现在直接采集 SNMP，运行时不依赖 Zabbix Server 或 Agent。SNMP 与 Agent 共用配置编译、历史、模板计算和本地 WAL；数值进入 DataWay metric；所有 log 类型（含 Trap）进入 logging；普通文本、采集异常和 Trigger 进入 keyevent。日志 source/service 可在检查项及原型中配置，详见 [日志输出](logging-output-20261108.md)。SQLite 没有重新引入。

## 界面入口

从 **数据采集 → SNMP** 进入独立设备列表，可导入 Zabbix 配置、新建设备、编辑接口、关联模板、管理宏和标签。
SNMP 接口表单已从“主机”编辑页移除；纯 SNMP 设备不再列入 Agent 主机列表。混合设备可在两个入口管理各自的连接，底层技术名称和配置身份保持一致。

选择设备后，可进入该设备的检查项、发现规则和 Trigger。检查项支持 SNMP agent、SNMP trap、OID、接口引用、周期、超时及预处理。
“从设备采集并测试”使用草稿接口和真实只读请求，随后在独立状态中执行预处理，不写入正式队列、历史或 DataWay。模板试跑必须选择实际设备上下文。

修改先保存，再到“配置更改”查看自动检查的影响并确认应用。设备接口、采集规则、宏及凭据引用可热更新。Community、认证口令和加密口令从表单保存时写入新的 `.console-secrets/snmp-*.secret` 文件（0600）；保存草稿不会替换运行中使用的文件。目录中未引用的旧密钥文件不自动删除。

底层 YAML 保留 `hosts[].snmp_interfaces`，因此已有 Zabbix 导入、本地覆盖、item ID 和历史引用无需迁移。独立菜单不另建一套设备身份。

## 配置与采集

完整示例见 [examples/snmp.yaml](../examples/snmp.yaml)。最小配置：

```yaml
hosts:
  - host: core-switch
    snmp_interfaces:
      - id: snmp1
        main: true
        address: 192.0.2.20:161
        version: 2c
        community_file: secrets/switch-community
        max_repetitions: 10
        combined_requests: true
        retries: 1
    items:
      - key: system.uptime
        mode: snmp
        snmp_oid: sysUpTime.0
        value_type: uint
        delay: 30s
        timeout: 3s
```

设备地址为 `IP:port`、`DNS:port` 或 `[IPv6]:port`；默认 UDP，可配置 `transport: tcp`。主接口用于未显式设置 `snmp_interface` 的检查项；多个接口必须具有不同 ID，最多一个主接口。显式引用不存在的接口会阻止发布，不会回退到另一设备。纯 SNMP 设备无需 Agent 的 `allowed_ips`。

通用网络设备与 Cisco IOS 模板中的三个默认 ICMP 简单检查由网关执行。导入时保留接口引用；本地检查使用 `mode: icmp`，可通过 `icmp_interface` 指定接口。没有指定时优先使用主 Agent 接口，再使用主 SNMP 接口。每轮发送三个 ICMP Echo。至少一个应答时 `icmpping` 为 1，`icmppingloss` 给出丢包百分比，`icmppingsec` 给出应答的平均往返秒数。全部丢包时三项分别为 0、100、0。命令缺失、权限不足、DNS 解析失败会产生采集错误。当前支持裸键和空参数列表，带目标或包数等自定义参数的简单检查会在导入时提示原因。Linux 依赖见 [部署说明](linux-deployment.md)。

支持 SNMPv1、v2c、v3。v3 配置示例：

```yaml
version: '3'
security_name: monitor
security_level: authPriv
auth_protocol: SHA256
auth_passphrase_file: secrets/snmp-auth
priv_protocol: AES128
priv_passphrase_file: secrets/snmp-priv
context_name: ''
```

安全级别包括 noAuthNoPriv、authNoPriv、authPriv。认证协议包括 MD5、SHA1、SHA224、SHA256、SHA384、SHA512；加密协议包括 DES、AES128、AES192、AES256、AES192C、AES256C。认证及加密口令至少 8 字节。内联凭据用于兼容原始导出。凭据文件应为私有普通文件，也可使用指向普通文件的符号链接。文件变化在下一次读取时生效，界面发布则使用新文件引用。

| OID 形式 | 行为 |
| --- | --- |
| `1.3.6.1.2.1.1.3.0` / `sysUpTime.0` | 普通 GET；同接口、同超时的普通 OID 可合并，响应过大时拆分 |
| `get[OID]` | 单 OID GET，适用于 7.0/7.4 配置语义 |
| `walk[OID,...]` | v2c/v3 GETBULK，v1 GETNEXT；多根输出按请求顺序连接，无末尾额外换行 |
| `OID[index,indexOID,value]` | 遍历索引列，匹配完整值后读取目标列 |
| `discovery[{#MACRO},OID,...]` | 旧式 LLD，按完整 OID 索引后缀拼接发现行 |

`max_repetitions` 范围 1–2147483647，默认 10；`retries` 范围 0–5，默认 1。关闭 `combined_requests` 也让旧式 discovery 和动态索引使用 GETNEXT；7.x 原生 walk 仍按其自身协议使用 GETBULK。
walk 遇 TooBig 会减小重复数并可回退 GETNEXT；返回倒序、重复 OID、超出帧或 100000 行上限时整次失败，不发布截断的发现结果。传输失败不递归拆成大量单项超时。调度使用有界工作池，同一项不重叠；到期任务按应执行时间优先，避免排在前面的慢项反复抢占 worker；存储失败暂停接受新轮询结果，等待 WAL 可提交。

`zabbix[host,snmp,available]` 内部项返回主接口的 0（不可达）、1（可达）、2（尚未采集）；有效的“不存在 OID”响应仍代表接口可达。可用性与本轮接收数据原子保存。

动态索引目前每轮重新遍历，不复用 Server 的索引缓存；合并请求也不复刻官方自适应性能缓存。已验证结果不代表网络请求次数或吞吐与官方相同。

## 网络设备对象

启用的 SNMP 设备默认每 5 分钟生成一次 `snmp_object`，使用已有接口地址和 SNMP 凭据。纯 SNMP 设备也可生成对象。网关通过独立的 `object` WAL 向 DataWay `/v1/write/object` 投递，使用 Protobuf 和 gzip。[DataKit SNMP 采集器](https://docs.guance.com/integrations/snmp/) · [观测云网络设备](https://docs.guance.com/infrastructure/network-device/)

```yaml
snmp_objects:
  enabled: true
  interval: 5m
  device_namespace: default
```

这三个设置可热更新。将 `enabled` 设为 `false` 可关闭网络设备对象采集。周期支持 10 秒至 24 小时的整数秒。对象任务使用现有轮询工作池，同一传输端点的对象轮询不会重叠。设备没有返回有效数据时跳过刷新，由对象最后更新时间反映采集中断。

多个端点应答自同一个 IP 时，同一命名空间内每个采集周期只发布一次对象。网关把刷新时间和对象一起提交到 WAL，重启后沿用下次刷新时间。设备地址、凭据或标签变更会重排对象任务，正在采集的旧结果会按当前设备配置校验。

`device_meta.id` 使用 `命名空间:IP`，对象标签包含 `device_namespace`、`ip`、`host`、`name` 和原技术名称 `zabbix_host`。`device_meta` 包含设备名称、描述、系统 OID、位置和可用的接口及 IPv4 地址。`interfaces` 保存接口清单，`uptime` 的单位是秒。`device_type` 和 `device_vendor` 可通过设备标签提供，类型缺省为 `other`。

对象采集覆盖标准系统 MIB、IF-MIB 和传统 IPv4 地址表。接口和地址表仅遍历对象需要的列。同一 Net-SNMP 单接口测试中，SNMPv1 对象轮询的 GETNEXT 请求由 39 次降至 17 次。厂商 Profile、LLDP/CDP 拓扑和观测云原生 SNMP 图表依赖的指标映射属于额外采集范围。使用真实 Net-SNMP 验证了 v1、v2c 和 v3 authPriv 的设备采集，并将重启后从对象 WAL 恢复的载荷投递至模拟 DataWay。

## MIB 与类型

使用 Net-SNMP 解析 OID 和格式化值，使用 GoSNMP 处理网络与 USM。构建需要 `libsnmp-dev`，运行需要 `libsnmp40`，Dockerfile 已包含依赖。运行镜像不需要 snmp/snmpd 命令。

SNMPv3 轮询复用有界的独占会话，保留设备 EngineID 和已本地化的 USM 密钥。端点和凭据变化后按新配置建连，闲置超过一分钟的旧会话不会复用。UDP Trap 的主机名来源由后台解析，字面 IP 和 CIDR 的匹配无需等待 DNS。认证 Trap 的 USM 时钟按稳定主机身份保存，主机改名后继续使用原时钟。按主机名保存的旧时钟在符合原时间窗口的通知到来时迁移。

推荐数字 OID。常用 SNMPv2-MIB/IF-MIB 名称具有内置数字别名；其他符号依赖实际安装的 MIB。默认不自动加载系统全部 MIB，避免 Debian 缺失可选 IETF 文本文件时打印大量错误。需要厂商 MIB 时，在进程启动前配置 Net-SNMP 的 `MIBS` 和 `MIBDIRS` 并挂载模块及其依赖；MIB 集合变化需要重启进程。

Counter64 保持十进制整数精度，TimeTicks 保持原始计数。walk 输出采用数值 OID、数值枚举和原始 TimeTicks。支持以下 Zabbix 7.x 预处理：

- `SNMP_WALK_VALUE`：OID、格式。
- `SNMP_WALK_TO_JSON`：字段名、OID、格式的重复三元组，并生成 `{#SNMPINDEX}`。
- `SNMP_GET_VALUE`：格式。

格式 0 保留原值，1 将 Hex-STRING 转为 UTF-8，2 转为 MAC，3 将 BITS 的前 8 字节按 Zabbix 的低字节在前规则转为无符号整数。格式转换按原始 SNMP 类型生效；错误、丢弃和替代值经过统一预处理链。6.0 来源配置拒绝 7.x 的 get/walk 形式和上述新操作。

LLD 数据只用于配置展开，不作为普通文本事件输出。依赖项、计算项和 Trigger 使用现有计算图；整体模板语义的未完成范围仍见 [兼容清单](compatibility.md)。

## Trap / Inform

原生 UDP 接收在服务配置中启用：

```yaml
snmp_traps:
  listen: 0.0.0.0:1162
  # engine_id: 8000000001020304  # 可选；默认生成并持久化
```

接收器使用设备接口的版本、Community 或 v3 USM 设置，并绑定接口地址解析的来源 IP。设备通过其他地址发包时，在接口上配置 `trap_sources: [192.0.2.0/24]` 等明确来源。v3 校验安全级别、认证/加密协议、凭据和 context；不会降级接收。

检查项使用 `mode: snmptrap`，Key 为 `snmptrap[正则]`、`snmptrap["正则"]` 或 `snmptrap.fallback`。支持 PCRE2 及 `@全局正则`。正则在所属接口内匹配；没有普通项命中时才使用该接口的 fallback。

原生接收文本包含来源、v1 enterprise/generic/specific/uptime 和数值 OID 的 varbind；常见标准 Trap 名称也附在文本中。自定义 SNMPTT 输出格式的旧正则应使用下述文件入口或按实际预览调整，不能假定任意接收脚本的字符串完全相同。

v2c/v3 Inform 只有在所有匹配设备的数据及 receipt 已提交 WAL 后才确认。短期 receipt 按来源、请求 ID、上下文及内容等标识去重（5 分钟），ACK 丢失或重启后重复请求不再次入队。v3 接收器 engine ID/boots、远端时钟窗口保存在 WAL；加密响应的 nonce 不复用。同一份 WAL 不可同时启动两个进程。

普通 UDP Trap 没有 ACK，接收前丢包或容量耗尽造成的丢失无法由网关补偿。不要把 UDP Trap 描述为可靠传输。

### 沿用 Zabbix Trap 文件

```yaml
snmp_traps:
  file: /var/lib/snmptraps/snmptraps.log
```

可同时启用 UDP 和文件入口，但不要将同一通知重复送到两个入口。
接收 `时间及前半文本 ZBXTRAP 地址 后半文本` 的原生文件；用于路由的 `ZBXTRAP 地址` 从最终消息中移除。保留其他正文。文件由已有 snmptrapd/SNMPTT 负责认证，是可信本地输入。

偏移、设备号/inode、轮转代数和分段 receipt 持久化在 WAL 中。每条记录完整提交后才推进游标。记录之间以新 `ZBXTRAP` 头分隔，最后一条须以换行结束并稳定一秒。rename 后即使新文件尚未创建，也会继续读取已打开的旧文件。重启时按设备号和 inode 定位同目录内未压缩的旧文件，从已提交偏移续读。连续的数字后缀按从旧到新的顺序读取，最后切到活动文件。应保留未读完的轮转文件。旧 inode 已被删除或压缩时，接收器从现存活动文件的开头继续。原有的 copytruncate 检测仍然生效。

超过 `max_frame` 的记录、损坏的前缀和切换文件时残缺的尾部会被跳过并告警，读到下一个合法记录头后继续投递。临时文件错误只暂停文件接收，约五秒后重试。队列满时保留待确认记录，等待容量恢复。

日志型 Trap 可设置 `log_time_format`，对应导出的 `logtimefmt`，如 `yyyy-MM-ddThh:mm:ss`。按字符位置提取年月日时分，秒可省略；使用网关本地时区，缺字段或无有效时间返回 0。采集时间与日志原始时间分别保留，日志原始时间输出为 `zabbix_log_timestamp`。这与 Zabbix 日志位置格式相同，不是 Go time layout。

`listen`、`file`、`engine_id` 是部署级启动配置，改变需重启；界面发布会明确阻止把它们当作热更新。使用系统 162 端口时配置相应绑定权限；示例使用 1162。使用 systemd 的 `PrivateTmp=true` 时，共享 Trap 文件应放在 /var/lib 等共享路径。

## 本轮验证边界

在 OrbStack 中使用真实 Net-SNMP 5.9.3 进程和官方 Zabbix Server 对照，DataWay 使用能解码 Protobuf/gzip 的本地模拟服务。正式结果和可复现命令见下方记录及 `dist/snmp/validation`。

- 45 种真实轮询组合：v1、v2c、v3 noAuth、6 种 authNoPriv、6×6 种 authPriv；另测 TCP、错误 Community/认证/加密/context、取消请求、动态索引、发现及缺失 OID 隔离。
- 45 种真实 Trap 安全组合；v2c/v3 Inform 的 ACK 丢失重发、队列满不确认、WAL 重启去重；Trap 文件读取和 rename 轮转。
- 官方 6.0.49、7.0.32、7.4.16 导出接口与真实设备结果对照；7.x 新增 10 组 SNMP 预处理向量；原生 Trap 正文和日志时间对照另列结果。
- 完整服务链路：数值、文本、依赖预处理、LLD 原型、可用性、Trigger、Trap 正则/fallback、采集故障恢复、503 重试、凭据草稿、v3 试跑、热发布和重启恢复。
- 本机 Chrome：独立 SNMP 菜单、纯 SNMP/Agent 列表分开、独立设备表单、接口新增、真实采集及 walk 预处理试跑、TCP 显式接口绑定、草稿预览和发布。

尚未取得各厂商物理设备/MIB 全集、复杂网络丢包和超大表的覆盖，也没有完成 24 小时 SNMP 容量测试。现有通用模板语义缺口仍是复杂设备模板迁移的限制。不能据此宣称所有 Zabbix SNMP 模板或任意接收脚本已完整兼容。

### 2026-11-07 证据目录

| 验证 | 结果与证据 |
| --- | --- |
| 官方 6.0.49 | `test-results/semantics-6.0-20261107-173816/`；30 预处理向量、5 个原生 SNMP 项结果及 Trap 正文/日志时间对照通过 |
| 官方 7.0.32 | `test-results/semantics-7.0-20261107-173815/`；40 预处理向量、7 个 SNMP 项结果及 Trap 对照通过 |
| 官方 7.4.16 | `test-results/semantics-7.4-20261107-173814/`；40 预处理向量、7 个 SNMP 项结果及 Trap 对照通过 |
| 服务链路与热发布 | `test-results/snmp-20261107-174822/result.json`；13 类检查通过 |
| Chrome 独立菜单与发布 | `test-results/snmp-20261107-171646/console-snmp-menu.png`；实际设备从独立 SNMP 菜单编辑、TCP 接口绑定试跑及发布至 v5；最终 Max repetitions=256 发布至 v6 |
| 原 Agent 回归 | `test-results/matrix-20261107-171537-68654/result.json`；90/90；包括 TLS 1.3 PSK |
| WAL 故障恢复 | `test-results/wal-20261107-171612/result.json`；确认边界、重发及响应丢失回归通过 |

每个原生目录保留官方镜像摘要、原始导出、原始历史及预处理返回，不用手写预期替代 Server 结果。修复后的网关通过 `--replay-comparison` 对这些不可改写的捕获重新比较；SNMP 比较仍连接真实 Net-SNMP 进程，修复不会改动原始期望值。`result.json` 标记 `comparison_replay`。

真实轮询/Trap/Inform、错误凭据/context、MIB DISPLAY-HINT 及文件游标回归均在 Go 行为测试中运行；缺少 snmpd/snmptrap 时测试会明确跳过，不能把跳过当成通过。Dockerfile.dev 提供这些命令。自定义 MIB 测试使用独立进程，防止全局 Net-SNMP 初始化状态相互污染。

复现：

```sh
make dev-image
make test
make check
make build
node --test web/src/model.test.js
python3 scripts/snmp-qualification.py
python3 scripts/zabbix-semantics.py --version 6.0 --subnet 172.29.243.0/24
python3 scripts/zabbix-semantics.py --version 7.0 --subnet 172.29.246.0/24
python3 scripts/zabbix-semantics.py --version 7.4 --subnet 172.29.247.0/24
python3 scripts/packaged-smoke.py --image zabbix-proxy:snmp-arm64 --console --snmp
```

`snmp-qualification.py --keep` 可保留隔离设备和本地控制台做人工/Chrome 验证；默认执行完清理容器。使用独立子网和空闲控制台端口运行并行环境。

协议与配置字段依据：[官方 SNMP 项](https://www.zabbix.com/documentation/7.4/en/manual/config/items/itemtypes/snmp)、[接口对象](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/hostinterface/object)、[动态索引](https://www.zabbix.com/documentation/7.4/en/manual/config/items/itemtypes/snmp/dynamicindex)、[Trap 文件格式](https://www.zabbix.com/documentation/7.0/en/manual/config/items/itemtypes/snmptrap)。

最终 Linux arm64 与 amd64 均通过 `go test -race ./...`、`go vet ./...` 和构建；amd64 使用 OrbStack 跨架构仿真，未在独立物理 amd64 主机上复测。两种架构镜像以 UID 10001、只读根目录运行，实际 SNMP 采集、嵌入控制台登录/预览/发布及私有 DataWay 凭据均通过。证据为 `test-results/package-20261107-174914-98773/result.json`、`test-results/package-20261107-175247-1427/result.json`。`dist/snmp/` 包含对应二进制、镜像、源码和 SHA256SUMS；不代表完整产品发布验收已完成。

2026-11-08 后续增强见 [兼容扩展报告](compatibility-expansion-20261108.md)：SNMP 接口故障/恢复、Agent 双向 TLS 与 CRL、模板来源 ID 宏优先级、JavaScript 复用及 7.4 嵌套发现。主机编辑器将“连接到 Agent”与“允许 Agent 连接”分开；旧 transport 仍兼容。API 同步补齐模板 ID 与主机 TLS 标志；PSK 密钥及不可读的身份仍需本地配置。更早的缺口/版本号是历史记录，以本轮明确验证范围为准。

后续 WAL v20 补全见 [关联阶段、接口宏及三级发现报告](correlation-edges-20261108.md)：新事件直接命中的关联规则先执行，涉及旧问题的规则再匹配并排队关闭；同次计算中新产生的问题不作为旧问题。Agent/SNMP 接口导入保留原始 `ip`、`dns`、`use_ip`，事件名和标签支持 `HOST.IP/DNS` 及按引用项绑定的索引宏。地址编辑会更新选中的 IP/DNS 字段并保留未使用字段，预览中同时展示二者。嵌套原型中父级已展开的字段保持固定；子行仍能提供其他宏的后备值。LLD 过滤器里的用户宏上下文按字面量查找及回退，不随当前行展开。这些是新确认的语义，更早报告中的缺口和父子宏描述是当时的记录。
