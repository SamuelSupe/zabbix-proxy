---
title: 配置参考
description: 查阅 YAML 的启动默认值、采集对象、来源优先级与配置示例。
---

主配置使用严格 YAML 解析。相对文件路径以主配置所在目录为基准。用 [CLI](../cli/) 校验具体文件，查阅运行实例以确认最终生效的配置。

## 启动与投递

| 字段 | 默认值或作用 |
| --- | --- |
| `listen` | `127.0.0.1:10051`，Agent 入口。 |
| `admin` | `127.0.0.1:10052`，健康端点和可选控制台。 |
| `state_dir` | `var/state`，生产环境配置持久目录。 |
| `workers` | 16，范围 1–1024。 |
| `max_frame` | 16 MiB，字节数，范围 1024–134217728。 |
| `max_pending` | 1000000，记录数上限。 |
| `reload_mode` | `auto` 或 `manual`，默认 `auto`。 |
| `dataway` | `url` 基地址、`token_file` 引用、`batch` 默认 500。`disabled: true` 仅停用 DataWay。 |
| `dataway.prometheus` / `dataway.zabbix_server` | 可选的持久化[转发目标](../dataway/)，默认关闭。 |
| `zabbix_forward` | 可选的热更新 Active Agent 试运行[双写回 Zabbix Server](../server-sync/)，默认关闭。 |
| `tls` / `console` / `snmp_traps` | 全局 TLS 文件、Web 控制台（含 `console.probe_urls` 探测白名单）、Trap 入口。相关启动字段变更需重启。 |

## 采集与计算

| 字段 | 用途 |
| --- | --- |
| `hosts[].host` / `name` | 技术主机名 / 可选显示名。 |
| `agent_interfaces` / `snmp_interfaces` | 按 ID 配置连接，检查项可引用指定接口。 |
| `items[].key` / `mode` / `value_type` | 完整检查项 key、执行模式和值类型。值类型含 `uint`、`float`、`text`、`string`、`log`。 |
| `delay` / `timeout` / `history` / `trends` | 周期、超时、原始历史及数值趋势的保留期。 |
| `preprocessing` / `discovery` / `triggers` | 有序预处理、发现定义及其原型、问题和恢复条件。依赖项使用 `master`，计算项使用 `formula`。 |
| `agent_availability` / `snmp_availability` | 不可达时段、重试间隔、不可用间隔，默认分别为 `45s`、`15s`、`60s`。 |
| `host_objects` / `snmp_objects` | 定期生成 HOST 和 SNMP 设备对象，可分别关闭。 |
| `macros` / `secret_macros` / `vault` | 宏与外部凭据。使用外部秘密宏时配置 [状态加密](../storage/#状态加密)。 |
| `regular_expressions` / `correlations` | 全局正则与事件关联定义。 |

## 来源与覆盖顺序

`zabbix_api` 提供底层定义，`imports` 按列表顺序覆盖，随后应用主文件显式字段。主机按技术名合并，检查项按完整 key 合并。模板关联和宏在发布前展开；显式空集合或零值也可成为覆盖。用 `enabled: false` 禁用项目，省略字段继续继承。查看 [配置工作流](../workflow/) 和 [模板迁移](../migration/)。

`semantics_version` 用于固定执行语义；导入文件也可携带源版本语义。`timezone` 影响依赖本地时间的执行路径。完整配置与按功能划分的 YAML 位于 [examples 目录](https://github.com/SamuelSupe/zabbix-proxy/tree/main/examples)。
