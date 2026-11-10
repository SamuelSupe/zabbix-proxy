# 模板执行缺口补齐与兼容性验证

预测函数、事件宏和当前 WAL v7 见 [本轮执行语义报告](execution-coverage-20261108.md)。

后续多值标签、事件名称、采集调度、LLD 主机覆盖及 WAL v6 见
[配置覆盖报告](configuration-coverage-20261107.md)。本文件较早的版本号和缺口清单保留为历史记录。

后续边界与性能修复及 WAL v5 升级见 [深度优化报告](deep-optimization-20261107.md)。
本报告保留模板增强交付时的 v4 行为、二进制身份及验证范围。

日期：2026-11-07，Asia/Singapore。范围仍为独立网关的 Agent/SNMP 数据链路；
接收、计算、投递继续直接使用本地 WAL，没有引入 SQLite。

本轮落地 foreach、小时趋势、主机原型、宏函数/秘密引用、JavaScript 扩展及标签问题生命周期。
**仍不能承诺任意 Zabbix 导入规则均可正确运行。** 下表的原生对照仅覆盖固定输入序列；
缺失功能和未完成验证保留为发布阻断项，校验拒绝不能替代功能实现。

## 实现与可观察行为

| 部分 | 本轮行为 | 明确边界 |
| --- | --- | --- |
| 导入 | YAML/JSON/XML 递归执行字段审计；汇总主机/key/对象路径；YAML/JSON 保留行号；API 递归补齐主机原型独立关联模板 | XML 经结构转换，诊断只承诺对象路径；前端展示元数据允许忽略；未知执行字段阻止整个候选发布 |
| 配置元数据 | 保留主机组、模板/主机/检查项/Trigger 单值标签、trends 及问题关联配置 | 同名多值标签明确拒绝，不静默取最后值；本地显式覆盖和历史配置版本绑定不变 |
| foreach | host/key/参数完整组件通配，组/检查项标签布尔过滤；last/avg/min/max/sum/count/exists_foreach、item_count；向量聚合/匹配、直方图/bucket rate | 仅用于计算项；单一检查项查询须使用普通历史函数；6.0 不接受 7.x 的向量 count 匹配参数；空 sum 为 Unknown、空 count 为 0 |
| 计算图 | 配置阶段编译选择集合和依赖；检查自引用/环；配置或 LLD 版本改变后重编译 | 保留最近两个版本缓存；积压仍按原快照解释，缓存未命中才重新编译 |
| 历史/表达式 | 精确 uint64 字面量、相等/不等比较和位运算；扩展统计、字符串、时间函数；rate、monoinc/monodec、changecount、percentile、fuzzytime | 算术/大小排序仍使用原生 double 语义；预测/季节函数和完整参数/类型矩阵尚未覆盖 |
| 趋势 | 每小时 count/min/max/sum；uint 精确和，原生整数小时均值截断；trendavg/count/min/max/sum；与 history 独立保留 | 数值默认 trends=365d，文本为 0；history=0 不关闭趋势；趋势窗口要求小时边界；非整小时偏移时区窗口仍受限 |
| 日历 | 配置 timezone，默认 UTC；IANA 数据随二进制打包；月末钳位、DST 日历移位；趋势型 Trigger 按窗口边界重算 | 本机系统时区不会隐式改变快照语义；fmttime 目前以 UTC 处理数值时间，不宣称完整时区宏兼容 |
| 宏 | 单次展开、版本门控宏函数；PCRE2 替换保留整串锚点/lookbehind；LLD 上下文及 JSONPath 引号/反斜线转义 | 6.0 用户宏函数不可用；内置宏位置、表达式宏和完整转义组合仍未完整覆盖 |
| 继承 | 广度优先最近模板宏胜过深层祖先；模板标签继承；同层不同值要求主机显式覆盖 | 不模拟缺少 Server 数字 ID 时的同层 ID 决胜；拒绝歧义而不猜测 |
| 秘密 | 导入 SECRET_TEXT 不把掩码当真实值；file/env、HashiCorp KVv2、CyberArk AIM 引用；按主机覆写；失败保留旧配置并脱敏 | 适配器经过本地服务测试；真实 Vault、企业认证部署未验收；活动快照含运行所需秘密，state_dir 须受文件权限保护 |
| LLD | 主机原型独立模板展开、固定/动态组、静态 inventory mode；继承采集身份/允许地址；稳定 item ID；发现禁用、丢失禁用、重发现及删除 | 主机 template/inventory 覆盖操作尚未实现；不同时导入原 Server 已生成的实例；原型模板来源必须完整 |
| 预处理 | XML_TO_JSON、PROMETHEUS_PATTERN/TO_JSON；XPath 返回节点 XML、布尔 1/0；XML 空值/属性/重复节点；版本化错误处理 | 复杂 XML 命名空间、JSONPath/Prometheus 全部边界与类型组合仍待覆盖 |
| JavaScript | Duktape；HttpRequest/libcurl、HTTPAUTH 常量、header/status/proxy、自定义方法；XML、btoa/atob、md5/sha256/hmac/RSA sign、日志/sleep；CESU-8 返回转换 | 每次调用隔离进程，10 秒截止和 512 MiB 原生堆限制；最多 10 个 HTTP 对象；未复现原生字节码/全局缓存及连续错误重置；Digest/NTLM/Kerberos 真实服务未验收 |
| Trigger | TAG_VALUE 仅关闭相同标签问题；Trigger 值已 OK 后，后续 OK 仍可关闭另一个标签问题；手工关闭 WAL 任务；重启保留问题关联；删除发现资源时关闭残留标签问题并沿用各自标签 | 自定义 event_name、全量事件宏、多值标签及全局事件关联仍未实现；不能把 Unknown 当恢复 |

