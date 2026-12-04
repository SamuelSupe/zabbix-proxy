---
title: 配置工作流
description: 区分候选和活动配置，审查差异后热应用，并在源故障时安全恢复。
---

## 检查和对比

```sh
zabbix-proxy compatibility-report -config candidate.yaml -format text
zabbix-proxy inspect-config -config candidate.yaml
zabbix-proxy inspect-config -active -state-dir /var/lib/zabbix-proxy/state
```

前两个命令读取文件和配置源，最后一个通过运行进程查看 WAL 的活动快照。报告显示字段来源、覆盖和诊断。配置可运行表示当前候选通过检查，完整的原生语义需单独验证。

## 预览再发布

使用 `reload_mode: manual` 可让文件或 API 变更先暂存；该策略本身是启动配置。在与现有配置相同的目录准备候选文件，以保留相对路径。

```sh
zabbix-proxy preview-config -config /etc/zabbix-proxy/candidate.yaml \
  -state-dir /var/lib/zabbix-proxy/state > preview.json
```

核对 `changes`、`diagnostics`、`restart_required`、发现对象影响及 `plan_hash`。通过后将审核过的相同文件原子替换到主配置路径，再应用。

```sh
zabbix-proxy reload-config -config /etc/zabbix-proxy/proxy.yaml \
  -state-dir /var/lib/zabbix-proxy/state -expected-hash 'PLAN_HASH'
```

候选或活动修订变化后重新预览。离线可用 `preview-config -against previous.yaml` 以指定文件为基线。SIGHUP 异步触发重新读取；使用 `status` 确认结果。

## 判断热更新与恢复

主机、模板、采集规则、宏、API 来源和 DataWay 地址、凭据引用或批量可以热更新。监听、状态目录、工作池、帧/积压限制、全局 TLS 路径、控制台、Trap 入口和重载策略等启动设置的差异会出现在 `restart_required`。

无效导入、API 中断或计算图失败时保留最后有效快照。成功接收但尚未计算的样本仍使用原配置修订。DataWay 是全局投递目标，切换会影响未确认积压和失败重放，详见 [DataWay 投递](../dataway/)。
