---
title: 主备部署
description: 使用静态监控域、双端同步 WAL 和人工接管保护已确认的数据。
---

`run-cluster` 使用静态主备与代际。每个监控域有独立主备和本地盘，各入口可接收 Agent 并转发到域主节点。主节点执行该域的轮询、计算和投递。

## 准备节点与入口

1. 为节点签发专用集群 CA 的 mTLS 证书。节点证书使用与节点 ID 相同的唯一 DNS SAN，并允许客户端及服务端认证。
2. 分发一致的 `nodes`、`domains` 和代际；各节点使用自己的 `node` 和证书。每个域使用独立配置、状态目录和管理端口。依赖跨主机计算或全局关联的主机留在同一域，LB 后的技术主机名必须跨域唯一。
3. LB 使用 TCP。若配置 `proxy_from`，只信任其中的 LB 源地址和 PROXY v1 头；保源模式可直接使用套接字地址。Agent 的 `ServerActive` 指向 LB。
4. 主备均需读取域配置和凭据。被动 Agent 和 SNMP 设备应允许两个候选节点访问。若启用状态加密，两端共享该域的状态密钥。

```sh
zabbix-proxy run-cluster -config /etc/zabbix-proxy/cluster.yaml
```

[节点示例](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/examples/cluster.yaml) · [域配置](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/examples/cluster-domain.yaml) · [HAProxy](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/deploy/haproxy-zabbix.cfg)

## 同步与接管

首次迁移先停单节点，再完整冷拷贝状态到主备两个独立盘。提交需备节点同步落盘及主节点完成本地提交，才向 Agent 确认。LB 端口存活只表示入口可连接；检查域主的 `/readyz`。备链路不可用时，域内无法取得同步确认的请求失败，Agent 按其缓冲策略重试。

1. 故障接管先从 LB 和 DataWay 出口隔离旧主，确保旧进程不能继续采集和投递。委派单一操作者。
2. 停止原备，将该域完整状态冷拷贝到新备的空盘目录，跳过运行时 `control.sock`。
3. 提高该域代际，原备升主，冷拷贝节点设为新备。向入口发放相同拓扑并重启受影响节点。新主需与新备成功同步后才恢复确认。
4. 核对 `/readyz`、Agent 重连、游标、开放问题、积压和工作空间数据。旧主重新加入时从当前授权副本取冷拷贝。

接管后本地来源与已提交摘要不匹配时，网关保留复制的活动快照并暂停自动刷新。确认来源后显式预览和发布。同一进程上的其他域随重启短暂停止。参见 [完整接管与演练说明](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/shared-nothing-ha.md)。
