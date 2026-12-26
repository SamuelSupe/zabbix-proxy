# Linux 部署与运维

发布包包含 `zabbix-proxy`、systemd 单元、安装配置和离线文档。网关可独立运行，也可以从 Zabbix Server 同步配置。二进制使用 Debian 12 构建并动态链接系统库。以下步骤适用于 Debian 12 的 `arm64` 和 `amd64`。

## 下载并安装

在 [GitHub 发布页](https://github.com/SamuelSupe/zabbix-proxy/releases) 下载对应架构的 `.tar.gz` 和同版本 `SHA256SUMS`。`uname -m` 显示 `aarch64` 时选择 `arm64`，显示 `x86_64` 时选择 `amd64`。以下命令以 `v1.2.0` 为例，在下载目录执行。

```sh
version=v1.2.0
arch=$(dpkg --print-architecture)
package=zabbix-proxy-$version-linux-$arch
grep -F "  $package.tar.gz" SHA256SUMS | sha256sum --check --strict &&
  tar -xzf "$package.tar.gz" && cd "$package"
```

进入解压后的目录后安装依赖和服务。

```sh
sudo apt-get update
sudo apt-get install -y ca-certificates curl libssl3 libcurl4 libpcre2-8-0 \
  libxml2 libduktape207 libsnmp40 iputils-ping
getent passwd zabbix-proxy >/dev/null || sudo useradd --system --user-group \
  --home-dir /var/lib/zabbix-proxy --shell /usr/sbin/nologin zabbix-proxy

sudo install -m 0755 bin/zabbix-proxy /usr/local/bin/zabbix-proxy
sudo install -m 0644 deploy/zabbix-proxy.service /etc/systemd/system/
/usr/local/bin/zabbix-proxy version
```

使用网络模板时，服务进程需要有权发送 ICMP Echo。随包 systemd 单元使用非特权账户并启用 `NoNewPrivileges`。用 `id -g zabbix-proxy` 和 `sysctl net.ipv4.ping_group_range` 核对服务组在允许范围内，再以该账户执行 `ping -n -c 1 127.0.0.1`。项目镜像使用无文件特权的 `ping`。容器可清空全部 capabilities，并将上述允许范围限于实际运行服务的组。

在首次安装时初始化配置。升级时继续使用已有配置和凭据。

```sh
sudo install -d -m 0750 -o root -g zabbix-proxy /etc/zabbix-proxy
sudo install -m 0640 -o root -g zabbix-proxy deploy/proxy.yaml /etc/zabbix-proxy/proxy.yaml
sudo install -m 0640 -o root -g zabbix-proxy /dev/null /etc/zabbix-proxy/dataway.token
sudoedit /etc/zabbix-proxy/dataway.token
sudoedit /etc/zabbix-proxy/proxy.yaml
```

- 在 `dataway.token` 写入工作空间 Token，在 `dataway.url` 填写 DataWay 基地址。网关按数据类别选择写入路径。
- 将 `demo-agent` 替换为 Agent 的技术主机名。在 `allowed_ips` 填写实际 Agent 地址或受信网段。跨网络部署可使用证书或 TLS-PSK，见 [Agent 传输配置](../README.md#configuration)。
- 将 `state_dir` 保留在持久磁盘。systemd 会创建 `/var/lib/zabbix-proxy`，网关在其下维护收件及四条独立输出 WAL。Agent 默认接入 TCP `10051`，管理端口 TCP `10052` 默认仅监听本机。

## 启动与检查

```sh
sudo -u zabbix-proxy zabbix-proxy check-config -config /etc/zabbix-proxy/proxy.yaml
sudo systemctl daemon-reload
sudo systemctl enable --now zabbix-proxy
curl -fsS --retry 10 --retry-connrefused --retry-delay 1 http://127.0.0.1:10052/readyz
sudo -u zabbix-proxy zabbix-proxy status -config /etc/zabbix-proxy/proxy.yaml
sudo journalctl -u zabbix-proxy -n 100 --no-pager
```

主动 Agent 使用匹配的 `Hostname` 和 `ServerActive=<网关地址>:10051`。被动模式还需在 Agent 的 `Server` 中允许网关地址，在网关主机中配置 Agent 地址，并将检查项设为 `mode: passive`。验证时检查 `status` 中的收件、各通道待发送和失败计数，以及 DataWay 目标工作空间中的实际数据。`/readyz` 表示网关可接收和持久化数据，投递状态通过 `status` 和 `/metrics` 检查。

控制台默认关闭，可按 [控制台说明](web-console.md) 启用认证与配置发布。随包 systemd 单元只允许写入状态目录，控制台发布需要按说明配置可写的主配置。配置导入、SNMP 和主备部署见 [Zabbix Server 同步](zabbix-server-sync.md)、[SNMP 采集](snmp.md) 和 [主备部署](shared-nothing-ha.md)。

## 升级与回退

1.0.1 可能写入 1.0.0 无法读取的合并历史检查点帧。1.1.0 及以上新增两个独立输出队列和 `state_dir/console/listeners.json`；1.2.0 升级至 Go 1.27.5，新增可选 `zabbix_forward` 试运行双写与多项安全加固，兼容 1.1.0 WAL 格式。回退至 1.0.x 或 1.0.0 时，请恢复升级前停服备份中的完整状态和旧二进制。

1. 校验新包，记录当前 `zabbix-proxy version`，停止服务 `sudo systemctl stop zabbix-proxy`。
2. 备份完整的 `state_dir`、`/etc/zabbix-proxy` 和旧二进制。若启用了控制台，同时保存配置引用的导入、私有凭据和发布文件。
3. 安装新二进制。使用环境变量、文件或 Vault 外部宏时，先按 [状态加密与离线迁移](storage.md#状态加密与离线迁移) 配置状态密钥并迁移已有状态。同步主备在同一窗口升级并使用同一把状态密钥。单元有变化时更新单元并执行 `sudo systemctl daemon-reload`。用服务账号运行 `check-config`，启动服务并检查 `/readyz`、`status` 和 DataWay 数据。
4. 若需回退，先停服务并保全新版本状态，再按 [WAL 升级说明](storage.md#文件及恢复) 恢复旧二进制及匹配的状态备份。备份之后确认的样本可能只存在于新版本 WAL 中，应先确认这些数据的投递或恢复方式。

## 从源码构建发布包

在已提交的源代码版本中运行 `make release VERSION=v1.2.0`。构建机需要支持两种 Linux 平台的 Docker、Git 和 `shasum`。Docker 分别使用 `golang:1.27.5-bookworm` 运行 `linux/arm64` 和 `linux/amd64` 构建环境。两套安装归档、对应源码包和 `SHA256SUMS` 生成在 `dist/release/v1.2.0/`。`zabbix-proxy version` 会显示版本、平台和构建所用的提交。
