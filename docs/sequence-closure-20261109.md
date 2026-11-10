# 四项兼容补齐：函数契约、逐样本时序、配置身份与运行验收

范围是 Zabbix Agent / Agent 2 和 SNMP 的采集、配置迁移及模板执行。WAL 仍为 v24，四个 DataWay 通道继续各自缓存；本轮不需要存储格式迁移。

| 验收项 | 本轮结果 | 剩余边界 |
| --- | --- | --- |
| 模板执行契约 | 对照三个官方版本的表达式函数清单。补齐 `rand()`、7.x 表达式的 `jsonpath()` / `xmlxpath()`，修正统计函数与变参边界，补齐 Trigger 状态宏的版本行为。63 个原生函数用例通过 | 清单验证函数名与本轮参数数量；所有参数类型、宏位置、函数和 LLD 组合还没有逐项获得原生证据 |
| 样本与事件时序 | 120 个完整对照阶段通过。覆盖同秒、乱序、重复、计数器重置、预处理缓存重启、MULTIPLE、显式恢复与跨批关联 | 不宣称与原生后台并发调度等价；6.0.49 的纳秒探针触发原生数据库错误，独立记录 |
| 配置与积压 | API 普通检查项使用原生 ID 保留身份。三版本实测改 key、主机改名及宏变更；另用真实 WAL 回归验证解绑、改名、宏变更和已确认积压同时发生 | API 保证覆盖直接定义的普通检查项；继承项的所有解绑、再链接组合尚未穷尽 |
| 容量与故障 | 最终二进制验证整批拒收、断点恢复、丢失响应和四通道积压排空；独立 tmpfs 验证真实磁盘写满 | 24 小时测试单独记录；物理断电和 Windows 实机仍未验收 |

## 函数与状态宏

[函数契约](contracts/zabbix-functions.json) 来自固定官方 Web 镜像内的 `CMathFunctionData.php` 和 `CHistFunctionData.php`，保留镜像摘要及源文件哈希。6.0.49 / 7.0.32 / 7.4.16 分别列出 106 / 108 / 111 个不同名称。测试按版本核对名称和参数数量边界，并用实际 Server 确认支持状态、默认值、错误分支和数值结果。名称存在不能证明所有参数类型和计算路径等价。

表达式的 `jsonpath(value,path[,default])` / `xmlxpath(value,path[,default])` 只在查询无匹配时使用默认值；格式或路径非法仍返回错误。匹配到 JSON null 或 XPath 空字符串不会被当作缺失。6.0 不接受这两个表达式函数，已有的预处理操作独立适用。

