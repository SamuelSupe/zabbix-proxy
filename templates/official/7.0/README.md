# Zabbix 7.0 official templates

These unmodified Zabbix exports are from upstream commit `6ef3980d31568a309e4184839128b63ab338ea74` on `release/7.0`:

- [Linux by Zabbix agent](https://github.com/zabbix/zabbix/blob/6ef3980d31568a309e4184839128b63ab338ea74/templates/os/linux/template_os_linux.yaml)
- [Windows by Zabbix agent](https://github.com/zabbix/zabbix/blob/6ef3980d31568a309e4184839128b63ab338ea74/templates/os/windows_agent/template_os_windows_agent.yaml)
- [Network Generic Device by SNMP](https://github.com/zabbix/zabbix/blob/6ef3980d31568a309e4184839128b63ab338ea74/templates/net/generic_snmp/template_net_generic_snmp.yaml)

The templates are distributed under the upstream AGPLv3 license in `COPYING`. They are optional and do not start collection until explicitly imported and bound. They describe Zabbix 7.0 behavior and may require a 7.0-compatible agent, credentials, SNMP interfaces, macros, linked templates or supported preprocessing. Importing a file does not itself establish full compatibility. Review `check-config` and `compatibility-report` before use.

Example, with paths relative to the configuration file:

```yaml
imports:
  - templates/official/7.0/linux.yaml
hosts:
  - host: linux-example
    transport: unencrypted
    allowed_ips: [127.0.0.1/32]
    address: 127.0.0.1:10050
    templates: ['Linux by Zabbix agent']
```

Supply the usual `dataway`, `state_dir` and listener settings separately; copy the template directory next to the configuration or adjust the import path. The official Linux template uses passive checks; the example Agent must allow the proxy in its `Server` setting. Configure appropriate authentication for non-loopback connections.
