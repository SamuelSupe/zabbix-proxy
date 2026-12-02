---
title: Zabbix Agent
description: Configure active checks, passive polling, agent interfaces, and TLS in both directions.
---

The gateway receives active checks from existing Zabbix Agent and Agent 2 installations and polls them for passive checks. The gateway identifies each host by its technical `host` name. The agent provides its own item keys and plugins.

## Active and passive checks

| Mode | Direction | Configuration |
| --- | --- | --- |
| `active` | Agent → gateway, usually TCP 10051 | Set the matching `Hostname` and `ServerActive` on the agent. This is the default mode for agent items. |
| `passive` | Gateway → agent, usually TCP 10050 | Allow the gateway source IP in the agent's `Server`. Set `address` or `agent_interfaces` on the gateway host and `mode: passive` on the item. |

With multiple interfaces, use `agent_interface` on an item to select one explicitly. Otherwise, the main interface is used. Passive availability, retries, and endpoint generations are tracked per interface. The gateway tries the 7.x JSON protocol and can fall back to the legacy 6.0 protocol. A JSON response without a value does not produce a zero sample.

```yaml
hosts:
  - host: linux-01
    address: 192.0.2.10:10050
    transport: unencrypted
    allowed_ips: [192.0.2.10/32]
    items:
      - key: system.uptime
        mode: passive
        value_type: uint
        delay: 30s
        timeout: 3s
```

## Authentication and TLS

Plaintext active ingress requires a source IP or CIDR allowlist. For production across networks, use PSK or certificates. Gateway YAML describes directions from the gateway's perspective. Agent INI describes them from the agent's perspective.

| Direction | Gateway host field | Agent field |
| --- | --- | --- |
| Gateway connects to agent | `tls_connect`, single value | `TLSAccept` |
| Agent connects to gateway | `tls_accept`, list | `TLSConnect` |

The legacy `transport` field still sets both directions. For PSK, use the same hexadecimal key and identity in gateway `psk_file` and `psk_identity` and agent `TLSPSKFile` and `TLSPSKIdentity`. For certificates, configure global `tls.ca`, `tls.cert`, and `tls.key`, plus host `subject` and optional `issuer` in OpenSSL RFC2253 notation. Use `tls.crl` for a revocation list. Both peers must allow the selected transport and identity.

## Verify collection

Check that an active configuration request returns the expected items or that the passive agent logs show no refusal from the gateway. Check admission, queued work, and data at the destination. Linux rotating logs use `log` / `logrt`. Log cursors are persisted as part of admission. See [Compatibility](../compatibility/) for Windows event log validation coverage.

[Multiple-interface YAML example](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/examples/agent-interfaces.yaml)
