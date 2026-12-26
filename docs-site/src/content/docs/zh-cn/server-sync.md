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

## 试运行阶段双写回 Zabbix Server

并行迁移期间可启用 `zabbix_forward`（或在控制台 **管理 → Zabbix Server → 双写回 Zabbix Server（试运行）** 中配置），将网关已确认的 Active Agent `agent data` 与可选的 `active check heartbeat` 通过 TCP `10051` 异步双写回原 Zabbix Server。与 [转发目标](../dataway/) 中的 `dataway.zabbix_server`（使用持久化 WAL 向 Trapper 检查项转发数值）不同，`zabbix_forward` 采用 Active Agent 协议，无需在原 Server 新建 Proxy 或修改检查项类型。

```yaml
zabbix_forward:
  enabled: true
  address: 192.168.1.10:10051
  timeout: 5s
  max_queue: 10000
  batch: 250
  workers: 4
  forward_heartbeat: true
  tls_mode: unencrypted # unencrypted | host | psk | cert
  hosts: []             # 可选主机白名单；留空转发全部 Active Agent 主机
```

- **跨版本兼容（6.0 / 7.0 / 7.4）**：剥离网关本地 `itemid`，统一按 `(host, OriginalKey)` 转发静态与 LLD Active 检查项，自动跳过合成的 `HostObjectItem`；当 Zabbix 6.0 报告不支持心跳时自动关闭心跳转发。
- **故障隔离与有界内存**：使用按主机保序的独立非阻塞内存队列（同时受 `max_queue` 条数与 `32 MiB` 总字节上限约束，单批上限 `4 MiB`，满队淘汰最旧条目，空闲队列 `10m` 回收，最多指数退避重试 4 次且退避上限 `30s`）。原 Server 中断不会阻塞 Agent ACK、WAL 写入、DataWay 投递或 `/readyz`。
- **安全与可观测性**：`tls_mode: cert` 按 `zabbix_forward.address` 校验服务端证书主机名/IP SAN 与 SNI；`tls_mode: host` 的证书分支按主机配置的 `subject` 和 `issuer` 校验对端证书身份（未配置 `subject` 时回退为主机名/IP SAN 与 SNI 校验）；`tls_mode: psk` 使用服务端已配置的 `psk_file`。控制台连通性探测仅允许当前生效地址或在 `console.probe_urls` 中显式授权的地址。运行状态可通过 `zabbix-proxy status` 及 `/metrics` 中的 `zabbix_proxy_forward_*` 指标查看。

[完整 API 权限、同步与双写细节](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/zabbix-server-sync.md)
