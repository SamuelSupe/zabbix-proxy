---
title: Validation
description: Find evidence and reproduction commands for native comparisons, real agents, recovery, and migration.
---

These are existing repository results. Building this site does not rerun those tests. For each rerun, retain the inputs, image digests, versions, and reports. Record mock receipts and production workspace results separately.

## Native and migration evidence

| Report | Coverage |
| --- | --- |
| [Three-version native matrix](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/native-matrix-20261118.md) | Historical result of 78/78, with 26 cases each on 6.0.49, 7.0.32, and 7.4.16. |
| [Official-template migration](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/compatibility.md) | Representative MySQL, PostgreSQL, Generic Network Device, and Cisco IOS checks and recovery paths. |
| [Real agents](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/agent-compatibility-20261107.md) | Official Agent and Agent 2, active refresh, log cursors, and rotation. |
| [Runtime regressions](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/runtime-regressions.md) | Delivery, state recovery, and runtime boundaries. |
| [Failover drills](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/shared-nothing-ha.md) | Domain isolation, failover, and receipt reconciliation. |

## Reproduce on Linux

Run from the repository root. Consult each report for dependencies, image requirements, and flags. Native export and API comparisons, agent transport, delivery, and WAL recovery each have distinct validation.

```sh
make dev-image
make test
make check
make build
python3 scripts/agent-matrix.py --seconds 120
python3 scripts/wal-recovery.py
```

`make test` enables the Go race detector. `make check` runs static analysis. The real-agent scripts require official container images. Results are generally under `test-results/`. Review scope, skips, receipts, and captured inputs.

## Further evidence

- Agent interfaces and availability are covered in [multiple interfaces](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/agent-interfaces-20261108.md) and [passive availability](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/passive-agent-availability-20261108.md).
- For template execution, see the [function contracts JSON](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/contracts/zabbix-functions.json), [preprocessing state](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/preprocessing-state-20261108.md), and [template semantics](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/template-semantics.md).
- For discovery and events, see [nested rules](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/lld-nested-sync-20261109.md), [lost-resource cleanup](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/lld-reclamation-20261110.md), and [global correlation](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/event-correlation-lld-20261108.md).
- For output and persistence, see [HOST objects](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/host-object-20261108.md), [output channels](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/output-channels-20261108.md), and [WAL reclamation](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/wal-retention-20261109.md).

[Browse all original reports](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/tree/main/docs). Some reports are in Chinese.
