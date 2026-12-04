---
title: 模板迁移
description: 从导出文件或 Zabbix Server 迁移模板，逐项验证采集、预处理、发现与事件。
---

先选少量代表性主机旁路验证。可从 Zabbix 导入 YAML、JSON 或 XML 导出文件，或 [从 Zabbix Server 同步](../server-sync/) 指定主机。

## 导入和补足本地配置

1. 导出主机、使用的模板和所需父模板。保留原始文件，在 `imports` 中按覆盖顺序列出。
2. 为每个导入主机补上 Agent 白名单或 TLS、SNMP 凭据，以及来源无法提供的秘密宏。保持技术主机名和完整 item key 一致。
3. 用兼容报告找到阻断字段；检查报告的对象路径和字段来源。支持的项可继续迁移。对未覆盖类型、参数或语义，修改模板或把相应检查保留在原系统。

```yaml
imports:
  - templates/linux.yaml
hosts:
  - host: linux-01
    transport: unencrypted
    allowed_ips: [192.0.2.10/32]
```

## 验证同一组行为

- **采样**　确认 Agent 端已配置插件、SNMP OID/接口可达，检查实际值类型、单位、标签与采样间隔。
- **预处理与发现**　选择主机上下文，核对宏替换、依赖项、过滤、原型及失联资源生命周期。用连续样本验证差值和去重。
- **Trigger 与恢复**　以可控输入比较原生和网关的问题、恢复条件、事件名、严重度、标签和故障 ID。
- **投递**　预览并发布后检查四个类别中适用的通道，并查询目标工作空间。保留原配置和状态备份供回退。

现有对照包含 MySQL / PostgreSQL Agent 2 和通用网络设备 / Cisco IOS SNMP 的代表性路径。模板版本、宏、插件和设备组合会影响实际结果。迁移决策见 [兼容性](../compatibility/) 和 [验证记录](../validation/)。
