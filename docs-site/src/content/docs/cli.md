---
title: CLI reference
description: Look up run, configuration inspection, preview, queue, problem, and discovery commands.
---

For commands taking configuration, use `zabbix-proxy COMMAND -config /etc/zabbix-proxy/proxy.yaml`. The flags below belong to their respective commands. The Unix control socket `control.sock` has mode 0600. Use a local account with access for online operations.

## Run and configure

| Command | Purpose |
| --- | --- |
| `version` | Print version, operating system, architecture, and build revision. |
| `run` / `run-cluster` | Start a standalone gateway or a cluster node using cluster YAML. |
| `check-config` | Check whether a candidate can run. |
| `compatibility-report` | Print migration diagnostics. Use `-format json\|text` (JSON by default). |
| `inspect-config` | Inspect candidate provenance. Use `-active -state-dir DIR` for the live active snapshot. |
| `preview-config` | Show impacts, blockers, and `plan_hash`. Use `-against FILE` for a file baseline offline. |
| `reload-config` | Apply via the live instance. Use `-expected-hash HASH` to require the exact plan. |

## Manage queues, problems, and discovery

| Command | Purpose |
| --- | --- |
| `status` | Inspect backlog, failures, and configuration status. |
| `replay-failed` | Requeue failed data. |
| `problems` | List open problems. Requires a live service. |
| `close-problem -host HOST -trigger ID -fault FAULT` | Close a specific manually closable problem by `df_fault_id`. Requires a live service. |
| `set-discovered-state -host HOST -item KEY -enabled false` | Set the state of a discovered item. Use `-trigger ID` instead for a discovered trigger. Specify one resource and run against a live service. |
| `encrypt-state -state-dir DIR` | Migrate offline using the configured state key. See [Storage & recovery](../storage/). |

`status` and `replay-failed` prefer the live socket and use the exclusive writer lock offline. Both take `-state-dir` directly if needed, for example when YAML cannot be parsed. Offline opens can upgrade storage format.
