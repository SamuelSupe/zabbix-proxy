---
title: CLI 参考
description: 查阅运行、配置检查、预览、队列、告警和发现管理命令。
---

运行普通命令时显式指定配置：`zabbix-proxy COMMAND -config /etc/zabbix-proxy/proxy.yaml`。以下标志按命令使用。状态目录的 Unix 套接字 `control.sock` 权限为 0600。在线操作应由有权限访问套接字的本地账户执行。

## 运行与配置

| 命令 | 用途 |
| --- | --- |
| `version` | 显示版本、系统、架构、构建提交。 |
| `run` / `run-cluster` | 启动独立模式 / 读取集群 YAML 启动节点。 |
| `check-config` | 检查候选可否运行。 |
| `compatibility-report` | 输出迁移诊断，支持 `-format json\|text`，缺省 JSON。 |
| `inspect-config` | 检查候选的字段来源；`-active -state-dir DIR` 查看运行中的活动快照。 |
| `preview-config` | 输出影响、阻断原因和 `plan_hash`。离线基线通过 `-against FILE` 指定。 |
| `reload-config` | 通过运行实例应用配置，可用 `-expected-hash HASH` 要求精确计划。 |

## 队列、告警与发现

| 命令 | 用途 |
| --- | --- |
| `status` | 查看积压、失败和配置状态。 |
| `replay-failed` | 把失败队列重新入队。 |
| `problems` | 列出开放问题，需服务在线。 |
| `close-problem -host HOST -trigger ID -fault FAULT` | 使用 `df_fault_id` 关闭允许手动关闭的指定问题，需服务在线。 |
| `set-discovered-state -host HOST -item KEY -enabled false` | 调整已发现检查项的启停。可改用 `-trigger ID` 指定已发现 Trigger；仅传一种对象。需服务在线。 |
| `encrypt-state -state-dir DIR` | 用环境变量指定的密钥离线迁移，见 [存储与恢复](../storage/)。 |

`status` 与 `replay-failed` 优先使用在线套接字，离线需要取得独占写锁。它们也可直接传 `-state-dir`，例如配置文件无法解析时。存储升级可能发生在离线打开期间。
