# Agent 兼容扩展与验收边界（2026-11-07）

后续 foreach、趋势、主机原型、宏函数、秘密引用及事件生命周期的实现和剩余缺口，
以 [最新补齐报告](template-completion-20261107.md) 为准；以下保留本轮原始范围和证据。

本轮补充 TLS 1.3 PSK、Windows 事件元数据和模板计算。运行仍为独立 Go 服务、
本地 WAL、可选 Zabbix API；官方 Server 只用于对照测试。DataWay 按约定使用模拟端。
**TLS 1.3 PSK 已运行验证；Windows 实机和全量模板语义尚未完成，不能标记整体兼容验收通过。**

## 实现变化

| 范围 | 当前行为 |
| --- | --- |
| TLS | OpenSSL 同时支持 PSK 1.2/1.3 和证书；1.3 使用 SHA256 的 AES-128-GCM、ChaCha20-Poly1305。混合监听器设置 session context，从已完成的 PSK 握手绑定身份，不能仅以回调被调用判断认证成功 |
| eventlog | 正确读取官方 `eventid`，保留来源、严重程度、事件 ID、日志时间戳及纳秒采集时间；旧 WAL 的 `logeventid` 继续可读，冲突的两个字段拒绝解码 |
| 日志历史函数 | `logseverity`、`logeventid`、`logsource`，7.4 增加 `logtimestamp`；旧历史缺少元数据返回 Unknown |
| 配置语义版本 | 根或主机的 `semantics_version`；未指定时从导入/API 来源推导，无来源默认为 7.4；混合来源版本须显式指定。版本随检查项快照固定，Agent 版本仅决定通信格式 |
| 版本差异 | 6.0 无符号数最终转换拒绝小数字符串；7.x 按原生规则截断。6.0 不支持状态预处理按无条件、字面值回退，7.x 支持正则范围及捕获替换 |
| 数值与预处理 | `STR_REPLACE`；无符号整数乘法及差值保留 64 位精度；速率以秒/纳秒计算时间差，计数器重置丢弃；依赖项 delay=0、history=0 |
| 全局正则 | 本地配置及 API `regexp.get`；五种子表达式、组内 AND、各自大小写规则；主动配置下发给真实 Agent，LLD 和历史查找共用匹配器 |
| 历史窗口 | `#N`、秒数窗口、`:now-...` 时间偏移；按窗口截止时间先筛选再取最近 N 条，避免未来值遮蔽旧窗口。另支持 `first`、`countunique` 和 7.4 的 `firstclock/lastclock` |
| 嵌套表达式 | 字符串 length/bytelength/concat/left/right；数学 abs/ceil/floor/sqrt/exp/log/log10/power/mod/round；标量 min/max/sum/avg。嵌套引用参与依赖图和环检测 |
| 导入 | 导出根层 Trigger 不再遗漏；关联模板之间的表达式和依赖统一绑定到具体主机；7.4 覆盖规则省略 operationobject 时使用官方默认检查项对象 |
| LLD | 7.x 的删除/禁用 AFTER、NEVER、IMMEDIATELY；自动禁用标记持久化，重新发现恢复原型定义并保留 ID。6.0 保留删除策略。默认删除保留期按来源版本使用 6.0=30d、7.x=7d |
| Trigger | MULTIPLE 每次满足条件产生新问题，恢复关联全部未关闭问题；跨重启保留每个 fault ID，LLD 删除也逐问题恢复 |
| 活动可用性 | 仅实现 Agent 相关内部项 `zabbix[host,active_agent,available]`，未知 0、心跳间隔两倍以内 1、超时 2；调度入队固定当时结果，重启重置频率至未知 |

配置示例：

```yaml
semantics_version: '7.4'
regular_expressions:
  ApplicationErrors:
    - expression: 'error|failure'
      expression_type: 3
      case_sensitive: false
hosts:
  - host: server-01
    semantics_version: '7.0'
    # 认证与检查项照常配置；主机级语义版本覆盖根默认值。
```

全局正则的 expression_type 为 0=包含、1=任意分隔子串、2=不包含、3=正则真、
4=正则假；类型 1 可设置单字符 `exp_delimiter`，默认逗号。本地同名组整体覆盖 API 组。
LLD 中可设置 `lifetime_type`、`lifetime`、`enabled_lifetime_type`、`enabled_lifetime`。
禁用延迟必须短于非零删除延迟；支持用户宏展开。规则禁用或采集失败不是空发现结果。

配置版本和日志历史字段为现有 WAL v3 的可选扩展。旧记录继续可读；降级旧程序会丢失
对新增语义字段的理解，不能用旧程序继续处理这次升级产生的积压。升级前按
[存储备份步骤](storage.md) 保存完整状态目录。

