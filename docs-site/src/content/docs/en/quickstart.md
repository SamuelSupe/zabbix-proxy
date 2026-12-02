---
title: Quick start
description: Connect a real Zabbix agent and verify end-to-end collection with a mock DataWay.
---

Run the gateway, a mock DataWay, and Zabbix Agent or Agent 2 in the same Linux environment. Check the decoded receipts to confirm collection and delivery.

## Prerequisites

On macOS, use OrbStack Linux. Build both Linux binaries from the repository root. The development container supplies Go and the native libraries.

```sh
make dev-image
make build
mkdir -p var/docs-demo
cp examples/token.example var/docs-demo/mock.token
```

## Start the demo

Create `var/docs-demo/proxy.yaml`. This configuration keeps demo traffic on loopback and uses a dedicated state directory.

```yaml
listen: 127.0.0.1:10051
admin: 127.0.0.1:10052
state_dir: state
dataway:
  url: http://127.0.0.1:8080
  token_file: mock.token
hosts:
  - host: demo-agent
    transport: unencrypted
    allowed_ips: [127.0.0.1/32]
    items:
      - key: system.uptime
        value_type: uint
        delay: 10s
      - key: agent.version
        value_type: text
        delay: 10s
```

Start the mock receiver in one terminal.

```sh
./bin/mock-dataway -listen 127.0.0.1:8080 -output var/docs-demo/receipts.jsonl
```

Check the configuration and start the gateway in another terminal.

```sh
./bin/zabbix-proxy check-config -config var/docs-demo/proxy.yaml
./bin/zabbix-proxy run -config var/docs-demo/proxy.yaml
```

## Connect an agent

Set these values on an agent in the same Linux environment, then start or restart it. Make sure the demo ports are free on that host.

```ini
Hostname=demo-agent
ServerActive=127.0.0.1:10051
```

For an agent on another machine or container, use a reachable gateway address and adjust the gateway listener and source allowlist. See [Linux deployment](../deployment/) and [Zabbix Agent](../agent/) for production setup and authentication.

## Check the receipts

```sh
curl -fsS http://127.0.0.1:10052/readyz
./bin/zabbix-proxy status -config var/docs-demo/proxy.yaml
tail -n 10 var/docs-demo/receipts.jsonl
```

Look for receipts where `host` is `demo-agent`. Expect a `/v1/write/metric` receipt for `system.uptime` and a `/v1/write/keyevent` receipt for `agent.version`. The first receipt depends on the agent's active-check refresh and buffering intervals. If receipts are missing, follow [Troubleshooting](../troubleshooting/) through admission, queues, and delivery.

Stop both foreground processes when you finish. Reuse the directory or choose new state and receipt paths for a clean run.
