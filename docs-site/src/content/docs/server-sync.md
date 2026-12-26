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

## Trial dual-write to Zabbix Server

During parallel migration, enable `zabbix_forward` (or configure **Administration → Zabbix Server → Dual-write to Zabbix Server**) to asynchronously forward confirmed Active Agent `agent data` and optional `active check heartbeat` requests back to your original Zabbix Server on TCP `10051`. Unlike `dataway.zabbix_server` in [Forwarding destinations](../dataway/) (which writes numeric metrics to a durable WAL for Zabbix Trapper items), `zabbix_forward` uses the Active Agent protocol so existing Active Agent hosts keep reporting without creating a Proxy or changing item types.

```yaml
zabbix_forward:
  enabled: true
  address: 192.168.1.10:10051
  timeout: 5s
  max_queue: 10000
  batch: 250
  workers: 4
  forward_heartbeat: true
  tls_mode: unencrypted # unencrypted | host | psk | cert
  hosts: []             # optional host allowlist; empty forwards all Active Agent hosts
```

- **Cross-version compatibility (6.0 / 7.0 / 7.4):** Strips gateway-local `itemid` and sends `(host, OriginalKey)` for static and LLD Active items, skips synthetic `HostObjectItem` entries, and disables heartbeat forwarding automatically if Zabbix 6.0 reports it unsupported.
- **Fault isolation and bounded memory:** Runs on an independent, non-blocking in-memory queue ordered per host (`max_queue` records and a `32 MiB` total byte cap, `4 MiB` batch cap, oldest-first eviction on overflow, `10m` idle queue cleanup, up to 4 retries with exponential backoff up to `30s`). Server outages never block Agent ACK, WAL writes, DataWay delivery, or `/readyz`.
- **Security and observability:** `tls_mode: cert` verifies server hostname/IP SAN and SNI against `zabbix_forward.address`; `tls_mode: host` (certificate branch) verifies the host's `subject` and `issuer` when set (falling back to hostname/IP SAN and SNI when `subject` is empty); `tls_mode: psk` uses server-configured `psk_file`. Console connectivity tests only allow the active address or targets explicitly allowlisted in `console.probe_urls`. Monitor status via `zabbix-proxy status` and `zabbix_proxy_forward_*` metrics on `/metrics`.

[Full API permissions, synchronization, and dual-write details](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/zabbix-server-sync.md)