## 实际对照

官方 Server/Web 和 Agent 镜像均记录内容摘要；原始输入、官方结果、网关对照输出保存在
`test-results/`。所有服务运行测试在 OrbStack Linux 中执行。

| 对照对象 | 本轮结果 |
| --- | --- |
| Server 6.0.49 | `semantics-6.0-20261107-160541`：30 个预处理向量、15 个历史/字符串/数学向量、MULTIPLE 问题关联，以及已有 LLD/覆盖/依赖/计算项场景通过 |
| Server 7.0.32 | `semantics-7.0-20261107-160543`：30+15 个向量通过；另对照 MULTIPLE 及 LLD 禁用→重新发现恢复 |
| Server 7.4.16 | `semantics-7.4-20261107-160544`：30+16 个向量通过；包括 logtimestamp、MULTIPLE 及 LLD 禁用→恢复 |
| 官方模板导入 | 三版本各一份 Linux/Windows 主动模板共六份，解析及编译均无诊断错误；`template-import-20261107/result.json`。这不是这些模板的全量运行验收 |
| TLS 1.3 两种套件 | 三版本 Agent/Agent 2 的主动/被动收件及真实协商日志；见下述执行方式及最终交付 validation 记录 |
| Windows | 本机 UTM 没有已配置虚拟机，未取得远程 Windows 主机；没有真实 Windows/eventlog 通过记录 |

最终 arm64 二进制 SHA256：
`9d0012d1fe3896b045856bc6f674be0bf8b521b8a179e89f6806ffe38666a176`。

| 最终构建验证 | 证据 |
| --- | --- |
| 主动/被动、三版本、三传输及依赖/计算项 | `matrix-20261107-161810-34298`，**90/90**，PSK 协商日志通过 |
| ChaCha20 TLS 1.3 PSK | `matrix-20261107-161942-35348`，**30/30** |
| 状态与日志深度验证 | `agent-deep-20261107-161942`，**22 阶段**；18 个真实 Agent，108 条指定追加/轮转/离线/重启日志无缺失、重复；另核对真实 Agent 全局正则过滤。包括 TLS 1.2/1.3 的正确 PSK、错误 identity/secret 和证书/明文降级边界 |
| WAL 恢复及至少一次重试 | `wal-20261107-161810`，ACK 遗失、SIGKILL、DataWay 丢响应后保持载荷/事件身份，最终 outbox=0 |
| 镜像与管理接口 | arm64 `package-20261107-161942`、amd64 `package-20261107-161944`，UID 10001、只读根、WAL、Duktape、控制台鉴权/发布、私有 DataWay 凭据发布通过；amd64 为 OrbStack 仿真 |
| 编译、运行及静态检查 | 双架构 Go race 测试、构建、原生向量重放通过；`go vet` 通过，后者只代表静态检查 |
| 演示实例 | `extension-runtime-20261107-162019`，已加载最终二进制，readyz/console HTTP 200；源文件摘要及 DataWay 目标保持不变。新增语义字段使活动配置 v4→v5，停机状态备份保留于 var |

运行脚本先复制待测二进制，重启和 JavaScript 子进程始终使用该副本，避免工作目录后续
编译影响一次验收。较早并发测试中的目录/网段冲突已修正；Agent 2 6.0 不接受套件参数的
失败记录保留。另一次深度测试用“最后问题/首次恢复”误判了多轮故障，逐轮核对原始回执均
正确，已改为逐次验证问题开启、恢复关联和关闭，最终从头通过。

交付快照位于 `dist/compatibility-extension/`，包含源码、双架构二进制包、双架构镜像
归档、原始验证记录及 SHA256SUMS。它是本轮开发快照，Windows 和全量语义未完成，
不作为完整兼容版本发布。原 `dist/agent-qualification/` 保留为较早独立快照。

MULTIPLE 的官方 Server 可以用一个恢复事件关联多个问题；DataWay 输出为每个 fault ID
生成对应恢复事件。因此比较的是问题与恢复关联，不能直接要求两边原始恢复事件条数相同。

复现：

```sh
make test
make check
make build
python3 scripts/zabbix-semantics.py --version 6.0 --subnet 172.29.243.0/24
python3 scripts/zabbix-semantics.py --version 7.0 --subnet 172.29.246.0/24
python3 scripts/zabbix-semantics.py --version 7.4 --subnet 172.29.247.0/24
python3 scripts/agent-matrix.py --semantics --tls13
python3 scripts/agent-matrix.py --semantics --tls13 --modes psk \
  --psk13-suite TLS_CHACHA20_POLY1305_SHA256 --subnet 172.29.241.0/24
python3 scripts/agent-deep.py
python3 scripts/wal-recovery.py --subnet 172.29.248.0/24
```

