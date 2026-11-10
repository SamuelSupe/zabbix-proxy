# 季节基线执行补齐（WAL v8）

trendstl 及当前 WAL v9 见 [本轮 STL 报告](trendstl-coverage-20261108.md)。

日期：2026-11-08，Asia/Singapore。接续 [预测与事件语义报告](execution-coverage-20261108.md)。
本轮补齐 `baselinewma()` 与 `baselinedev()`。完整兼容发布仍被阻断，`fully_compatible=false`。
保持本地 WAL、Agent/SNMP、本地配置优先和 DataWay metric/keyevent；DataWay 按用户要求使用模拟服务。

## 已实现行为

两种函数可用于计算项、Trigger 及事件表达式宏，复用控制台现有公式输入，无新增页面。
支持小时、日、周、月、年季节，数据周期/偏移和主机所继承的网关时区。
配置预检验证引用、数值类型、参数个数、季节单位和周期对齐；未知引用、非数值数据和不合法参数会阻断发布。

- 先从本地持久化的小时趋势计算每个周期的平均值，按采样数量加权；整数小时均值先截断，再参与周期合并。
- `baselinewma` 排除当前周期，最近的历史周期权重最高；缺失周期跳过，但不重新编号其余周期的权重。
  当前周期缺失不影响基线；全部历史周期缺失返回 Unknown。
- `baselinedev` 对当前周期与可用历史周期计算总体标准差及偏离程度。当前周期缺失或不足两个可用周期时保持 Unknown；
  标准差小于原生 epsilon 时返回零。空周期与损坏/无法表示的趋势状态分开处理，后者不能被当作缺失周期跳过。
- 月/年偏移从原始计算时刻对齐并截断不存在的月日；周周期与年季节按 ISO 周年对齐，必要时把第 53 周截到第 52 周。
  按时区的实际小时遍历夏令时周期，支持 23/25 小时的日期。
- 纯趋势 Trigger 复用日历边界调度，并持久化已计算边界。同一边界内重启不重复生成 MULTIPLE 问题。
  混用实时历史函数的表达式仍走原有采样/定时路径。本轮未据此宣称完整原生 Trigger 调度等价。

**基线需要历史趋势。** 从 Zabbix Server 同步的是配置，不包含历史/趋势迁移；新安装网关要先积累足够的本地趋势。
旧周期缺失时按上述规则计算或返回 Unknown，不能用零值补齐。请设置足够长的 `trends` 保留时间；关闭历史不等于关闭趋势。

资源边界：最多 10000 个季节；数据周期按原生规则不超过约 366 天；每次计算最多涉及 100000 个小时范围。
超过边界会被预检拒绝，因日历长度变化在运行时超过总小时限制时返回 Unknown。这些是明确的实现上限，不代表支持任意长度的原生配置。

## 存储升级

WAL 检查点为 v8，阻止旧程序读取包含新基线函数的已确认配置。v1–v7 可以升级，保留队列、去重与游标，帧布局不变。
升级前停止服务并备份完整配置、凭据与状态目录；离线管理命令也可能触发升级。降级必须恢复匹配备份。

## 实际验证

| 验证 | 实际结果 |
| --- | --- |
| 两种 Linux 架构 | OrbStack 中 arm64/amd64 完整 `go test -race ./...`、`go vet ./...` 通过；最终预检和边界回归再次通过。 |
| 原生基线函数 | 6.0.49/7.0.32/7.4.16 各 48 组，7.4.16 纽约时区另 56 组，共 200 组：180 个数值及 20 个 Unknown，全部逐项匹配。amd64 Go 回放同样 200 组通过。 |
| 官方日历参考 | 7.4.16 源码中的 14 组基线窗口样例在两架构通过，含月份末日、闰年、ISO 跨年/第 53 周和 DST 长日。 |
| 已有原生语义 | 三版本既有预处理、历史计算、预测、事件宏、主机原型、Trigger 生命周期及真实 SNMP/Trap 等完整捕获在新代码上回放通过。 |
| 真实 Agent | 最终 arm64 程序通过三版本 × Agent/Agent 2 × 明文/证书/PSK，54 项基本采集及 36 项依赖/计算输出，共 90/90。本轮未重复深度 Agent 脚本或真实 Windows。 |
| 持久化与配置 | Agent ACK 丢失、SIGKILL、下游断连和响应丢失通过，重试保持载荷；配置报告、预览、热更新及 LLD 恢复脚本通过。v1–v7 升级保留队列和去重，实际旧 v7 程序拒绝 v8。真实 ENOSPC 沿用上轮结果，本轮未重复。 |
| 实际基线路径 | 协议输入三个历史周期，关闭原始历史、保留趋势，计算得到 18.333333333333332 并发送 metric；问题事件包含基线，网关重启后恢复仍关联同一问题。 |
| 运行镜像 | 两架构 UID 10001、只读根目录，JavaScript、SNMP、内嵌控制台、认证发布和 DataWay 配置更新通过。 |

