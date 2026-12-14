---
title: Template migration
description: Migrate exports or a live source and verify collection, preprocessing, discovery, and events.
---

Start with a small set of representative hosts alongside the existing system. Import Zabbix YAML, JSON, or XML exports, or [synchronize selected hosts from Zabbix Server](../server-sync/).

The console’s **Template market** searches bundled snapshots of Zabbix 6.0, 7.0, and the upstream main branch. The 5.x option is a Linux compatibility template. Preview the form and YAML before importing. With the console enabled, the gateway starts checking GitHub about 10 seconds after startup and checks daily thereafter. An incomplete download leaves the last usable snapshot in place. Catalog updates do not publish changes to your configuration.

## Import and complete local settings

1. Export the hosts, their linked templates, and required parent templates. Keep the originals and list them in `imports` in overlay order.
2. Supply agent allowlists or TLS settings, SNMP credentials, and secret macros the source cannot provide. Match technical host names and full item keys.
3. Run the compatibility report to locate blocking fields. Inspect object paths and provenance. Adapt unsupported item types, parameters, and semantics or keep those checks on the original system.

```yaml
imports:
  - templates/linux.yaml
hosts:
  - host: linux-01
    transport: unencrypted
    allowed_ips: [192.0.2.10/32]
```

## Verify the same behavior

- **Samples** — Confirm agent plugin setup and SNMP OID/interface reachability. Check real values, types, units, tags, and intervals.
- **Preprocessing and discovery** — Use the host context to verify macro expansion, dependencies, filters, prototypes, and lost-resource lifecycles. Test change and throttling operations with sequences.
- **Triggers and recovery** — With controlled inputs, compare native and gateway problem/recovery conditions, event names, severities, tags, and fault IDs.
- **Delivery** — After preview and publication, check the relevant output channels and query the target workspace. Keep the old configuration and state backups for rollback.

Existing comparisons cover selected paths through MySQL and PostgreSQL Agent 2 and Generic Network Device and Cisco IOS SNMP templates. Versions, macros, plugins, and devices influence behavior. See [Compatibility](../compatibility/) and [Validation](../validation/) for migration evidence.
