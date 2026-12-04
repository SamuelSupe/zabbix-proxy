---
title: Compatibility
description: Check validation coverage and limits for Linux agents, native semantics, migration, SNMP, and delivery.
---

The gateway collects from existing Zabbix agents and network devices and supports migration of selected configurations. Full replacement of Zabbix Server or the official proxy is outside the current compatibility claim. Qualify the exact configuration, source version, and device combination you intend to use.

## Implemented and validated scope

| Area | Evidence and limits |
| --- | --- |
| Linux Agent / Agent 2 | Scoped active and passive checks with plaintext, PSK, and certificates across the 6.0, 7.0, and 7.4 lines, plus log rotation and reconnect. Qualify Windows separately. |
| Export and API configuration | YAML, JSON, XML, and the three API version lines. Strict review reports unsupported execution fields. |
| Template execution | Selected macros, preprocessing, dependent and calculated items, discovery, triggers, and event correlation are compared with native inputs. Complex nesting, all parameter combinations, and long-window timing need further qualification. |
| SNMP / ICMP | Net-SNMP polling and trap/inform checks cover scoped v1/v2c/v3 combinations. Qualify physical vendor devices, MIBs, and custom ICMP parameters individually. |
| DataWay | The local mock verifies protobuf/gzip and provides receipts. Query the actual workspace to validate production ingestion. |
| WAL and failover | Evidence covers selected process crashes, disk-full recovery, failovers, and replay. Qualify production capacity, storage hardware, and failover procedures for the deployment. |

Import rejects HTTP agent and ODBC database-monitor items as unsupported. Simple checks are limited to the implemented ICMP keys. Keep such items on the original system or adapt and validate the template before migration.

## Production acceptance

1. Run `compatibility-report` and review the diagnostics. Record the inputs, gateway build, and source version.
2. Compare critical sampling, transformation, discovery, problem, and recovery results with native Zabbix using the same inputs.
3. Query the actual target workspace for the required categories. Rehearse restart, backlog recovery, and rollback.
4. See [Validation](../validation/) for existing evidence and its reproduction commands. Historical reports describe the status and WAL versions at the time they were written.
