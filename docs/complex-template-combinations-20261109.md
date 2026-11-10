# 复杂模板组合：过滤、覆盖、依赖和版本默认值

本轮继续针对真实执行差异补齐。WAL 格式保持 v24，metric / logging / keyevent / object 四个输出通道不变；本报告不代表任意 Zabbix 配置均已完整兼容。

## 实现修复

| 已复现问题 | 修复后的行为 |
| --- | --- |
| 缺失 LLD 宏被当作 false，`not A` 反而发现资源 | 保留 Unknown，沿用原生 and / or / not 三值逻辑；只有最终仍为 Unknown 才报告诊断。其他有效行继续处理 |
| 覆盖过滤器无法区分缺失值与不匹配 | Unknown 的覆盖不执行，也不触发 stop；后续覆盖继续处理，保留诊断 |
| 导出文件省略默认值后套用了本地默认值 | 导入时恢复来源默认值：6.0 history=90d，7.0/7.4 history=31d；依赖项、嵌套发现和 Trap 的默认 delay=0，其余采集项默认 1m。显式的 history=0 等值保持不变；本地 YAML 的默认值保持原契约 |
| 某行 key 冲突或重复行导致整批发现失败 | 跳过冲突对象并保留诊断，其他资源和 Trigger 继续生成。依赖于被跳过主项的整条依赖链同时跳过，不能误接到同 key 的静态对象 |
| JSONPath 提取到 null 被误判为缺失 | 将有效 null 保留为宏文本 `null`；路径不存在仍属于缺失。对象和数组按 JSON 文本展开 |
| 直接 LLD 宏不区分来源版本的复合类型 | 7.4 接受对象、数组、null；6.0/7.0 仅接受字符串、数值、布尔值。JSONPath 路径提取在三个版本都接受上述 JSON 值 |

导入默认值递归应用到检查项和发现原型。已经持久化的收件仍绑定旧快照，不以新默认值重新解释；新的导入或配置发布才使用修正后的定义。升级无需新的 WAL 格式迁移。

## 原生对照范围

固定官方 **6.0.49 / 7.0.32 / 7.4.16** Server 和 Web 镜像摘要，按相同逻辑输入阶段，通过正式导出解析、持久收件、预处理、发现、依赖项和 Trigger 执行路径比较配置与采样完成后的稳定结果。

- 缺失宏的 negation、AND / OR / AND_OR、自定义公式、存在 / 不存在和短路诊断。
- Unknown 覆盖与 stop、多条覆盖对 delay / history / trends / severity 的优先级、叠加标签、匹配但操作不命中的 stop。
- 原型名称与展开后名称的精确匹配。
- 精确上下文、正则上下文与默认宏，二级依赖预处理，Trigger 原型依赖、问题、恢复与再次触发。
- 静态 key 冲突、重复行以及依赖链的隔离。
- JSONPath 与直接 LLD 宏的复合类型、null、名称展开和版本差异。
- 7.4 增加嵌套发现、父上下文、Unknown 子过滤与发现原型覆盖组合。

比较检查项集合、名称、启停、周期、历史/趋势保留、标签、实际预处理值、Trigger 设置和依赖、问题标题/状态及规则诊断是否存在；每个采样阶段后重新打开 WAL。该矩阵使用测试程序通过真实 Agent 协议向原生 Server 输入自定义 key，不称为真实 Agent 采集测试。为等待缓存和采样完成，原生端可能重发同阶段值；本矩阵比较最终值和 SINGLE 模式的问题状态，不用于证明重复样本计数、速率或历史时间窗的逐样本等价。这些函数的旧原生序列回归单独记录。

捕获程序先确认主动配置已进入原生缓存，再等待发现和简单基准 Trigger 完成处理，避免把 Server 刚启动时的部分配置当作稳定语义。开发期因缺少这些等待而形成的失败捕获，不作为通过证据。对照器同时识别稳定 ID 与导出的完整依赖引用；此前只识别 ID 的测试误判已修正，没有以此修改正确的生产依赖解析。

## 复现

```sh
python3 scripts/zabbix-semantics.py --complex-combinations-only --version 6.0
python3 scripts/zabbix-semantics.py --complex-combinations-only --version 7.0
python3 scripts/zabbix-semantics.py --complex-combinations-only --version 7.4

python3 scripts/zabbix-semantics.py --complex-combinations-only --version 7.4 \
  --replay-comparison /absolute/path/to/capture
```

`ZABBIX_COMPLEX_CASES=nested-filter-overrides` 可只捕获指定案例；该案例只适用于 7.4。运行环境为 OrbStack。回放只执行网关比较，不能表述为重新执行原生 Server。

## 验证结果与边界

原生捕获已通过：

| 版本 | 案例 / 采样阶段 | 证据目录 |
| --- | --- | --- |
| 6.0.49 | 24 / 33 | `test-results/semantics-6.0-20261109-163324-45846` |
| 7.0.32 | 24 / 33 | `test-results/semantics-7.0-20261109-163832-48813` |
| 7.4.16 | 25 / 34 | `test-results/semantics-7.4-20261109-163832-48814` |

合计 **73 个案例、100 个采样阶段**。7.4 嵌套组合实际仅生成 `value[a,x]`、`value[a,z]`，父级 b 被覆盖抑制，缺失宏的子行被跳过并保留子规则诊断；根规则无异常。

- Linux arm64 / amd64 全仓 race 测试、静态检查及构建通过；amd64 在 Apple Silicon 的 OrbStack 中运行。
- 本轮矩阵分别进行双架构回放。原生对象 ID 与网关 ID 属于不同命名空间；本轮比较执行后的图与状态，稳定身份的生命周期回归沿用之前的矩阵。
- 之前的 90 阶段身份迁移和 81 案例配置矩阵进行双架构回放；主机图、全局关联、嵌套发现、预处理、历史、预测、基线、STL、JavaScript/SNMP 扩展的已有捕获在 arm64 回放通过。这些是旧原生捕获的回归，不能计入本轮新捕获数量。
- 两个最终镜像以 UID 10001、只读根文件系统运行，实际 SNMP 采集、受认证配置发布及 DataWay 配置验证通过；前端没有改动。本轮没有重新宣称此前真实 Agent/TLS/Windows 测试为新结果。
- 最终 arm64 二进制进行 120.07 秒固定混合负载短测：确认 12154 个值，约 101.22 值/秒，最大采样积压 2500；恢复后队列排空、失败队列为零。最后一次采样 WAL 为 9510855 字节，容器内存 28 MiB。数据包括数值、日志、文本和主机观测；该结果不是容量上限，也不是 24 小时稳定性证明。

交付程序、镜像、源码、校验和与原生捕获位于 `dist/complex-combinations/`，准确二进制与镜像身份见 `manifest.json`。部署新程序需要重启对应进程，并按常规先停止和备份状态目录。

现有 v24 的 24 小时测试继续使用上一轮固定二进制，不因本轮修改而替换或重新标记其身份；它不能证明本轮二进制已运行 24 小时。本轮短测使用独立目录与二进制哈希。Windows 实机、物理断电，以及任意宏位置、参数类型、异步历史批次的穷尽兼容证明仍不在已通过结果中。DataWay 按约定使用模拟服务，完整兼容状态仍为 false。

参考官方 [LLD 过滤与覆盖契约](https://www.zabbix.com/documentation/7.4/en/manual/discovery/low_level_discovery)。省略字段的默认值还核对了固定官方 Web 镜像内 `C60XmlValidator` / `C74XmlValidator`，并以实际 Server 输出验证。实际运行结果优先于未验证的推测。
