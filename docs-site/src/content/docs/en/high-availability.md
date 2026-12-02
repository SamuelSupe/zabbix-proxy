---
title: High availability
description: Protect acknowledged data with static domains, synchronous WAL replication, and manual failover.
---

`run-cluster` uses statically assigned primaries, standbys, and generations. Each monitoring domain has its own pair and local disks. Any ingress node can accept an agent and forward it to the domain primary, which handles polling, computation, and delivery.

## Prepare nodes and ingress

1. Issue mTLS certificates from a dedicated cluster CA. Each certificate needs a unique DNS SAN matching the node ID and must support client and server authentication.
2. Distribute consistent `nodes`, `domains`, and generations, with a unique `node` and certificate per node. Give each domain its own configuration, state directory, and admin port. Keep interdependent hosts together for cross-host computations or global correlation, and make technical names unique across domains behind the load balancer.
3. Use a TCP load balancer. When using `proxy_from`, trust PROXY v1 headers only from the listed balancer addresses. A source-preserving setup can use socket addresses directly. Point agent `ServerActive` at the balancer.
4. Give both replicas access to domain credentials. Allow both prospective primaries on passive agents and SNMP devices. If state encryption is enabled, both replicas use the same domain key.

```sh
zabbix-proxy run-cluster -config /etc/zabbix-proxy/cluster.yaml
```

[Node example](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/examples/cluster.yaml) · [Domain configuration](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/examples/cluster-domain.yaml) · [HAProxy](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/deploy/haproxy-zabbix.cfg)

## Replicate and fail over

To migrate from standalone, stop the service and cold-copy the full state to both independent disks. Agent success follows durable standby replication and local commit on the primary. A load balancer TCP probe indicates ingress liveness. Check `/readyz` on the domain primary. If standby replication fails, requests requiring synchronous confirmation fail, and agents retry according to their buffer settings.

1. Fence the old primary from both the load balancer and DataWay egress. Ensure it cannot resume polling or delivery. Assign one operator to perform promotion.
2. Stop the old standby. Cold-copy its entire domain state to the new standby's empty disk, omitting the runtime `control.sock`.
3. Increment the domain generation, promote the old standby, and designate the copy as the new standby. Distribute the same topology to ingress nodes and restart affected processes. Successful acknowledgment resumes after replication is available.
4. Check `/readyz`, agent reconnection, log cursors, open problems, backlog, and workspace data. Rejoin a former primary from a cold copy of the current authorized replica.

If local sources differ from the replicated configuration digests, the new primary keeps the active snapshot and pauses automatic refresh. Verify sources and explicitly preview and publish. Restarting a shared process briefly interrupts its other domains. See the [full failover and drill notes](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/docs/shared-nothing-ha.md).
