---
title: 快速开始
description: 在 Linux 上连接真实 Zabbix Agent，用模拟 DataWay 验证一条完整的数据链路。
---

在同一个 Linux 环境中运行网关、模拟 DataWay 和 Zabbix Agent 或 Agent 2，最终检查实际解码出的采集回执。

## 准备环境

macOS 用户在 OrbStack Linux 中执行以下命令。从仓库根目录构建两个 Linux 二进制文件。构建容器提供 Go 和所需的原生库。

```sh
make dev-image
make build
mkdir -p var/docs-demo
cp examples/token.example var/docs-demo/mock.token
```

## 启动演示

创建 `var/docs-demo/proxy.yaml`。这个配置把演示流量限制在环回网卡，状态保存在独立目录。

```yaml
listen: 127.0.0.1:10051
admin: 127.0.0.1:10052
state_dir: state
dataway:
  url: http://127.0.0.1:8080
  token_file: mock.token
hosts:
  - host: demo-agent
    transport: unencrypted
    allowed_ips: [127.0.0.1/32]
    items:
      - key: system.uptime
        value_type: uint
        delay: 10s
      - key: agent.version
        value_type: text
        delay: 10s
```

在一个终端启动模拟接收端。

```sh
./bin/mock-dataway -listen 127.0.0.1:8080 -output var/docs-demo/receipts.jsonl
```

在另一个终端检查配置并启动网关。

```sh
./bin/zabbix-proxy check-config -config var/docs-demo/proxy.yaml
./bin/zabbix-proxy run -config var/docs-demo/proxy.yaml
```

## 连接 Agent

在同一个 Linux 环境中的 Agent 配置里设置下列值，然后启动或重启 Agent。确认该主机上没有其他进程占用演示端口。

```ini
Hostname=demo-agent
ServerActive=127.0.0.1:10051
```

如果 Agent 运行在不同机器或容器，使用网关可达地址，调整网关监听地址及源地址白名单。生产部署和传输认证见 [Linux 部署](../deployment/) 和 [Zabbix Agent](../agent/)。

## 核对回执

```sh
curl -fsS http://127.0.0.1:10052/readyz
./bin/zabbix-proxy status -config var/docs-demo/proxy.yaml
tail -n 10 var/docs-demo/receipts.jsonl
```

在回执中查找 `host: demo-agent` 对应的数据。预期看到 `system.uptime` 的 `/v1/write/metric` 回执，以及 `agent.version` 的 `/v1/write/keyevent` 回执。首次收到数据的时间取决于 Agent 的主动检查刷新与缓冲周期。若没有回执，沿 [故障排查](../troubleshooting/) 检查接入、队列和投递。

演示结束后停止两个前台进程。后续测试可以复用该目录，也可以为新一轮测试指定新的状态和回执路径。
