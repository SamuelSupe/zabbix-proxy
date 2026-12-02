---
title: Troubleshooting
description: Trace configuration, authentication, queues, and delivery to the workspace.
---

## Check the process and configuration

```sh
curl -fsS http://127.0.0.1:10052/healthz
curl -fsS http://127.0.0.1:10052/readyz
zabbix-proxy status -config /etc/zabbix-proxy/proxy.yaml
sudo journalctl -u zabbix-proxy -n 100 --no-pager
```

`/healthz` checks whether the admin HTTP listener responds. Readiness and status help diagnose WAL and admission issues. For delivery, inspect each queue and the workspace. If the YAML is damaged, `-state-dir` can locate the live control socket.

## Diagnose by symptom

| Symptom | Investigation |
| --- | --- |
| No active checks or agent admission fails | Check the technical name, `ServerActive`, ingress, allowlist or TLS, and whether the item is enabled. Review the agent log. |
| Passive or SNMP polling fails | Check the bound or main interface, route, source, device ACL, credentials, and timeout. Use the console's read-only SNMP trial to isolate preprocessing. |
| ICMP reports an error | Check DNS, `ping`, and the service group's permission. Total packet loss returns numeric values. Command and permission failures produce collection errors. |
| Configuration validates but is not active | Compare the candidate and active snapshot. Check pending changes, stale plans, source errors, and `restart_required`. |
| HTTP 401/403 or persistent backlog | Verify the DataWay base URL, token file, workspace, proxy, and gateway logs. Check whether backlog is isolated to one channel. |
| Isolated points after HTTP 400/413/422 | Find the rejection in the logs and resolve it before replay. Replay reuses already encoded payloads. |
| Accepted data is absent in queries | Check the target, time range, category, measurement, host, and full key. Verify final ingestion after cache acknowledgment. |
| WAL startup errors or frozen writes | Check mounts, capacity, permissions, writer lock, encryption key, and checksums. Preserve the full directory and follow [Storage & recovery](../storage/). |
| Cluster ingress is live but the domain cannot write | Check primary readiness, replica generations, internal mTLS, and standby persistence. Follow [High availability](../high-availability/) for fencing and failover. |

Use `/metrics` over a time window to see whether backlog and errors are growing. Confirm the current DataWay target before replaying. When reporting an issue, include the version, configuration diagnostics, per-channel backlog, and redacted logs.
