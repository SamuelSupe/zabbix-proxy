---
title: DataWay delivery
description: Configure the workspace target and token, and understand routing, names, retries, and replay.
---

```yaml
dataway:
  url: https://dataway.example.com
  token_file: secrets/dataway.token
  batch: 500
```

Use a reachable HTTP(S) base URL. The gateway appends the write paths, reads the token file at send time, and sends gzip-compressed Protobuf.

## Routes and names

| Data | Path | Notes |
| --- | --- | --- |
| Numeric | `/v1/write/metric` | Numeric values keep their original type. |
| Logs | `/v1/write/logging` | `log` items and SNMP traps use `message`, with configurable `source` and `service`. |
| Events | `/v1/write/keyevent` | `text` and `string` use `df_message`. Trigger transitions and collection failures use this route. |
| Objects | `/v1/write/object` | Agent HOST and SNMP network device objects. |

The measurement comes from the key prefix before the first dot. The field contains the key and its nonempty parameters. Discovered LLD parameters become tags. The full key stays in `item_key`; explicit `measurement` and `field` settings take precedence.

```text
system:system.uptime
net:net.if.in.bytes{ifname="eth0",item_key="net.if.in[eth0,bytes]"}
```

Already encoded backlog keeps its existing measurement. Include the historical `zabbix_agent` measurement when migrating older queries.

## Acknowledgment, retries, and isolation

The four categories have independent output WALs and senders. Delivery is at least once. A lost response can produce duplicates. DataWay cache acknowledgment still requires a workspace query to confirm ingestion. Batches are limited by count and 8 MiB uncompressed, with oversized individual records sent alone. HTTP 400/413/422 shrink the batch and isolate any single record still rejected. Authentication, throttling, or service errors retain the backlog with backoff.

Use `status` to inspect per-channel pending and failed counts. Resolve the cause before using `replay-failed` to requeue isolated data. Before switching targets, check whether the old target should drain first. Unacknowledged backlog, future output, and replay use the new target. In-flight requests may still use the old one. Cross-workspace moves can split problem and recovery events.
