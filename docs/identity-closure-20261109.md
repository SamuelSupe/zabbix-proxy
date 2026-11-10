# 配置身份迁移、启停与模板生命周期补齐

本轮为 WAL v24，继续使用独立 metric / logging / keyevent / object WAL 和约定的模拟 DataWay。针对上一轮明确列出的身份、改名、手工启停和模板删除缺口完成实现及固定版本对照；`fully_compatible` 仍为 false，不能把本报告等同于任意 Zabbix 配置的完整兼容证明。

## 已实现

| 能力 | 行为 |
| --- | --- |
| 直接主机下检查项 / Trigger 原型身份 | API 补读发现规则、检查项原型和 Trigger 原型的原生 ID；不同 Server 地址隔离来源。原型改名、key 改名和规则 key 改名保留实例及历史；删除重建生成新身份 |
| Trigger 原始表达式 | 从原生 function ID、item ID 和参数还原引用，保留用户宏。兼容 API 返回的 `name` / `function` 字段，避免使用会改变宏定义的表达式展开结果 |
| API 主机改名 | 已同步主机继续按原生 ID 跟踪，保留原选择名；即使原名称被其他主机复用，也不切换到新对象。本地允许 IP、宏及其他覆盖策略继续绑定原主机。选择缺失、权限不足或返回其他 ID 时保留上次有效配置 |
| 静态主机身份 | 本地 `source_id` / API 来源身份作为连续性依据；首次补充身份但名称不变时保留已有 WAL 身份。改名保留 item ID、历史、问题、游标及状态；旧名称被新对象复用时隔离身份 |
| 离线无 UUID 迁移 | 支持显式 `previous_host`、原型 `previous_key`；相应来源身份随后持久化。也支持先为未改名原型固定 `source_id`，再改 key。无法匹配的原型迁移拒绝发布，不依赖对象顺序或外观猜测 |
| Trigger 跨主机引用 | 保留被引用对象的身份，并重绑定旧图中真实引用；跳过引号内的正则 / 日志搜索文本以及依赖的显示名称。同批改名且旧名被新发现主机复用时，新主机自己的引用不被错误改写 |
| 计算项与事件表达式宏 | 这些字段在原生中按文本查询名称。主机改名不自动修复其中的旧名称；无法解析时为不支持 / `*UNKNOWN*`，不按零计算。显式修改公式后恢复。已打开问题保留冻结标题 |
| 禁用 / 启用 | 主机、检查项、Trigger 保留在持久图中，暂停执行但不丢失历史及开放问题；重新启用沿用身份。禁用的 Trigger 不解析执行无效宏，但仍可保留依赖身份 |
| 手工修改发现对象状态 | 本机管理命令支持发现主机、检查项和 Trigger 启停；状态与 WAL 同步提交，跨重启及重新发现保留。配置对象应编辑源文件，不能通过该接口绕过配置发布 |
| 模板删除与重建 | 清除已删除模板生成的对象；保留其他对象。相同名称 / key 的新模板对象获得新 item ID，不能继承被删除对象的历史及问题 |
| 配置验证与预览 | 对实际投影后的完整图校验，保留冲突及悬空依赖阻断；按稳定身份显示改名为修改，避免误报删除所有旧对象再新增 |

API 选择的持久绑定属于已有选择的延续。要把一个选择重新绑定到已经复用旧名称的另一台主机，应先移除该选择并应用，再重新选择。升级前尚未保存原生 ID 且原名称已经消失时，需要显式更新选择 / 迁移声明，不能凭名称反推原生身份。

## 操作

示例 [identity-migration.yaml](../examples/identity-migration.yaml) 展示已经存在 WAL 基线时的声明。检查项 / Trigger 中引用的技术名称应同步修改；计算公式和事件表达式宏尤其需要显式更新。配置引用发现实例时，应在运行中预览完整图；首次启动尚未发现实例时不要预先声明对它的静态 Trigger 引用。

```yaml
hosts:
  - host: new-name
    previous_host: old-name
    source_id: business-host-001
```

```yaml
item_prototypes:
  - key: new.sensor[{#ID}]
    previous_key: old.sensor[{#ID}]
    value_type: uint
```

`source_id` 应长期固定；切换为另一个非空来源 ID 代表不同对象。保留迁移声明可支持后续重新加载，但显式稳定 ID 的匹配优先。离线文件若没有任何身份信息或明确迁移声明，无法区分改名与删除后新增。

```sh
zabbix-proxy set-discovered-state -config proxy.yaml -host h -item 'sensor[a]' -enabled false
zabbix-proxy set-discovered-state -config proxy.yaml -host h -trigger GATEWAY_TRIGGER_ID -enabled true
zabbix-proxy set-discovered-state -config proxy.yaml -host discovered-host -enabled true
```

