---
title: Zabbix Server sync
description: Synchronize selected hosts and linked templates through the read-only API, with last-good fallback.
---

A gateway can use one Zabbix Server as a configuration source. The gateway reads configuration and collects directly from agents and SNMP devices. Native API comparisons cover 6.0, 7.0, and 7.4.

## Configure synchronization

Open **Administration → Zabbix Server**, enter the URL and token, connect and select hosts, then preview and publish. In YAML, provide the full HTTP(S) API URL.

```yaml
zabbix_api:
  url: https://zabbix.example.com/zabbix/api_jsonrpc.php
  token_file: secrets/zabbix-api.token
  hosts: [linux-production-01, core-switch]
  interval: 60s
  sync_correlations: false
```

Use a read-only token with access to the selected hosts, templates, and their dependencies. A connection test checks version and host read access. Full sync also needs export, template, item, trigger, global macro, regular expression, discovery rule, and prototype methods. Nested discovery on 7.4 additionally needs `discoveryruleprototype.get`. Global correlation sync needs `correlation.get` and access to referenced host groups. Supply secret macros and agent keys locally.

## Refresh, override, and disable

`reload_mode: auto` applies validated refreshes; `manual` stages a plan for review. The console's sync action produces a reviewable plan. If the source fails, access is lost, templates are incomplete, or selected hosts disappear, the gateway retains the last valid snapshot.

Publishing a new connection or interval schedules the next background refresh. If background refresh fails to start after enabling sync in the v1.0.1 release, restart the gateway.

Local imports and explicitly set fields take precedence. Synced regular items, triggers, discovery rules, and prototypes can preserve history through native identities. After upgrading, sync the existing configuration once before unlinking or recreating objects. Before removing the API source, review which objects lose their definitions and which dependencies remain.

[Full API permissions and synchronization details](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/zabbix-server-sync.md)
