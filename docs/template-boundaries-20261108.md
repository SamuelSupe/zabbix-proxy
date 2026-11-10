# JSONPath 与配置来源读取边界补齐（WAL v10）

后续连续采样预处理和 WAL v11 见 [缓存生命周期报告](preprocessing-state-20261108.md)。本文保留当时记录。

日期：2026-11-08，Asia/Singapore。接续 [trendstl 报告](trendstl-coverage-20261108.md)。
保留独立 Agent/SNMP、本地 WAL、本地字段优先及 DataWay metric/keyevent；未增加依赖。
本轮补齐一批模板执行边界，`fully_compatible=false`，不宣称所有导入规则均正确执行。

## 配置读取异常

上轮配置脚本在原子替换 `candidate.json` 后立即预览，报告仅保留 `source_load`，底层 errno 被丢弃；
CLI 还回退到了空部署基线。这说明候选文件未被读入，但旧记录不足以唯一确认当时的系统错误。
本轮用同样的 Mac 原子替换 → OrbStack bind mount → Go 文件读取路径复现了短暂 ENOENT。
这解释了相同症状；不能把新的复现当成原进程的系统调用追踪记录。

| 读取阶段 | 读取次数 | ENOENT/错误 | 同时发生的宿主替换 |
| --- | ---: | ---: | ---: |
| 原有直接读取 | 491774 | 36874 | 84335 |
| 修复后的共享读取入口 | 443686 | 0 | 105171 |

每段容器读取持续 20 秒，宿主写入线程同时替换文件。两个阶段并非等负载性能对比，不据此推导吞吐容量。
另一次定位复现为直接读取 972697 次、40212 个 ENOENT；修复后的初步检查为 600162 次、0 个错误。
正式结果保存在 `validation/config-source-race/result.json`，复现入口：

```sh
python3 scripts/config-source-race.py
```

修复位于共享 `config.ReadSourceFile()`：仅对 ENOENT 最多进行 10 次、每次 10ms 的等待后重读。
主配置、导入、来源摘要校验、控制台主配置读取和监视器共用该入口。
不缓存旧字节，不重试权限/语法错误，不跳过最终摘要校验。持续缺失仍拒绝候选并保留有效配置。
来源读取诊断现在保留失败操作和系统错误，导入诊断也保留原因，避免只显示笼统的读取失败。

新增回归覆盖短暂缺失、持续缺失、文件替换后的摘要拒绝；完整配置工作流还验证：
不存在的候选使用显式 `-state-dir` 时仍以活动 WAL 为基线；主文件持续缺失不切换修订，恢复后自动加载。
原有发布、来源覆盖、热更新、无关变更保留 LLD、宏变化重置、过期预览拒绝均通过。

## 模板执行补齐

- JSONPath 过滤中的布尔值作为 `true`/`false` 文本，避免把 `true` 当作数值 1，或把 `false` 当作不存在。
- 对象/数组作为 JSON 文本参与过滤，包含空容器的存在判断和比较；null 与缺失保留原有空值语义。
- 名称后缀支持函数链，例如 `$.services[?(@.active == 'true')]~.first()`、`$.rows[*]~.length()`。
  空匹配的名称提取仍报错，不能经 length() 变成 0；后缀之后的下标或属性访问仍拒绝。
- 重复下标在判断路径是否确定之前去重：`$.rows[0,0].name` 返回单值，避免错误输出单元素数组。
- 预处理与 LLD 自定义宏路径共用这些语义。新增 [配置示例](../examples/jsonpath-boundaries.yaml)。

按 [官方 JSONPath 约定](https://www.zabbix.com/documentation/7.4/en/manual/config/items/preprocessing/jsonpath_functionality) 核对，
最终预期来自固定的真实 Server，而非网关自产预期。

## 实际验证

| 验证 | 结果及边界 |
| --- | --- |
| 原生 Zabbix | 6.0.49、7.0.32、7.4.16；每版新增 23 组 JSONPath，共 69 组通过。包含成功、空值和必须失败的情况。 |
| 完整原生捕获 | 三版预处理 72/82/82 共 236 组；原有历史、预测、季节/STL、事件、LLD/主机原型、生命周期及 SNMP/Trap 的完整 arm64 捕获比较通过。 |
| 两架构 Go | arm64/amd64 完整 race 测试与 vet 通过；两架构均回放新三版引擎捕获。原生 Server 为 arm64，不冒充 amd64 原生 Server 验证。 |
| STL 回归 | 上轮 274 组固定捕获在本轮 arm64 上回放通过；新三版捕获中的 UTC 样例随两架构引擎回放通过。 |
| 配置流程 | 主动定位的读写并发复现、持续缺失保持活动基线、恢复、热更新及 LLD 保留/重置通过。 |
| 端到端 | Agent 协议输入 JSON，文本 keyevent 的提取值为 api；LLD 宏生成 service.up[api]，重启后 ID 不变，问题/恢复关联一致；发现文档未作为普通文本发出。DataWay 使用用户认可的 Protobuf 解码模拟服务。 |
| 运行镜像 | arm64/amd64 均以 UID 10001、只读根目录运行；JavaScript、真实 SNMP、内嵌页面、认证发布及 DataWay 配置更新通过。 |
| 存储 | ACK 丢失、SIGKILL、下游断连、响应丢失及稳定重试载荷通过；v1–v9 升级回归通过，实际旧 v9 程序拒绝读取 v10。 |

本轮未重跑真实 Agent 全矩阵、真实 Windows/eventlog、ENOSPC、宿主断电、24 小时或容量验收；
上轮验证记录保留，不能当成本轮重新执行。

### Chrome 控制台

本机 Chrome，`http://127.0.0.1:18112/console/`，1512×861。
流程：检查项 → 预处理 → 把 active 过滤从 true 改为 false → 试跑得到 db → 保存 → 预览 → 应用 → 重开 → 再次试跑。
预览保留未改动的 LLD 实例；发布后经实际 Agent 协议输入，模拟 DataWay 的文本值从 api 变为 db。
页面身份、内容、无框架遮罩、操作持久化及 Console error/warn 均通过；截图为 `validation/console-desktop.png`。
前端资源未修改，未安装浏览器框架；未验证移动端或其他浏览器。隔离服务验收后关闭。

## 升级与交付

WAL v10 为修正后的 JSONPath 语义建立读取边界；v1–v9 先原子升级检查点再写入，旧程序拒绝 v10。
配置版本继续绑定积压数据；本次修复没有引入每个补丁构建的计算引擎快照，升级后积压中匹配这些 JSONPath 的值会使用修正后的规则。
升级前停止服务并备份完整配置、凭据和 state_dir；降级恢复匹配备份，不能直接用旧程序读新队列。

主演示 18092 已完整备份后从 v9 升至 v10，修订保持 6，配置与 DataWay 目标未改，健康/就绪通过。
私有备份 `var/template-boundaries-upgrade/console-demo-before-v10.tar.gz` 权限 0600，含凭据，仅留本机。
其他 SNMP、来源同步演示未升级。

源码、Linux 两架构程序和镜像、systemd/配置示例、基于 STL 交付源码的补丁、校验摘要及证据位于
`dist/template-boundaries/`；镜像和二进制与实际运行证据逐项匹配。未推送远程。

仍未完成：全部函数类型/参数与长期窗口；全量内置宏及位置语义；嵌套 LLD、完整生命周期和自动资产；
全部 JSONPath/预处理组合、原生 JavaScript 缓存/错误重置；全局事件关联及上述未验收环境。完整兼容发布仍未完成。
