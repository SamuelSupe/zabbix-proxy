---
title: Configuration workflow
description: Compare candidate and active configuration, review changes, and recover from source failures.
---

## Inspect and compare

```sh
zabbix-proxy compatibility-report -config candidate.yaml -format text
zabbix-proxy inspect-config -config candidate.yaml
zabbix-proxy inspect-config -active -state-dir /var/lib/zabbix-proxy/state
```

The first two commands read files and sources. The last queries the running process for the durable active snapshot. Reports show provenance, overrides, and diagnostics. A ready candidate has passed the current checks. Native semantic coverage requires separate validation.

## Preview and publish

Use `reload_mode: manual` to stage file or API edits. The reload policy is a startup setting. Prepare the candidate in the same directory as the existing configuration to preserve relative references.

```sh
zabbix-proxy preview-config -config /etc/zabbix-proxy/candidate.yaml \
  -state-dir /var/lib/zabbix-proxy/state > preview.json
```

Review `changes`, `diagnostics`, `restart_required`, discovery impacts, and `plan_hash`. Atomically replace the main configuration with the reviewed candidate and apply it.

```sh
zabbix-proxy reload-config -config /etc/zabbix-proxy/proxy.yaml \
  -state-dir /var/lib/zabbix-proxy/state -expected-hash 'PLAN_HASH'
```

Preview again if the candidate or active revision changes. For offline comparison, use `preview-config -against previous.yaml` with a file baseline. SIGHUP reloads asynchronously. Check the result with `status`.

## Hot reload and recovery

Hosts, templates, collection rules, macros, the API source, and the DataWay base URL, token reference, or batch size can be hot reloaded. Changes to startup settings such as listeners, state directory, worker or admission limits, global TLS paths, console, trap inputs, and reload policy appear under `restart_required`.

The gateway retains the last valid snapshot when imports, the API source, or compilation of the computation graph fail. Admitted samples awaiting computation keep their original configuration revisions. DataWay is a global delivery target. Switching it affects unacknowledged data and failed-queue replay. See [DataWay delivery](../dataway/).
