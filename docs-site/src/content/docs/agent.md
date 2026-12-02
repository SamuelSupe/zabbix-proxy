---
title: Zabbix Agent
description: 配置主动与被动采集、Agent 接口、明文白名单及双向 TLS 认证。
---

网关可直接接收现有 Zabbix Agent 和 Agent 2 的主动检查，并执行被动轮询。网关使用 `host` 技术名称识别主机。Agent 自身仍负责实现它所提供的 item key 和插件。

## 主动与被动采集

| 模式 | 连接方向 | 配置 |
| --- | --- | --- |
| `active` | Agent → 网关，通常 TCP 10051 | Agent 设置匹配的 `Hostname` 和 `ServerActive`。这是 Agent 检查项的默认模式。 |
| `passive` | 网关 → Agent，通常 TCP 10050 | Agent 的 `Server` 允许网关源 IP；主机配置 `address` 或 `agent_interfaces`，检查项设为 `mode: passive`。 |

多接口时检查项可用 `agent_interface` 显式选择接口；未指定时使用主接口。被动接口分别跟踪可用性、失败重试和端点代际。7.x 使用 JSON 协议探测，旧 6.0 Agent 可回退旧协议。无值的 JSON 响应不会生成零值样本。

```yaml
hosts:
  - host: linux-01
    address: 192.0.2.10:10050
    transport: unencrypted
    allowed_ips: [192.0.2.10/32]
    items:
      - key: system.uptime
        mode: passive
        value_type: uint
        delay: 30s
        timeout: 3s
```

## 认证与 TLS

明文主动接入必须配置源 IP 或 CIDR 白名单。生产跨网络接入可使用 PSK 或证书。网关 YAML 的方向以网关为视角，Agent INI 的方向以 Agent 为视角。

| 连接方向 | 网关主机字段 | Agent 字段 |
| --- | --- | --- |
| 网关主动连 Agent | `tls_connect`，单值 | `TLSAccept` |
| Agent 主动连网关 | `tls_accept`，列表 | `TLSConnect` |

可继续使用旧 `transport` 同时设置两方向。PSK 使用相同的十六进制密钥和身份，网关配置 `psk_file`、`psk_identity`，Agent 配置 `TLSPSKFile`、`TLSPSKIdentity`。证书模式配置全局 `tls.ca`、`tls.cert`、`tls.key`，以及主机的 `subject` 和可选 `issuer`（OpenSSL RFC2253 格式）。可用 `tls.crl` 配置吊销列表。两端都要允许所选传输与身份。

## 验证采集

检查主动配置能返回预期检查项，或被动 Agent 日志未拒绝网关。核对收件、队列和目的地数据三处。Linux 轮转日志使用 `log` / `logrt`；日志游标随确认持久化。Windows eventlog 的验证范围见 [兼容性](../compatibility/)。

[多接口 YAML 示例](https://gitlab.jiagouyun.com/guance/zabbix_proxy/-/blob/main/examples/agent-interfaces.yaml)