命令仅连接服务账号持有的 0600 Unix socket；不新增未经认证的 TCP 写接口。每次只选择主机、检查项或 Trigger 中的一个对象。

## 原生验证

官方固定版本 **6.0.49 / 7.0.32 / 7.4.16**，每版本 30 个新阶段，共 **90 个阶段**。实际调用网关 API 同步路径，再用相同数据序列比较：

- 直接原型名称 / key / 规则 key 改名、原型和 Trigger 删除重建。
- 手工禁用、重新发现、重新启用检查项和 Trigger。
- 静态主机改名；原 API 选择名不变；旧名被其他主机复用。
- 跨主机计算进入不支持、显式修正后恢复；事件表达式宏不擅自修改名称，问题恢复与再次触发。
- 模板关联、删除、同名重建，以及配置主机 / 检查项 / Trigger 的禁用和重新启用。
- 比较实际字段、支持状态、历史、持久身份、问题关联、冻结标题及 Trigger 状态。每阶段重新打开 WAL。

成功捕获：

| 版本 | 证据目录 |
| --- | --- |
| 6.0.49 | `test-results/semantics-6.0-20261109-154950-18338` |
| 7.0.32 | `test-results/semantics-7.0-20261109-154951-18348` |
| 7.4.16 | `test-results/semantics-7.4-20261109-154949-18311` |

```sh
python3 scripts/zabbix-semantics.py --identity-closure-only --version 7.4
python3 scripts/zabbix-semantics.py --identity-closure-only --version 7.4 \
  --replay-comparison test-results/semantics-7.4-20261109-154949-18311
```

自定义 key 的输入由测试程序通过 Agent 协议发送。真实 Agent / Agent2、TLS 及长期运行分别记录，不把模拟输入称为真实采集。开发期失败捕获仅用于定位问题，不作为通过证据交付。

## 运行验证与保留边界

- 双架构 race 测试、静态检查与构建；新 90 阶段和上一轮 81 案例回放；旧主机图、关联 / 嵌套发现、预处理、历史、预测、季节基线及 trendstl 捕获回放分别保留日志。回放没有重新运行对应原生 Server。
- 真实 Linux Agent / Agent2 的明文、证书及 PSK 组合，以及单独 TLS 1.3 PSK 检查，保留二进制哈希和运行结果。
- v23→v24 升级验证队列 ID / 载荷 / stream / 重试状态与发现对象保留，旧 reader 拒绝新状态；恢复、非 root 只读镜像及控制台实际交互分别验证。
- 新增 `scripts/stability-soak.py`，记录固定混合负载的确认速率、积压、恢复耗时、WAL 字节数及容器内存。短测结果和正在进行的 24 小时运行分开保存；运行未满 24 小时不计为通过，也不称为容量上限。

最终短测为 120.7 秒、每批 100 个数值样本加日志 / 文本 / 主机观测，实际确认约 101.55 值/秒，观测到的最大待发送积压为 2515；模拟下游恢复后队列排空。容器内存采样约 36.68 MiB、对应采样 WAL 约 9.50 MB；这些是该固定短测的观测值，不是容量上限，也不能证明长期无增长。详细序列保存在交付包验证记录。

最终二进制的 24 小时测试于 **2026-11-09 16:05:42（Asia/Singapore）**启动，目标 20 个数值样本/秒并加入日志、文本及主机观测；预计 11 月 10 日 16:05 后才可能形成完整结果。当前仍在运行，不能计为通过。进度：`var/identity-closure-soak-final-24h.log` 及其中记录的 `test-results/soak-20261109-160542-28384/progress.json`。

主演示控制台已在完整停机备份后升级到 v24，原配置和目标 DataWay 保留；健康和就绪检查均为 200。双架构程序、镜像、源码及验证记录交付在 `dist/identity-closure/`，旧 v23 目录保留作升级基线。

升级前停止服务并备份完整 `state_dir`。v1–23 状态先原子升级为 v24；回滚旧程序必须恢复匹配备份。私有运行备份不进入交付包。

**仍未完成的验收**：Windows/eventlog 实机、完整 24 小时结果、物理断电，以及任意宏位置 / 参数类型 / 异步时序组合的穷尽证明。本轮补齐已列出的实现缺口及具体对照，不承诺未验证配置全量等价。DataWay 继续按用户要求使用模拟服务，投递契约仍为至少一次。

官方接口依据：[检查项原型](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/itemprototype/get)、[Trigger 原型](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/triggerprototype/get)、[主机更新](https://www.zabbix.com/documentation/7.4/en/manual/api/reference/host/update)。具体行为结论以上述固定版本的实际运行为准。