6.0/7.4 原生对照要求本机先有对应官方 server-pgsql/web-nginx-pgsql 的
`alpine-<version>-latest` 镜像，脚本读取其 RepoDigest 后固定该摘要运行。
Agent 2 6.0 没有 `TLSCipherPSK13` 选项，其默认协商到 ChaCha20；AES 套件运行不能
声称强制验证了该 Agent 的 AES。脚本单独记录这个约束，并严格要求 TLS 1.3 日志。

## Windows 实机操作

需要 Windows 管理员、该版本官方 Agent/Agent 2 可执行文件，以及已配置相同技术主机名、
PSK identity/key 和以下检查项的网关：

```yaml
- key: 'eventlog[Application,,,"^ZabbixProxyAcceptance$","^(1001|1002|1003)$",100,skip]'
  mode: active
  value_type: log
  delay: 1s
```

在真实 Windows PowerShell 5.1+ 运行：

```powershell
.\scripts\windows-eventlog.ps1 `
  -AgentExecutable 'C:\Zabbix\zabbix_agent2.exe' `
  -ProxyAddress 'gateway.example:10051' -Hostname 'windows-acceptance' `
  -PskIdentity 'windows-acceptance-key' -PskFile 'C:\Private\agent.psk'
```

脚本启动隔离的前台 Agent，不修改现有服务。它创建或复用 Application 中的
ZabbixProxyAcceptance 来源，写入带唯一标记的 Information/Warning/Error 事件，
保存二进制哈希、版本、Windows 版本及实际事件记录。测试目录限制为当前用户和 SYSTEM；
临时 PSK 副本结束时删除，测试事件保留，不清空系统日志。

把产生的 manifest 与实际模拟 DataWay 回执一起验证：

```sh
python3 scripts/verify-windows-events.py --manifest /path/manifest.json \
  --receipts /path/receipts.jsonl --output /path/windows-result.json
```

仅有 manifest 表示事件已生成；验证器必须核对每条实际接收消息、来源、严重程度、
事件 ID 和日志时间戳后才输出 passed。它允许至少一次投递造成重复。当前 PowerShell
脚本尚未在 Windows 上解析或运行；真实三版本 Agent/Agent 2、断网重连、书签恢复及
Windows 日志生命周期仍为未验收项。Linux 构造包不能替代这些结果。

## 仍阻断“全量模板语义”的项目

- foreach、趋势存储/趋势函数、完整统计/日期/字符串/位运算函数及参数和类型规则。
- 全部 JSONPath 组合及转义、其余预处理操作、JavaScript 扩展对象；跨版本缓存重置细节。
- LLD 主机原型、标签/趋势/模板/资产覆盖；手工禁用资源、原型状态变更和全部丢失生命周期差异。
  此报告记录的是首次有效遗漏计时的旧行为。最后发现时间与调度差异的后续验证见 [LLD 失联期限](lld-deadlines-20261109.md)。
- 宏函数、完整冲突继承和转义、secret/vault 宏；7.4.11 之后按发现行展开生命周期宏。
- Trigger 标签关联、手工关闭、完整时间驱动语义；64 位大整数参与所有表达式比较的精确类型规则。
- 历史窗口目前最多计算 100000 条；超过上限返回 Unknown，避免用截断数据计算错误数值。
  日历偏移按 UTC，月底和 DST 语义尚未完整对照。
  history=0 的完整值缓存行为也未完成对照。
- 官方模板真实全工作负载、三版本所有相关操作的差分测试、真实 Windows 和长稳验收。

不支持即报错只能防止部分错误运行，不能使这些项目变为已支持。六份官方模板解析成功、
已通过的抽样对照和真实 Agent 协议矩阵，都不能作为全量模板兼容证明。

语义依据：[官方历史函数](https://www.zabbix.com/documentation/7.4/en/manual/appendix/functions/history)、
[全局正则](https://www.zabbix.com/documentation/7.4/en/manual/regular_expressions)、
[LLD 生命周期](https://www.zabbix.com/documentation/7.4/en/manual/discovery/low_level_discovery)、
[内部检查项](https://www.zabbix.com/documentation/7.4/en/manual/config/items/itemtypes/internal)。
TLS 依据：[OpenSSL PSK 回调](https://docs.openssl.org/3.0/man3/SSL_CTX_set_psk_client_callback/)、
[固定版本 Zabbix TLS 实现](https://github.com/zabbix/zabbix/blob/7.4.16/src/libs/zbxcomms/tls_openssl.c)。
