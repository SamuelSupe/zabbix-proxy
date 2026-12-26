---
title: Linux への導入
description: Linux リリースの検証、systemd の設定、アップグレードとロールバックの手順を説明します。
---

リリースの対象は Debian 12 の `arm64` と `amd64` です。動的リンクされたゲートウェイ、systemd ユニット、設定例、オフライン文書を含みます。

## バイナリのインストール

[GitHub のリリース](https://github.com/SamuelSupe/zabbix-proxy/releases)から対象のアーカイブと `SHA256SUMS` を取得します。バージョンには取得したものを指定し、展開前にアーカイブを検証してください。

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

## 設定と起動

初回インストール時に設定を初期化してください。更新時は既存の設定と認証情報を引き継ぎます。

```sh
sudo install -d -m 0750 -o root -g zabbix-proxy /etc/zabbix-proxy
sudo install -m 0640 -o root -g zabbix-proxy deploy/proxy.yaml /etc/zabbix-proxy/proxy.yaml
sudo install -m 0640 -o root -g zabbix-proxy /dev/null /etc/zabbix-proxy/dataway.token
sudoedit /etc/zabbix-proxy/dataway.token
sudoedit /etc/zabbix-proxy/proxy.yaml
```

ワークスペースのトークンと DataWay のベース URL を設定します。例のホストを実際の技術名に変更し、信頼する送信元または TLS を設定します。エージェントの着信を導入先ネットワークに限定し、管理ポートはループバックまたは専用管理ネットワークで待ち受けます。`state_dir` は永続ストレージに置いてください。付属のユニットは `/var/lib/zabbix-proxy` への書き込みを許可します。

```sh
sudo -u zabbix-proxy zabbix-proxy check-config -config /etc/zabbix-proxy/proxy.yaml
sudo systemctl daemon-reload
sudo systemctl enable --now zabbix-proxy
curl -fsS --retry 10 --retry-connrefused --retry-delay 1 http://127.0.0.1:10052/readyz
sudo -u zabbix-proxy zabbix-proxy status -config /etc/zabbix-proxy/proxy.yaml
sudo journalctl -u zabbix-proxy -n 100 --no-pager
```

対象ワークスペースでサンプルを検索します。ICMP テンプレートではサービスのグループが `net.ipv4.ping_group_range` に含まれることを確認し、サービスユーザーで `ping -n -c 1 127.0.0.1` を実行します。Web からの設定適用に使うディレクトリは[管理コンソール](../console/)に従って書き込み可能にしてください。

## コンテナで実行

Linux で `make dev-image` と `make image` を実行して `zabbix-proxy:dev` をビルドします。イメージは UID 10001 で動作します。この UID から読み取り可能な設定と認証情報、書き込み可能な永続ストレージをマウントしてください。コンテナのポートを YAML の待受先に合わせ、管理ポートは信頼するインターフェースだけに公開します。バイナリとイメージは同じアーキテクチャでビルドしてください。

## アップグレードとロールバック

1.0.1 以降は 1.0.0 で読み取れない集約履歴フレームを書き込む場合があります。ロールバックにはアップグレード前のコールドバックアップを使用してください。

1.1.0 では送信キューが 2 つ増え、待受設定も別に保存されます。1.2.0 ではビルドおよびランタイムのツールチェーンを Go 1.27.5 に更新し、任意の Active Agent 試運用二重書き込み（`zabbix_forward`）とセキュリティ・安定性強化を追加しました（1.1.0 の WAL 形式と互換です）。アップグレード前に停止して状態と設定全体を保存してください。1.0.x に戻すときは、対応する旧バックアップを復元してください。旧バイナリで新しいキューを開かないでください。

1. 新しいアーカイブを検証し、現在のバージョンを記録してサービスを停止します。状態ディレクトリ全体、設定、インポート、外部認証情報、旧バイナリのコールドバックアップを取ります。
2. 新しいバイナリを配置します。外部シークレットマクロを使用する場合は[状態の移行](../storage/#状態の暗号化)に従います。同期レプリカの両ノードは同じ保守時間帯に更新してください。
3. サービスユーザーで `check-config` を実行します。サービスを起動し、準備状態、キュー、ワークスペースのデータを確認します。ユニットを変更した場合は `daemon-reload` を実行してください。
4. ロールバック前に新しい状態を保全し、対応する旧バイナリと状態のバックアップを復元します。旧バイナリでは新しい WAL 形式を開けない場合があります。バックアップ後に受け付けたサンプルは新しい状態にしか存在しない可能性があります。

コミット済みのソースで `make release VERSION=v1.2.0` を実行すると、`golang:1.27.5-bookworm` を用いて両アーキテクチャのアーカイブとチェックサムを `dist/release/v1.2.0/` に生成します。[デプロイ用ファイル](https://github.com/SamuelSupe/zabbix-proxy/tree/main/deploy)も参照してください。
