---
title: Configuration reference
description: Review YAML startup defaults, collection objects, source precedence, and examples.
---

The main configuration uses strict YAML decoding. Relative file paths are resolved against the main file's directory. Use the [CLI](../cli/) to validate a file and inspect the running instance to see effective configuration.

## Startup and delivery

| Field | Default or purpose |
| --- | --- |
| `listen` | `127.0.0.1:10051`, agent ingress. |
| `admin` | `127.0.0.1:10052`, health endpoints and optional console. |
| `state_dir` | `var/state`; use a persistent directory in production. |
| `workers` | 16, range 1–1024. |
| `max_frame` | 16 MiB, in bytes, range 1024–134217728. |
| `max_pending` | 1000000 records. |
| `reload_mode` | `auto` or `manual`, defaults to `auto`. |
| `dataway` | Base `url`, `token_file`, and `batch` (default 500). `disabled: true` pauses DataWay only. |
| `dataway.prometheus` / `dataway.zabbix_server` | Optional durable [forwarding destinations](../dataway/), disabled by default. |
| `zabbix_forward` | Optional hot-reloadable Active Agent [trial dual-write](../server-sync/) back to Zabbix Server, disabled by default. |
| `tls` / `console` / `snmp_traps` | Global TLS files, console (including `console.probe_urls` probe allowlist), and trap inputs. Changes to startup fields require a restart. |

## Collection and computation

| Field | Purpose |
| --- | --- |
| `hosts[].host` / `name` | Technical host name and optional display name. |
| `agent_interfaces` / `snmp_interfaces` | Configure endpoints by ID and bind an item to a specific interface. |
| `items[].key` / `mode` / `value_type` | Full item key, execution mode, and value type. Supported types include `uint`, `float`, `text`, `string`, and `log`. |
| `delay` / `timeout` / `history` / `trends` | Interval, timeout, and retention for raw history and numeric trends. |
| `preprocessing` / `discovery` / `triggers` | Ordered preprocessing, discovery definitions and prototypes, and problem or recovery conditions. Dependent items use `master` and calculated items use `formula`. |
| `agent_availability` / `snmp_availability` | Unreachable period, retry interval, and unavailable interval. Defaults are `45s`, `15s`, and `60s`. |
| `host_objects` / `snmp_objects` | Generate HOST and SNMP device objects at configurable intervals, with independent enablement. |
| `macros` / `secret_macros` / `vault` | Macros and external credentials. External secret macros require [state encryption](../storage/#state-encryption). |
| `regular_expressions` / `correlations` | Global regular expressions and event correlation. |

## Sources and precedence

`zabbix_api` supplies the base. Files in `imports` overlay it in list order, followed by explicit fields in the main file. Hosts merge by technical name and items by full key. Templates and macros are expanded before publishing. Explicit empty collections or zero values can override inherited fields. Use `enabled: false` to disable an object. Omitted fields continue to inherit. See [Configuration workflow](../workflow/) and [Template migration](../migration/).

Use `semantics_version` to pin execution semantics. Imports can carry their source version. `timezone` affects operations that depend on local time. See the [examples directory](https://github.com/SamuelSupe/zabbix-proxy/tree/main/examples) for YAML by feature.