`{TRIGGER.VALUE}` 在 6.0.49 / 7.0.32 的问题与恢复表达式中使用已持久化的 Trigger 状态，重启仍可继续原问题。7.4.16 的同一原生用例保留宏字面量，没有触发 6.0/7.0 中出现的问题；网关按配置的来源版本对齐这项观察。不要把 6.0/7.0 的迟滞表达式原样迁移到 7.4，先核对源 Server 的具体版本和表达式结果。官方参考：[函数总表](https://www.zabbix.com/documentation/7.4/en/manual/appendix/functions)、[字符串函数](https://www.zabbix.com/documentation/7.4/en/manual/appendix/functions/string)、[宏适用位置](https://www.zabbix.com/documentation/7.4/en/manual/appendix/macros/supported_by_location)、[7.4 上游问题记录](https://support.zabbix.com/browse/ZBXNEXT-10832)。

## 原生序列证据

| Server 版本 | 函数案例 | 采样与配置变化 | 跨批关联 | 迟滞与恢复 | 纳秒速率 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 6.0.49 | 21 | 22 | 5 | 11 | 原生 PostgreSQL 错误 |
| 7.0.32 | 21 | 22 | 5 | 11 | 3 |
| 7.4.16 | 21 | 22 | 5 | 11 | 3 |

通过 Agent 协议发送测试数据，固定样本的 clock、ns、值、session 和 ID；除专门的去重用例外不重发。保存原生包和响应、历史条数和时间、预处理值、计算项值及状态，以及问题/恢复的时间、标题和关联。网关使用自己的 item ID 空间，回放按 key 匹配输入，核对配置变更前后同一检查项的持久 ID。重复包的历史条数一致；原生和网关的响应计数不作为等价契约。计算项比较原生已完成采样后的观察值，不能据此推断后台轮询时刻相同。

6.0.49 在两个相隔 1 ns 的样本后，Server 尝试把未引用的 `NAN` 写入 PostgreSQL，报 `column "nan" does not exist`。该探针的捕获停在第一步，不计为通过；对照器会拒绝这种不完整数据。7.0.32 和 7.4.16 同一探针在短间隔时保持不支持状态，后续第三个值到达后恢复计算。测试程序通过协议发送自定义 key；这批结果不替代真实 Agent 和 TLS 矩阵。

在 OrbStack 中复现：

```sh
python3 scripts/zabbix-semantics.py --function-contracts-only --version 7.4
python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.4
python3 scripts/zabbix-semantics.py --sequence-closure-only --version 7.4 \
  --replay-comparison /absolute/path/to/capture
```

将版本换为 6.0 或 7.0 可运行相应矩阵。使用 `ZABBIX_SEQUENCE_CASES` 可以选择其中一个用例；6.0.49 默认排除已知失败的纳秒探针，设置 `ZABBIX_SEQUENCE_CASES=nanosecond-rate` 可显式复现。捕获保留镜像摘要，回放只重新执行网关对照。

## 配置切换与积压

从 API 读取配置时，网关额外查询直接定义的普通检查项的原生 ID；只有配置导出与身份读取一致才接纳候选。首次成功同步给相同 key 的现有定义补齐来源身份，之后更名可保留历史、预处理及开放问题关联。若在身份补齐之前已改 key，网关无法可靠推断它是同一项。新同步需要 `item.get` 权限。

本地回归用例先接收并持久化旧配置的样本，再解除继承、改变 host/key 和宏，重启后才处理。旧样本按旧倍率和阈值生成问题，新样本按新倍率处理并恢复同一问题；历史按样本连续保留。这验证网关自己的 WAL 契约，未将原生 Server 在收件积压时的配置解释方式列为相同。

## 运行证据

Linux arm64 / amd64 全仓 race 测试、vet、构建及原生捕获回放通过。双架构镜像以 UID 10001、只读根文件系统启动，完成真实 Net-SNMP 采集、管理 API 配置发布和 DataWay 凭据变更；模拟 DataWay 写入由独立的 WAL 故障测试和混合负载测试验证。本轮没有修改前端。

最终 arm64 二进制在确认收件后被强杀，重启后以相同 ID 重发，既有两条输出没有被重新生成。待发送容量上限为 3、已有 2 条待发送时，包含 2 条新值的批次被整批拒绝，历史与积压没有变化；恢复下游后重发，两条均被确认和投递。模拟 DataWay 收件后丢弃响应，重试载荷与事件 ID 保持稳定。2 MiB tmpfs 独立测试覆盖真实 ENOSPC 下的收件失败和检查点失败，先前确认的数据仍能恢复。401 / 503 暂停与退避、坏数据批次隔离由同版自动化测试覆盖。

同一 arm64 二进制在 121.11 秒的混合短测中确认 12,051 个值，约 99.51 值/秒。模拟下游不可用时观测到 3,020 条待发送记录；停止输入后约 0.15 秒完成最终排空，失败队列为零。模拟 DataWay 收到 11,700 条 metric、117 条 logging、357 条 keyevent 和 13 条 object。最后一次采样 WAL 为 10,035,087 字节，容器内存约 27.97 MiB。排空时间指停止输入后的最后一段，采集期间已并行恢复投递；此固定负载不代表容量上限。

交付和运行的准确身份见 `dist/sequence-closure/manifest.json`。24 小时负载使用本轮固定 arm64 二进制和模拟 DataWay，输出实时进度到 `test-results/soak-20261109-184755-13602/progress.json`。同一二进制的首轮长测在文件替换时读取候选配置失败而中止：监测改为从运行进程的控制套接字取状态，并重新启动。首轮失败记录和旧二进制的长测独立保留，均不计为本轮长测通过。
