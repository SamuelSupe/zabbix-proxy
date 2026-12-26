# zabbix-proxy

**Take over Zabbix collection without running the PHP frontend.**

Keep the agents, network devices, and compatible templates you already operate. Run collection, preprocessing, discovery, and trigger evaluation in a standalone Go gateway, then send metrics, logs, events, and objects to Guance DataWay. Forward numeric samples to Prometheus Remote Write and original numeric observations to a Zabbix Server, independently or in parallel.

[![Release](https://img.shields.io/github/v/release/SamuelSupe/zabbix-proxy?label=release)](https://github.com/SamuelSupe/zabbix-proxy/releases/latest)
[![License](https://img.shields.io/badge/license-AGPL--3.0-blue)](LICENSE)

[Online documentation](https://samuelsupe.github.io/zabbix-proxy/) · [Quick start](https://samuelsupe.github.io/zabbix-proxy/quickstart/) · [简体中文](https://samuelsupe.github.io/zabbix-proxy/zh-cn/) · [日本語](https://samuelsupe.github.io/zabbix-proxy/ja/) · [Download](https://github.com/SamuelSupe/zabbix-proxy/releases/latest) · [GitLab mirror](https://gitlab.jiagouyun.com/guance/zabbix_proxy)

## Why take over collection?

The official Zabbix web frontend runs on PHP and relies on a compatible web server, PHP runtime, and extensions. Failures or upgrade constraints in that stack can interrupt configuration and incident workflows. Teams that need to retire the frontend can move collection and supported rules to zabbix-proxy while keeping their installed agents and the templates they have qualified. The gateway has its own configuration console and runs from local configuration without PHP, Zabbix Server, or a Zabbix database in the collection path. [Zabbix frontend requirements](https://www.zabbix.com/documentation/current/en/manual/installation/frontend)

Migrate a few representative hosts first. Import a Zabbix YAML, JSON, or XML export, or use the read-only Zabbix API as a configuration source during transition. Compare samples, preprocessing, discoveries, and problem/recovery events before cutting over. If a configured source fails, the gateway continues running from its last valid snapshot. See [template migration](docs-site/src/content/docs/migration.md) and the [compatibility matrix](docs-site/src/content/docs/compatibility.md).

## What you get

| Capability | Operational value |
| --- | --- |
| **Reuse agents and network devices** | Accept active Zabbix Agent and Agent 2 checks, poll passive checks and SNMP v1/v2c/v3, receive traps and informs, and check ICMP reachability. |
| **Receive Zabbix HTTP streams** | Accept numeric Item values from a Zabbix Connector over an optional Bearer-authenticated listener. [Configure forwarding](docs-site/src/content/docs/dataway.md). |
| **Dual-write during trial migration** | Asynchronously forward confirmed Active Agent data and heartbeats back to your original Zabbix Server (`zabbix_forward`) without creating a Proxy or blocking Agent ACK, WAL, or DataWay delivery. [Configure sync & dual-write](docs-site/src/content/docs/server-sync.md). |
| **Carry rules forward** | Run supported macros, preprocessing steps, dependent and calculated items, low-level discovery, triggers, and event correlation. |
| **Buffer through outages** | Persist admitted samples locally, queue each output channel independently, and replay isolated delivery failures after fixing the cause. |
| **Review before applying** | Use the embedded console or CLI to inspect field sources, preview configuration changes, apply a reviewed revision, and stage a rollback. The console supports English, Simplified Chinese, and Japanese. |
| **Replicate durable state** | Choose synchronous WAL replication per collection domain when the deployment needs a standby and a manual failover procedure. |

## Architecture

```mermaid
flowchart LR
    Agents["Zabbix Agent / Agent 2"]
    Devices["Network devices"]
    Config["Local YAML & exports"]
    Sync["Zabbix API · optional, read-only"]
    Console["Embedded console / CLI"]
    DataWay["Guance DataWay"]
    Stream["Zabbix HTTP Connector"]
    Prom["Prometheus Remote Write"]
    Server["Zabbix Server · trapper"]
    Standby["Standby · optional"]

    subgraph Gateway["zabbix-proxy"]
      Collection["Agent, SNMP & ICMP collection"]
      Snapshot["Validated configuration snapshot"]
      Inbox["Durable inbox"]
      Engine["Preprocessing, discovery & triggers"]
      Outboxes["Independent output WALs"]
      Collection --> Inbox --> Engine --> Outboxes
      Inbox -->|"Original numeric samples"| Outboxes
      Snapshot -.-> Collection
      Snapshot -.-> Engine
    end

    Agents -->|"Active checks / passive polling"| Collection
    Devices -->|"SNMP, traps & ICMP"| Collection
    Config --> Snapshot
    Sync -.-> Snapshot
    Console --> Snapshot
    Stream -->|"Numeric history"| Outboxes
    Outboxes -->|"Numeric metrics"| Prom
    Outboxes -->|"Zabbix Sender"| Server
    Outboxes -->|"Metrics, logs, events & objects"| DataWay
    Inbox -.->|"Synchronous WAL replication"| Standby
```

The gateway commits admitted samples before acknowledging them. Delivery is at least once, so replay after an interrupted acknowledgment can produce duplicates. Configuration revisions keep buffered samples tied to the rules in force at admission. The optional standby replicates domain WAL state. See [storage and recovery](docs-site/src/content/docs/storage.md), [Forwarding destinations](docs-site/src/content/docs/dataway.md), and [high availability](docs-site/src/content/docs/high-availability.md).

## Get started

v1.2.0 upgrades the Go toolchain to Go 1.27.5, adds optional Active Agent trial dual-write back to Zabbix Server (`zabbix_forward`), and lands 49 security, reliability, and concurrency hardening fixes (console draft secret redaction, logout session revocation, login rate limiting, strict CSP/`X-Frame-Options`, `console.probe_urls` SSRF guard, and Linux `SO_PEERCRED` control socket checks), while preserving all v1.1.0 features (HTTP Stream ingestion, independent DataWay/Prometheus/Zabbix Sender targets, delivery dashboard, and searchable offline template catalog). New listeners, dual-write, and additional destinations are opt-in. Before upgrading, take a cold backup of the full state directory. See the [release notes](https://github.com/SamuelSupe/zabbix-proxy/releases/tag/v1.2.0) and [upgrade and rollback guide](https://samuelsupe.github.io/zabbix-proxy/deployment/).

1. Download the Debian 12 `amd64` or `arm64` package and `SHA256SUMS` from the [release page](https://github.com/SamuelSupe/zabbix-proxy/releases/latest). Verify the archive and install the runtime dependencies using the [Linux deployment guide](docs-site/src/content/docs/deployment.md).
2. Copy [the sample configuration](examples/proxy.yaml), set the Agent technical name, authentication, persistent state directory, and DataWay destination. For a local end-to-end check, use the [mock DataWay quick start](docs-site/src/content/docs/quickstart.md).
3. Validate the configuration, then start the gateway.

```sh
zabbix-proxy check-config -config /etc/zabbix-proxy/proxy.yaml
zabbix-proxy run -config /etc/zabbix-proxy/proxy.yaml
```

Point the Agent’s `ServerActive` at the gateway for active checks. For passive checks, allow the gateway in the Agent’s `Server` setting and configure its endpoint. Check `/readyz`, verify the queue with `zabbix-proxy status`, and query the destination workspace. Enable the optional [Web console](docs-site/src/content/docs/console.md) on the admin listener at `/console/`.

## Scope and documentation

zabbix-proxy is an independent compatibility gateway for collection and forwarding. Zabbix Server administration, the original frontend, native dashboards, and the complete Zabbix execution surface are outside its scope. Use the compatibility report to identify unsupported checks before migration.

- [Agent](docs-site/src/content/docs/agent.md) and [SNMP/ICMP](docs-site/src/content/docs/snmp.md)
- [Configuration](docs-site/src/content/docs/configuration.md), [publish and rollback](docs-site/src/content/docs/workflow.md), and [CLI](docs-site/src/content/docs/cli.md)
- [Template migration](docs-site/src/content/docs/migration.md), [template catalog](templates/catalog.json), and [Zabbix Server sync](docs-site/src/content/docs/server-sync.md)
- [Troubleshooting](docs-site/src/content/docs/troubleshooting.md) and [validation evidence](docs-site/src/content/docs/validation.md)
- [Build or preview the documentation site](docs-site/README.md)

To build from source on Linux with Docker, use `make dev-image`, `make build`, and `make test`. See the [release and upgrade guide](docs/linux-deployment.md) for packaging, storage backups, and rollback.

## License

Project source is licensed under [GNU Affero General Public License v3.0](LICENSE), SPDX `AGPL-3.0-only`. Release assets include the corresponding source. Bundled upstream templates and dependencies retain their original licenses. See [third-party notices](THIRD_PARTY.md).
