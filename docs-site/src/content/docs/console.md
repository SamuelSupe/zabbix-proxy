---
title: Web console
description: Enable authentication, edit and trial changes, and preview, publish, or roll back configuration.
---

The embedded console is disabled by default. It manages agents, SNMP devices, templates, items, discovery, triggers, the Zabbix Server source, and forwarding destinations. It authenticates with a single administrator token.

The console opens in English. Choose English, 简体中文 or 日本語 on the sign-in screen or in the top bar. The selection is remembered in this browser. Switching keeps the current page and unsaved edits.

## Enable and sign in

Add these settings to the main configuration. Create a private file readable by the service user, containing a random 24–4096 byte administrator token.

```yaml
admin: 127.0.0.1:10052
console:
  enabled: true
  token_file: secrets/console-token
```

Restart the gateway and open `/console/` on the admin listener. For remote management, use SSH forwarding. When using an HTTPS reverse proxy, set `console.origin` to the browser's exact origin with no path or trailing slash, and forward cookies. Sessions last eight hours; signing out revokes the session immediately server-side, and token rotation invalidates all existing sessions. Failed sign-ins are rate-limited per client IP (HTTP `429` after 10 failures), and console responses set `X-Frame-Options: DENY` and a strict `Content-Security-Policy` (`object-src 'none'`, `frame-ancestors 'none'`). There is one administrator, with no RBAC or SSO.

## Edit and trial changes

Use host or template details to jump to scoped items, discovery rules, and triggers. The template scope shows directly defined rules. Edit inherited rules in the parent template. Field edits to inherited objects are saved as local overrides.

Preprocessing and discovery trials use isolated state. A template trial requires a linked host for macro context. SNMP trials can make real read-only requests to devices. DataWay tests send one metric, log, event and object to the target in the form without changing the production queues or configuration. Check the workspace for actual ingestion.

Online SNMP collection trials can use endpoints already authorized by the active configuration. Apply changes before testing a new endpoint. Outbound connectivity probes (DataWay, Zabbix API, and `zabbix_forward` dual-write under **Administration → Zabbix Server**) are limited to currently active targets or addresses explicitly allowlisted in `console.probe_urls`. Draft and effective workspace responses mask sensitive macros and inline SNMP credentials (`community`, `auth_passphrase`, `priv_passphrase`) as `<redacted>`; saving unmodified `<redacted>` placeholders restores existing secrets server-side and migrates inline SNMP credentials to private files without ever writing literal `<redacted>`. Credential file references come from server-managed settings or the console’s private credential store. Keep the administrator token file, external import paths, and new server-side credential references in the main configuration.

## Dashboard and listeners

The dashboard samples every five seconds and keeps up to 15 minutes in memory. Compare pending, failed, forwarded and error counts per destination. A single numeric value can be counted once for each enabled destination.

Under **Configuration**, save listener and monitoring settings separately from the resource draft. They are stored in `state_dir/console/listeners.json` and override startup YAML. Addresses and concurrency take effect after restart. A standalone proxy can restart from this page. Reopen the console at the new admin address if it changed. The proxy checks addresses before saving and restarting but does not reserve ports.

Monitoring switches take effect when saved. Metrics go to enabled DataWay and Prometheus destinations every minute. A standalone proxy can send recent process logs to DataWay, manually or every minute. The in-memory log window holds 256 entries. [Forwarding destinations](../dataway/) apply immediately when saved.

## Save, review, and roll back

1. Saving a resource draft writes `state_dir/console/draft.json`. Draft version checks detect conflicts across tabs.
2. Open the configuration changes page to review object differences, discovery impacts, and blockers. Confirm the backlog impact if the target or credential reference changes.
3. Apply using the current plan hash. The gateway atomically replaces the main file with normalized YAML, which discards the old formatting and comments. The service needs write access to the containing directory, and the main file must be a regular file.
4. Restoring from release history creates a new draft. Preview and publish it. History, queues, and external file contents require their corresponding backups.

Credentials and imports live in private directories beside the main configuration. Older releases may still reference previous files. Back up the configuration directory and full state. See [Configuration workflow](../workflow/) and [Linux deployment](../deployment/).