首轮 API 预检拒绝 `2d:now/h` 作为基线周期；本轮补上“偏移单位不得小于数据周期单位”的校验，
并使用合法的重叠周期 `2d:now/d` 对照，失败日志保留，不将失败或未运行的检查计入通过。
测试中的趋势表由固定规则构造，并非从生产环境复制。

## 控制台验收

本机 Chrome，`http://127.0.0.1:18106/console/`，1512×861。
流程为检查项 → 编辑 `baselinewma` 的季节数量 → 保存 → 预览 → 应用 → 再次打开。
页面确认公式由 3 改为 4；独立检查 DataWay 模拟接收值由 18.333333333333332 变为 20，证明发布影响实际计算。

| 检查 | 结果 |
| --- | --- |
| 页面身份与有效内容 | 正确地址、标题和计算项表单；通过 |
| 报错遮罩 | 未观察到；通过 |
| 保存、发布、重新打开 | 显示已应用且保持新公式；通过 |
| Console error/warn | 捕获为空；通过 |
| 截图 | `validation/console-desktop.png`，已保存的基线公式 |

本轮未修改前端资源；复用既有控制台，没有安装额外浏览器自动化框架。未检查移动端及其他浏览器。
此隔离控制台在验收后关闭；主演示仍为 18092。

## 交付与演示

`dist/seasonal-coverage/` 包含源码、两架构程序与容器镜像、配置/systemd 示例、变更补丁、来源摘要及验证结果。
`manifest.json` 记录构建和验证身份，`SHA256SUMS` 校验交付文件；补丁基于上轮 `execution-coverage` 源码。
主演示已在完整备份后从 WAL v7 升至 v8，修订保持 6，配置文件和 DataWay 目标未改，运行程序身份与 arm64 交付一致，健康/就绪通过。
备份 `var/seasonal-coverage-upgrade/console-demo-before-v8.tar.gz` 含凭据且权限为 0600，仅留在本机，不收入交付。
其他 SNMP 和来源同步独立演示未升级。本轮未推送远程，未宣称新吞吐容量、24 小时稳定性或完整兼容发布。

```sh
python3 scripts/zabbix-semantics.py --version 6.0 --baseline-only
python3 scripts/zabbix-semantics.py --version 7.0 --baseline-only
python3 scripts/zabbix-semantics.py --version 7.4 --baseline-only
python3 scripts/zabbix-semantics.py --version 7.4 --baseline-only --timezone America/New_York
```

基线对照先向隔离的原生 PostgreSQL 趋势表写入可复现的趋势，再由真实 Server 的计算项求值。
网关回放相同趋势。此方式验证基线执行，不能代替 Agent 历史入库或原生趋势聚合验证；后者沿用已有采集与趋势回归。
数值容差为绝对 1e-6 或相对 1e-6，Unknown 也逐项对照。原生 Server 为 arm64；amd64 Go 回放相同捕获，不冒充另建 amd64 原生 Server。
官方源码包中的 `tests/libs/zbxtrends/zbx_baseline_get_data.yaml` 用于固定时刻的月末、闰年、ISO 周和夏令时窗口对照，
通过环境变量 `ZBX_BASELINE_REFERENCE` 指定其路径运行 `TestNativeBaselineCalendarReference`；不把静态样例等同于运行真实 Server。

## 未完成项

`trendstl` 分解与异常率、全部函数参数/类型边界和长期趋势验收；全量内置宏和恢复表达式函数宏；
嵌套 LLD、完整生命周期及自动资产；JavaScript 缓存/错误重置与所有预处理组合；全局事件关联；
真实 Windows/eventlog、24 小时运行、宿主机断电及完整证书吊销测试。完整兼容仍为未完成。

官方参考：[趋势函数与基线语义](https://www.zabbix.com/documentation/7.4/en/manual/appendix/functions/trends)。
