---
title: Linux deployment
description: Verify a Linux release, configure systemd, and plan upgrades and rollbacks.
---

The release targets Debian 12 on `arm64` and `amd64`. It includes a dynamically linked gateway, a systemd unit, sample configuration, and offline documentation.

## Install the binary

Download the matching archive and `SHA256SUMS` from [GitHub releases](https://github.com/SamuelSupe/zabbix-proxy/releases). Set the version to the one you downloaded. Verify the archive before extracting it.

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

## Configure and start

Initialize the configuration on first install. Keep existing configuration and credentials on upgrades.

```sh
sudo install -d -m 0750 -o root -g zabbix-proxy /etc/zabbix-proxy
sudo install -m 0640 -o root -g zabbix-proxy deploy/proxy.yaml /etc/zabbix-proxy/proxy.yaml
sudo install -m 0640 -o root -g zabbix-proxy /dev/null /etc/zabbix-proxy/dataway.token
sudoedit /etc/zabbix-proxy/dataway.token
sudoedit /etc/zabbix-proxy/proxy.yaml
```

Set the workspace token and DataWay base URL. Replace the example host with the actual technical name and configure trusted sources or TLS. Restrict agent ingress to the deployment network and keep the admin listener on loopback or a dedicated management network. Put `state_dir` on persistent storage. The bundled unit allows writes to `/var/lib/zabbix-proxy`.

```sh
sudo -u zabbix-proxy zabbix-proxy check-config -config /etc/zabbix-proxy/proxy.yaml
sudo systemctl daemon-reload
sudo systemctl enable --now zabbix-proxy
curl -fsS --retry 10 --retry-connrefused --retry-delay 1 http://127.0.0.1:10052/readyz
sudo -u zabbix-proxy zabbix-proxy status -config /etc/zabbix-proxy/proxy.yaml
sudo journalctl -u zabbix-proxy -n 100 --no-pager
```

Query the corresponding samples in the target workspace. For ICMP templates, confirm the service group is in `net.ipv4.ping_group_range` and run `ping -n -c 1 127.0.0.1` as the service user. For Web publishing, configure a writable main configuration directory as described in [Web console](../console/).

## Run in a container

Run `make dev-image` and `make image` on Linux to build `zabbix-proxy:dev`. The image runs as UID 10001. Mount writable persistent state and make the configuration and credentials readable by that UID. Match the container ports to the YAML listeners and publish the admin port only on a trusted interface. Use the same architecture for the binary and image builds.

## Upgrade and roll back

Version 1.0.1 and later can write packed history frames that 1.0.0 cannot read. Use the cold backup from before the upgrade if you roll back.

Version 1.1.0 adds two delivery queues and separate listener settings. Version 1.2.0 upgrades the build and runtime toolchain to Go 1.27.5, adds optional Active Agent trial dual-write (`zabbix_forward`), and includes security and stability hardening while remaining compatible with 1.1.0 WAL state. Stop the service before backing up its entire state and configuration. To return to 1.0.x, restore the matching pre-upgrade backup. Do not point the old binary at the new queues.

1. Verify the new archive, record the current version, and stop the service. Take a cold backup of the full state directory, configuration, imports, external credentials, and old binary.
2. Install the new binary. Follow [state migration](../storage/#state-encryption) when using external secret macros. Upgrade both members of a synchronous pair in the same window.
3. Run `check-config` as the service user. Start the service and verify readiness, queues, and workspace data. Run `daemon-reload` if the unit changed.
4. Before rolling back, preserve the new state, then restore the matching old binary and state backup. Older binaries may reject the new WAL format. Samples acknowledged after the backup may exist only in the new state.

Run `make release VERSION=v1.2.0` from committed source to produce both architecture archives (`golang:1.27.5-bookworm`) and checksums in `dist/release/v1.2.0/`. See the [deployment files](https://github.com/SamuelSupe/zabbix-proxy/tree/main/deploy).
