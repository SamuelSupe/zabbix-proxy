# 预测计算与事件语义补齐（WAL v7）

季节基线及当前 WAL v8 见 [本轮基线报告](seasonal-coverage-20261108.md)。

日期：2026-11-08，Asia/Singapore。本轮接续 [配置覆盖报告](configuration-coverage-20261107.md)。
完整兼容发布仍被阻断；`fully_compatible=false`，不能保证任意导入模板均正确执行。
保持独立服务、本地 WAL、Agent/SNMP、本地字段优先及 DataWay metric/keyevent。
DataWay 继续使用用户认可的 Protobuf 解码模拟服务。

## 本轮能力

- 历史函数 `forecast()`、`timeleft()` 可用于计算项、Trigger 和事件表达式宏。
  支持 linear、polynomial1–6、exponential、logarithmic、power；预测模式 value/min/max/delta/avg，
  计数或时间窗口、时间偏移、正负预测时段，以及空历史、单样本、拟合失败、阈值不可达和数值溢出。
  无历史和数学失败返回原生的 `-1` 数值；缺失检查项、类型不符仍为 Unknown。
  6.0 的饱和值为 `1e12 - 1e-4`，7.0/7.4 使用最大有限 float64；单样本 forecast 沿用原始值。
  时间保留纳秒；两系数拟合使用固定融合运算，避免不同 Go 架构将原生微小斜率变为零。
  高阶多项式采用归一化 QR、导数分隔求根和有界二分，覆盖区间极值与首个未来根。
- 支持事件名称表达式宏外包已有宏函数，例如 `{{?last(//key)/7}.fmtnum(3)}`。
  新增标题中 `{FUNCTION.VALUE}` 及序号形式；序号按原始问题表达式的函数顺序。
  表达式宏直接调用历史函数；当前固定官方版本的 API 拒绝表达式内嵌 `{FUNCTION.VALUE}`，
  网关也拒绝这种写法，不依据更新文档推定旧构建已实现。
- 事件值与最新值分开取样：`ITEM.VALUE` 取事件时刻及纳秒之前的值，`ITEM.LASTVALUE` 取最新历史。
  表达式结果和采集文本不会再次按宏展开。按具体引用主机解析主机名，保留标签的宏位置限制。
- 标题的 `{TIME}` 使用事件生成时间与配置时区；事件名称留空、回退定义名称时同样生效。
  `fmttime()` 使用完整日期，能够正确计算跨日星期及时间位移。
  `{TIMESTAMP}`、`ITEM.VALUE.DATE/TIME/TIMESTAMP`、`ITEM.LASTVALUE` 对应时间属性按版本开放，
  6.0/7.0 中不支持的普通宏保留原文。日志时间戳宏在旧版本返回 `*UNKNOWN*`。
- 日志 DATE/TIME 来源于日志元数据；SOURCE、SEVERITY、NSEVERITY、EVENTID 只对 `eventlog[]` 有效，
  普通日志返回 `*UNKNOWN*`。这些元数据样例属于 Linux 上的协议/计算验证，**不是真实 Windows 验收**。

配置入口复用现有控制台的计算公式、触发器表达式和事件名称，无新增页面或额外配置概念。
示例：[execution-coverage.yaml](../examples/execution-coverage.yaml)。

## 升级

WAL 检查点升级为 v7，防止旧程序在重启后以旧计算语义处理已经确认的预测规则或事件宏。
读取 v1–v6 后原子发布 v7，保留接收、发送、游标和去重。帧布局未改变。
升级前停止服务，备份完整配置、凭据及状态目录；离线管理命令也可能触发升级。
旧 v6 程序应拒绝 v7；回退必须恢复匹配备份。不能用旧程序直接打开新队列。

## 验证与复现

以下均为本轮实际运行结果，证据随 `dist/execution-coverage/validation/` 保存。

| 验证 | 结果与范围 |
| --- | --- |
| OrbStack Linux arm64/amd64 | 两架构完整 `go test -race ./...` 和 `go vet ./...` 通过；最终事件边界回归再次通过。 |
| 原生 Zabbix 6.0.49/7.0.32/7.4.16 | 每版 78 个预测数值、3 组事件宏场景（问题/恢复共 6 个标题）通过；三个版本共 234 个预测数值和 18 个事件标题。amd64 Go 也回放通过相同捕获。原生 Server 使用 arm64 镜像，未另建 amd64 原生 Server。 |
| 既有完整语义对照 | 每版原有预处理 49/59/59 组、扩展历史 46/50/51 组，以及主机原型、事件配置、Trigger 生命周期、真实 SNMP/Trap 等全部回放通过。 |
| 真实 Linux Agent | 三版本 × Agent/Agent 2 × 明文/证书/PSK：54 项采集检查通过；另有 36 项依赖/计算输出，共 90/90。18 个 Agent 的深度脚本 22 组检查通过，包含配置刷新、轮转、重连、TLS 1.2/1.3 PSK、认证失败和 WAL 重启。 |
| 存储与恢复 | 丢失 Agent 确认、SIGKILL、下游断连和丢失 DataWay 响应通过，重试载荷保持一致；2 MiB 专属 tmpfs 上的真实 ENOSPC 与检查点失败恢复通过。v1–v6 升级保留队列/去重；实际旧 v6 程序拒绝读取 v7。 |
| 配置与发布 | 报告、来源、预览、热更新、失败保持原配置及 LLD 恢复脚本通过。新增示例通过配置检查。 |
| 两架构运行镜像 | UID 10001、只读根目录，JavaScript、SNMP、内嵌控制台、认证发布、0600 凭据和 DataWay 配置发布均通过。 |
| 新能力端到端 | 从控制台发布预测公式和格式化事件标题，协议输入实际产生预测标题；网关重启后恢复关联同一问题，配置保留。最终 arm64 程序执行此验证。 |