已丢弃预处理值不会继续上报；LLD 文档只生成配置；普通文本及问题/恢复发送 keyevent，
数值按类型发送 metric。标签不包含 session、样本 ID 或日志正文。

## 运维与配置

[可运行配置示例](../examples/template-semantics.yaml) 增加时区、趋势、发现标签聚合及手工关闭选项。
计算项的 foreach 选择随 LLD 新版本更新，避免新发现项目没有进入聚合或旧下标指向其他项目。

秘密引用示例（文件相对主配置；不要将真实秘密写进导出报告）：

```yaml
secret_macros:
  '{$TOKEN}': {file: secrets/token}
  'demo-agent/{$PASSWORD}': {env: ZABBIX_DEMO_PASSWORD}
vault:
  provider: hashicorp
  url: https://vault.example.invalid
  token_file: secrets/vault-token
# 导入的 VAULT 宏保留其 path:key；也可显式提供：
# secret_macros:
#   '{$TOKEN}': {vault: 'monitoring/agent:token'}
```

HashiCorp 默认路径前缀 `/v1/secret/data/`，CyberArk 默认 `/AIMWebService/api/Accounts?`；
可设置 prefix、namespace、CA 或客户端证书。不会跟随重定向转发秘密；响应大小和请求时间有界。
秘密文件参与本地变更检测；环境变量在进程启动时继承，环境改变需重启；远程 Vault 随完整配置刷新重新读取。

问题操作使用运行实例的 0600 Unix socket：

```sh
zabbix-proxy problems -config /etc/zabbix-proxy/proxy.yaml
zabbix-proxy close-problem -config /etc/zabbix-proxy/proxy.yaml \
  -host demo-agent -trigger TRIGGER_ID -fault DF_FAULT_ID
```

使用 `problems` 返回的实际 Trigger ID 和 Fault ID；发现实例的 Trigger ID 不等于原型 ID。
只允许 `manual_close: true` 的 Trigger；重复排队合并、重启续执行、关闭与恢复结果原子提交。
新样本仍满足条件时会再次产生新问题。没有增加远程未认证的关闭接口。

检查点升级到 **WAL v4**：读取 1/2/3 后先发布 v4 检查点再允许新提交。
旧程序须拒绝 v4，以免忽略趋势、发现主机或手工任务。升级前停止服务并备份完整状态与配置目录；
降级恢复对应备份。[存储说明](storage.md) 记录故障边界。运行时新增 libcurl，不能只替换旧容器内二进制而遗漏库。

## 验证记录

本轮验证在 OrbStack Linux 中运行，amd64 使用仿真。固定原生版本为
6.0.49、7.0.32、7.4.16。脚本保留原始导出、Server/API 返回和镜像 digest；
仅将确定性输入使用的 trapper 传输转换为网关 active 接收，不替换公式、预处理或事件断言。

| 原生版本 | 预处理向量 | 扩展历史/计算向量 | 证据目录 |
| --- | ---: | ---: | --- |
| 6.0.49 | 49 | 46 | `test-results/semantics-6.0-20261107-203020/` |
| 7.0.32 | 59 | 50 | `test-results/semantics-7.0-20261107-203338/` |
| 7.4.16 | 59 | 51 | `test-results/semantics-7.4-20261107-203007/` |

三组均通过，并包含主机原型、标签关联恢复、手工关闭、MULTIPLE、依赖和 SNMP/Trap 对照。
6.0 与 7.x 的用例数不同反映实际 API/功能差异，不用模拟结果凑齐数量。
7.0 第一次新增 Unicode 运行在 API 启动时超时；独立重跑成功，失败日志没有作为成功证据。

