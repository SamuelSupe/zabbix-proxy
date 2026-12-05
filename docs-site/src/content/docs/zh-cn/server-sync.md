---
title: 同步 Zabbix Server
description: 用只读 API 同步指定主机及关联模板，在源中断时保留活动配置。
---

一套网关可配置一个 Zabbix Server 来源。网关读取配置，并直接采集 Agent 和 SNMP。现有 API 对照覆盖 6.0、7.0、7.4。

## 设置同步

在控制台 **管理 → Zabbix Server** 输入地址和 Token，连接并选择主机，再预览并发布。也可在 YAML 写入完整 HTTP(S) API 地址。

```yaml
zabbix_api:
  url: https://zabbix.example.com/zabbix/api_jsonrpc.php
  token_file: secrets/zabbix-api.token
  hosts: [linux-production-01, core-switch]
  interval: 60s
  sync_correlations: false
```

使用只读 Token，并给它所选主机、模板及解析依赖的权限。连接测试只检查版本和读取主机；完整同步还需要导出、模板、检查项、Trigger、全局宏与正则、发现规则及原型相关方法。7.4 的嵌套发现还需要 `discoveryruleprototype.get`；同步全局关联时需 `correlation.get` 和对应主机组权限。文件中的秘密宏和 Agent 密钥需本地提供。

## 刷新、覆盖及禁用

`reload_mode: auto` 自动应用通过完整校验的刷新；`manual` 保留待确认计划。控制台“同步最新配置”生成可审阅计划。源中断、权限不足、模板不完整或缺少已选主机时，保留最后有效配置。

发布新连接或修改周期后，后台按新配置安排下一次同步。如果使用 v1.0.1 发布包启用同步后后台轮询没有启动，请重启网关。

本地导入与显式字段优先。已同步的常规项、Trigger、发现规则和原型可使用原生身份保留历史；升级后先对原配置完成一次同步，再做解绑或重建。关闭同步前查看失去 API 来源的资源，检查本地剩余定义及依赖。

[完整 API 权限与同步细节](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/zabbix-server-sync.md)
