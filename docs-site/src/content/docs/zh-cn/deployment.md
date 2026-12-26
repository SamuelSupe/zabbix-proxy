---
title: Linux 部署
description: 校验 Linux 发布包、配置 systemd，并规划升级和回退。
---

发布包面向 Debian 12 的 `arm64` 和 `amd64`，包含动态链接的网关、systemd 单元、配置示例和离线文档。

## 安装

从 [GitHub 发布页](https://github.com/SamuelSupe/zabbix-proxy/releases) 下载对应版本的归档和 `SHA256SUMS`，将下例的版本号替换为实际下载版本。先校验，再解压。

```sh
version=v1.2.0
arch=$(dpkg --print-architecture)
package=zabbix-proxy-$version-linux-$arch
grep -F "  $package.tar.gz" SHA256SUMS | sha256sum --check --strict &&
  tar -xzf "$package.tar.gz" && cd "$package"
```

```sh
sudo apt-get update
sudo apt-get install -y ca-certificates curl libssl3 libcurl4 libpcre2-8-0 \
  libxml2 libduktape207 libsnmp40 iputils-ping
getent passwd zabbix-proxy >/dev/null || sudo useradd --system --user-group \
  --home-dir /var/lib/zabbix-proxy --shell /usr/sbin/nologin zabbix-proxy
sudo install -m 0755 bin/zabbix-proxy /usr/local/bin/zabbix-proxy
sudo install -m 0644 deploy/zabbix-proxy.service /etc/systemd/system/
zabbix-proxy version
```

## 配置并启动

首次安装执行以下初始化。升级时继续使用现有配置和凭据。

```sh
sudo install -d -m 0750 -o root -g zabbix-proxy /etc/zabbix-proxy
sudo install -m 0640 -o root -g zabbix-proxy deploy/proxy.yaml /etc/zabbix-proxy/proxy.yaml
sudo install -m 0640 -o root -g zabbix-proxy /dev/null /etc/zabbix-proxy/dataway.token
sudoedit /etc/zabbix-proxy/dataway.token
sudoedit /etc/zabbix-proxy/proxy.yaml
```

填写工作空间 Token 和 DataWay 基地址。将示例主机换成实际技术主机名，配置可信来源或 TLS 认证。按部署网络限制 Agent 接入端口，将管理端口留在环回或专用管理网络。保留持久的 `state_dir`。随包 systemd 单元允许写入 `/var/lib/zabbix-proxy`。

```sh
sudo -u zabbix-proxy zabbix-proxy check-config -config /etc/zabbix-proxy/proxy.yaml
sudo systemctl daemon-reload
sudo systemctl enable --now zabbix-proxy
curl -fsS --retry 10 --retry-connrefused --retry-delay 1 http://127.0.0.1:10052/readyz
sudo -u zabbix-proxy zabbix-proxy status -config /etc/zabbix-proxy/proxy.yaml
sudo journalctl -u zabbix-proxy -n 100 --no-pager
```

最后在目标工作空间查询对应样本。网络模板使用 ICMP 时，核对进程组在 `net.ipv4.ping_group_range` 中，并以服务账号执行 `ping -n -c 1 127.0.0.1`。需要 Web 发布时，按 [Web 控制台](../console/) 配置可写的主配置目录。

## 容器运行

在 Linux 中执行 `make dev-image` 和 `make image` 构建 `zabbix-proxy:dev`。镜像使用 UID 10001。为该 UID 挂载可写的持久状态目录，以及可读的配置与凭据目录。容器端口和 YAML 中的监听地址要匹配。将管理端口仅发布到受信接口。构建二进制文件和打包镜像使用同一架构。

## 升级和回退

从 1.0.1 起，网关可能写入 1.0.0 无法读取的合并历史帧。回退时请恢复升级前的停服备份。

1.1.0 新增两个投递队列和独立的监听设置。1.2.0 将构建与运行时工具链升级至 Go 1.27.5，新增可选的 Active Agent 试运行双写（`zabbix_forward`）并完成多项安全与稳定性加固，兼容 1.1.0 WAL 状态。升级前停服并完整备份状态与配置。回退至 1.0.x 时恢复对应的升级前备份，避免旧程序直接读取新队列。

1. 校验新包，记录当前版本，停止服务。冷备份完整状态目录、配置、外部凭据、导入文件和旧二进制。
2. 安装新二进制。涉及外部宏密钥时按 [状态迁移](../storage/#状态加密) 执行；涉及同步主备时在同一窗口更新双方。
3. 用服务账号执行 `check-config`，启动服务，核对就绪、队列和工作空间数据。systemd 单元有变更时执行 `daemon-reload`。
4. 回退前保全新版本状态，再还原相匹配的旧二进制和状态备份。单独更换二进制会遇到 WAL 格式不兼容；备份后确认的样本可能仅存在于新状态。

从已提交的源代码运行 `make release VERSION=v1.2.0` 可基于 `golang:1.27.5-bookworm` 构建双架构归档与校验和，输出目录为 `dist/release/v1.2.0/`。源码安装单元见 [deploy 目录](https://github.com/SamuelSupe/zabbix-proxy/tree/main/deploy)。
