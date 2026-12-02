---
title: SNMP 与 ICMP
description: 直接轮询网络设备，配置 Trap、Inform、网络设备对象和 ICMP 探测。
---

网关直接采集 SNMP v1/v2c/v3，使用 UDP 或 TCP，无需额外的 Agent。在控制台进入 **数据采集 → SNMP** 管理设备。设备与 Agent 主机共享技术名称和底层配置。

## 配置轮询

```yaml
hosts:
  - host: core-switch
    snmp_interfaces:
      - id: snmp1
        main: true
        address: 192.0.2.20:161
        version: 2c
        community_file: secrets/switch-community
        combined_requests: true
    items:
      - key: system.uptime
        mode: snmp
        snmp_oid: sysUpTime.0
        value_type: uint
        delay: 30s
        timeout: 3s
```

每个接口使用唯一 ID，至多一个主接口。检查项可用 `snmp_interface` 指定接口。SNMPv3 配置用户名、安全级别以及所需认证/加密文件。生产凭据使用服务账户可读的私有文件。优先使用数字 OID；厂商 MIB 通过进程启动环境的 `MIBS` 和 `MIBDIRS` 加载。

| OID 形式 | 用途 |
| --- | --- |
| 普通 OID、`get[OID]` | 读取单值。相同接口和超时的普通 OID 可合并。 |
| `walk[OID,...]` | 遍历一个或多个根。v2c/v3 使用 GETBULK，v1 使用 GETNEXT。 |
| `OID[index,indexOID,value]` | 匹配索引列的完整值，再读目标列。 |
| `discovery[{#MACRO},OID,...]` | 按完整索引后缀拼接发现行。 |

7.x 支持 SNMP walk / get 格式和相应预处理。用控制台“从设备采集并测试”核对 OID 或预处理输出，试跑使用独立状态。启用的 SNMP 设备默认每 5 分钟生成 `snmp_object`，可用 `snmp_objects.enabled`、`interval` 和 `device_namespace` 调整。

## 接收 Trap 和 Inform

用 `snmp_traps.listen: 0.0.0.0:1162` 启用原生 UDP 入口，或用 `snmp_traps.file` 沿用 Snmptrapd/SNMPTT 生成的 `ZBXTRAP` 文件。使用同一通知源时只选一个入口。以上入口是启动配置。

接收器按设备接口的来源与凭据校验 UDP 通知；设备从其他地址发包时配置 `trap_sources`。为接口配置 `mode: snmptrap`，Key 使用 `snmptrap[正则]` 或 `snmptrap.fallback`。v2c/v3 Inform 提交 WAL 后才确认。普通 UDP Trap 无确认；文件入口按持久游标读取，轮转时保留未读完的旧文件。输出为 [日志](../dataway/)。

## ICMP 可达性

使用 `mode: icmp` 和 `icmpping`、`icmppingloss`、`icmppingsec`。支持裸键或空参数。未设置 `icmp_interface` 时优先选择主 Agent 接口，其次主 SNMP 接口。每轮发送三个 Echo。全丢包时，三项分别返回 0、100、0。DNS、命令或权限错误属于采集失败。参见 [Linux 系统权限](../deployment/)。

[完整 SNMP 示例](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/examples/snmp.yaml) · [协议细节与原始验证](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/snmp.md)
