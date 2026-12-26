---
title: Forwarding destinations
description: Configure DataWay, Prometheus Remote Write, Zabbix Sender, and HTTP Stream ingestion.
---

Select **Administration → Forwarding destinations** in the console. Saving applies the settings immediately. The two additional destinations are off by default. Enable only the destinations you use.

```yaml
dataway:
  url: https://dataway.example.com
  token_file: secrets/dataway.token
  batch: 500
  prometheus:
    enabled: true
    url: https://prometheus.example.com/api/v1/write
  zabbix_server:
    enabled: true
    address: zabbix.example.com:10051
```

Each destination has its own acknowledgments and retries. Every copy counts toward the shared `max_pending` budget. Disabling a destination pauses its backlog and stops new copies. Changing its address or token redirects pending and replayed data. In-flight requests may finish at the old address.

- **Prometheus** requires a Remote Write receiver. To use a Bearer token, set `prometheus.token_file` under `dataway`. Numeric metrics use float64 and millisecond timestamps. Integers above 2⁵³ may lose precision. The labels `zbx_measurement` and `zbx_field` identify the original measurement and field.
- **Zabbix Server (`dataway.zabbix_server`)** needs a trapper item with the same technical host and item key. Sender forwards original numeric observations before preprocessing through its own durable output WAL, preserving the value text and nanoseconds. Derived metrics and proxy monitoring are excluded. For trial-run Active Agent dual-write back to an existing Zabbix Server without creating trapper items or a Proxy, use `zabbix_forward` in [Zabbix Server sync](../server-sync/).
- **DataWay** handles metrics, logs, events and objects, including `zabbix_monitor_rule` definitions. Set `dataway.disabled: true` to pause only DataWay.

## DataWay base URL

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

## Receive Zabbix HTTP Stream

In **Configuration → Listeners and proxy monitoring**, set the Stream address, save, copy the generated Bearer token, then restart. Enable connector workers on the source server. Configure an HTTP Connector to POST numeric Item values (float or unsigned) to `/v1/history` as NDJSON. Use a TLS reverse proxy across networks. Limit a batch to 4,096 records and 2 MiB, with each line under 128 KiB.

HTTP 200 confirms durable enqueueing. Lost responses can cause duplicates. Correct invalid records (400) or authentication (401), split oversized batches (413), and retry on 503 after checking capacity and enabled destinations. All destinations disabled also returns 503. For Zabbix forwarding, supply `key` or `key_`, or [sync source items](../server-sync/) to resolve the host and `itemid`. Replay unresolved records after sync. Exclude forwarded values from the source connector to prevent loops.