本轮还实际验证了：

- Linux arm64/amd64 全量 Go race 测试与 vet；后者是静态分析，amd64 是仿真。
- 真实 Linux Agent/Agent 2 三版本、三传输主动/被动及依赖/计算输出 90/90；PSK 两向 TLS 1.3 协商日志通过。
- WAL 强杀、ACK 重发、下游响应丢失的稳定重试载荷；真实 ENOSPC 与检查点失败保留数据；版本 1/2/3 升级 v4 后收件/去重保留。
- 真实 Net-SNMP 采集、walk/依赖/LLD、Trap、采集错误恢复、凭据试跑和热更新、进程重启。
- 配置来源/覆盖、预览保护、主配置与导入热更新、旧配置回退、发现实例保留、问题恢复和目标 DataWay 切换。
- 两架构运行镜像 UID 10001、只读根目录、内嵌资源、JavaScript、真实 SNMP、0600 凭据及控制台发布。
- 本机 Chrome：登录 → 检查项 → 预处理与试跑；XML_TO_JSON 真实返回 `{"root":{"a":"中文😀"}}`。
  新增类型出现在处理类型列表，页面无空白/错误覆盖层。本轮没有改页面布局，未重测移动端；未单独采集浏览器控制台日志。

最终二进制的 Agent 矩阵、WAL、SNMP 和镜像证据分别为：
`matrix-20261107-204051-92867`、`wal-20261107-204130`、`snmp-20261107-204130`、
`package-20261107-204130-93319`（arm64）和 `package-20261107-204130-93318`（amd64）。
配置操作结果在 `configuration-20261107-203529`；真实 Agent 深度检查 22 项通过，结果在
`agent-deep-20261107-203748`，其日志轮转/配置刷新验证及 Chrome 试跑先于最后一处 LLD 删除修复，
保留各自二进制身份，不冒充最终产物重跑结果。最终代码再次通过三版本原生结果回放及双架构全量 race/vet。
实际旧 v3 程序拒绝 v4、新版随后正常读取且检查点未变，结果在 `template-completion-reader-barrier`。

最终 Linux 网关 SHA256：

```text
arm64 9bc164b7fd718e56b93fcbe1d8a01a64851d0848d4a11646710c19f4afa21cbd
amd64 76ff38f3dc5f3f5971343a1154ff729b70e265f9b8d0cf2361faef8d58125d8e
```

测试日志、结果、二进制身份和镜像身份集中在 `dist/template-completion/manifest.json` 及 `validation/`。
界面使用现有 CUA 控制本机 Chrome；没有安装 Playwright。三个已有演示实例保留原二进制和配置，
新镜像通过隔离实例验证，不能将旧演示界面当作本轮新服务。

`scripts/zabbix-semantics.py --replay-comparison DIR --version VERSION` 可重放已捕获的原生结果。
它仍需给定空闲 subnet 运行隔离测试；不会把模拟 Server 当作原生语义证据。

## 仍有缺口，不能按完整兼容发布

1. forecast/timeleft、季节/基线函数、全部函数参数及类型组合；部分宏函数时区和内置/表达式宏。
2. 同名多值标签、主机模板/资产覆盖、Server 模板 ID 的同层冲突优先级、完整配置删除问题退休语义。
3. 自定义事件名/表达式宏、全量事件宏和全局事件关联；当前自定义 event_name 明确阻止导入。
4. 原生 JavaScript 缓存/复用/错误重置；全部 XML/JSONPath/Prometheus/Unicode 组合和真实企业 HTTP/Vault 认证。
5. 所有源版本的完整 LLD 生命周期、规则改变、乱序及长期窗口差分；长期趋势增长/内存容量尚未测量。
6. 真实 Windows/eventlog、24 小时持续运行、宿主机断电与完整证书吊销测试没有完成。

DataWay 按用户选择使用可解码真实 Protobuf 的模拟端验收，不将它表述为真实下游可查询验证。
现有演示实例若未升级，不能用它们的运行结果代表本轮新二进制。

相关原生契约：[聚合函数](https://www.zabbix.com/documentation/7.4/en/manual/appendix/functions/aggregate/foreach)、
[趋势函数](https://www.zabbix.com/documentation/7.4/en/manual/appendix/functions/trends)、
[事件及 Trigger 配置](https://www.zabbix.com/documentation/7.4/en/manual/config/triggers/trigger)、
[JavaScript 扩展](https://www.zabbix.com/documentation/7.4/en/manual/config/items/preprocessing/javascript/javascript_objects)。
