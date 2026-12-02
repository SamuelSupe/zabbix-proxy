---
title: SNMP & ICMP
description: Poll network devices directly and configure traps, informs, network device objects, and ICMP.
---

The gateway polls SNMP v1/v2c/v3 directly over UDP or TCP. Use **Data collection → SNMP** in the console to manage devices. Devices share technical names and underlying configuration with agent hosts.

## Configure polling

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

Use a unique ID for each interface and at most one main interface. An item can set `snmp_interface` explicitly. For v3, configure the security name, level, and required authentication or privacy files. Keep production credentials in private files readable by the service user. Prefer numeric OIDs. Load vendor MIBs using the process environment's `MIBS` and `MIBDIRS`.

| OID syntax | Use |
| --- | --- |
| Plain OID, `get[OID]` | Read a single value. Plain OIDs sharing an interface and timeout can be combined. |
| `walk[OID,...]` | Walk one or more roots. v2c/v3 use GETBULK, while v1 uses GETNEXT. |
| `OID[index,indexOID,value]` | Match the full index column value and read the target column. |
| `discovery[{#MACRO},OID,...]` | Join discovery rows by full index suffix. |

Zabbix 7.x SNMP walk/get syntax and corresponding preprocessing are supported. Use the console's live collection trial to check an OID or preprocessing output in isolated state. Enabled SNMP devices produce an `snmp_object` every five minutes by default. Configure `snmp_objects.enabled`, `interval`, and `device_namespace` to adjust this.

## Receive traps and informs

Set `snmp_traps.listen: 0.0.0.0:1162` for native UDP, or use `snmp_traps.file` to read a Snmptrapd/SNMPTT `ZBXTRAP` file. Route each notification through one input. The listeners are startup settings.

The receiver validates UDP notifications against device sources and credentials. Set `trap_sources` if a device sends from another address. Use `mode: snmptrap` with `snmptrap[regex]` or `snmptrap.fallback` on the interface. v2c/v3 informs are acknowledged after WAL commit. Plain UDP traps are unacknowledged. The file input persists its offset, so keep unread rotated files available. Traps are delivered as [logs](../dataway/).

## Check reachability with ICMP

Set `mode: icmp` and use `icmpping`, `icmppingloss`, or `icmppingsec`. Bare keys and empty parameter lists are supported. Without `icmp_interface`, the gateway prefers the main agent interface and then the main SNMP interface. Each round sends three echo requests. Total loss returns 0, 100 and 0 respectively. DNS, command, or permission problems produce collection errors. See [Linux permissions](../deployment/).

[Full SNMP example](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/examples/snmp.yaml) · [Protocol details and original evidence](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/snmp.md)
