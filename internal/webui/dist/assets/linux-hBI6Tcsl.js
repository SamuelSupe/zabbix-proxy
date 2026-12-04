var e=`zabbix_export:
  version: '6.0'
  templates:
    - template: 'Linux baseline'
      name: 'Linux baseline'
      items:
        - key: agent.ping
          type: ZABBIX_PASSIVE
        - key: system.uptime
          type: ZABBIX_PASSIVE
        - key: 'system.cpu.load[all,avg1]'
          type: ZABBIX_PASSIVE
          value_type: FLOAT
        - key: 'vm.memory.size[available]'
          type: ZABBIX_PASSIVE
      discovery_rules:
        - key: vfs.fs.discovery
          type: ZABBIX_PASSIVE
          delay: 1h
          item_prototypes:
            - key: 'vfs.fs.size[{#FSNAME},pfree]'
              type: ZABBIX_PASSIVE
              value_type: FLOAT
`;export{e as default};