完整原生回放第一次在旧版本出现标题时间相差一秒，原因是工具用采样时刻代替生成时刻；
修正为从原生标题记录生成时间后通过。时区、完整日期和跨日星期另有固定时钟回归。
先前部分导入日志因同秒同纳秒发生原生历史主键冲突，测试已改为独立纳秒；
这些初始失败不计作通过结果，不以重试修改原生预期值。

## 控制台验证

流程：检查项 → 编辑预测公式 → 保存 → 预览 → 应用；触发器 → 编辑格式化事件名称 → 保存 → 预览 → 应用 → 重新打开确认。
本机 Chrome，`http://127.0.0.1:18104/console/`，1512×861；使用现有浏览器接口，未安装额外自动化框架。
本轮没有改动前端资源。

| 检查 | 结果 |
| --- | --- |
| 页面身份与有效内容 | 正确标题、地址和配置表单；通过 |
| 页面报错遮罩 | 未观察到；通过 |
| 操作与持久化 | 两类规则均显示应用成功，重新打开保持所填值；通过 |
| Console error/warn | 捕获结果为空；通过 |
| 截图 | `validation/console-desktop.png`，保存后的事件编辑页 |

未验证移动端、其他浏览器或本轮新建的可视化编辑器；新规则复用现有表单。
截图来自隔离控制台；协议输入、重启与事件关联通过独立端到端记录验证，不由截图推定。

## 演示与交付

主演示 `http://127.0.0.1:18092/console/` 已停止、完整备份后升级，确认运行程序与交付 arm64 SHA 一致，
WAL v6 升至 v7，健康/就绪正常，配置修订保持 6，配置文件及 DataWay 目标未修改。
备份 `var/execution-coverage-upgrade/console-demo-before-v7.tar.gz` 包含凭据，仅留在本机，不收入交付包。
旧进程的可执行路径已被先前构建替换，无法读取旧进程散列；升级前实际检查点为 v6，未将旧文件散列冒充进程身份。
原 SNMP 与来源同步独立演示未升级。

源码、Linux arm64/amd64 程序、容器镜像、systemd/配置示例、来源摘要、变更补丁和验证记录位于
`dist/execution-coverage/`；`manifest.json` 记录构建身份，`SHA256SUMS` 校验交付文件。
本轮未推送远程，也没有标记完整兼容发布。未声明未经测量的吞吐、内存或 24 小时稳定性结果。

```sh
make test
make check
python3 scripts/zabbix-semantics.py --version 6.0 --execution-only
python3 scripts/zabbix-semantics.py --version 7.0 --execution-only
python3 scripts/zabbix-semantics.py --version 7.4 --execution-only
# 不加 --execution-only 时同时执行既有预处理、发现、Trigger、SNMP 等样例。
```

原生捕获固定镜像摘要并保存历史真实纳秒和计算时刻。6.0 无 `history.push`，逐条发送并仅重试失败值；
日志样本使用不同纳秒，避免同秒样本主键冲突。早期失败记录保留在工作区，最终成功另存。
对照数值容差为绝对 1e-5 或相对 1e-6；这不是任意病态序列的逐位数值等价证明。

## 尚未完成

季节函数、全部函数类型/参数和长期历史/趋势；全部内置宏的位置、值格式和转义；
恢复表达式函数宏等未列出的事件语义；嵌套 LLD、完整生命周期和自动资产填充；
原生 JavaScript 缓存与错误重置及所有预处理组合；全局事件关联；真实 Windows/eventlog；
至少 24 小时持续运行、宿主机断电及完整证书吊销验收。上述项目继续作为发布门槛。

官方参考：[预测函数](https://www.zabbix.com/documentation/7.4/en/manual/appendix/functions/prediction)、
[宏位置](https://www.zabbix.com/documentation/7.4/en/manual/appendix/macros/supported_by_location)、
[表达式宏](https://www.zabbix.com/documentation/7.4/en/manual/config/macros/expression_macros)。
