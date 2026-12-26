---
title: Zabbix Server との同期
description: 読み取り専用 API で選択したホストとリンク済みテンプレートを同期し、障害時には直近の有効な設定を保持します。
---

ゲートウェイは 1 台の Zabbix Server を設定元として利用できます。サーバーから設定を読み取り、データはエージェントと SNMP 機器から直接収集します。ネイティブ API との比較対象は 6.0、7.0、7.4 です。

## 同期を設定

**管理 → Zabbix Server** で URL とトークンを入力し、接続してホストを選択した後、プレビューして適用します。YAML で指定する場合は完全な HTTP(S) API URL を使用してください。

```yaml
zabbix_api:
  url: https://zabbix.example.com/zabbix/api_jsonrpc.php
  token_file: secrets/zabbix-api.token
  hosts: [linux-production-01, core-switch]
  interval: 60s
  sync_correlations: false
```

対象ホスト、テンプレート、依存先にアクセスできる読み取り専用トークンを使用します。接続テストではバージョンとホストの読み取りを確認します。完全な同期にはエクスポート、テンプレート、アイテム、トリガー、グローバルマクロ、正規表現、ディスカバリルール、プロトタイプの各 API メソッドも必要です。7.4 のネストしたディスカバリには `discoveryruleprototype.get`、グローバルイベント相関の同期には `correlation.get` と参照先ホストグループへのアクセスが必要です。シークレットマクロとエージェントの鍵はローカルで補ってください。

## 更新、上書き、無効化

`reload_mode: auto` は検証済みの更新を自動適用し、`manual` は確認用の計画を作成します。コンソールで同期した場合も適用前に計画を確認できます。設定元の障害、アクセス権の喪失、テンプレートの欠落、選択ホストの消失が起きた場合は、直近の有効なスナップショットを保持します。

新しい接続や同期間隔を公開すると、次回のバックグラウンド同期が予約されます。v1.0.1 で同期を有効にしてもバックグラウンド同期が始まらない場合は、ゲートウェイを再起動してください。

ローカルのインポートと明示的な設定値が優先されます。同期済みの通常アイテム、トリガー、ディスカバリルール、プロトタイプは、ネイティブの識別子を使って履歴を引き継げます。アップグレード後はリンク解除や再作成の前に既存設定を一度同期してください。API 設定元を削除する前に、定義を失うオブジェクトと残る依存関係を確認します。

## 試運用時の Zabbix Server への二重書き込み

並行移行期間中は `zabbix_forward`（またはコンソールの **管理 → Zabbix Server → Zabbix Server への二重書き込み（試運用）**）を有効にすると、確認済みの Active Agent の `agent data` と任意の `active check heartbeat` を TCP `10051` 経由で既存の Zabbix Server へ非同期に二重書き込みできます。[転送先の設定](../dataway/)の `dataway.zabbix_server`（Zabbix トラッパーアイテム向けに永続 WAL で数値メトリクスを送る経路）とは異なり、`zabbix_forward` は Active Agent プロトコルを使うため、既存サーバー側にプロキシを追加したりアイテム種別を変更したりする必要がありません。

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
  hosts: []             # 任意のホスト許可リスト。空の場合は全 Active Agent ホストを転送
```

- **バージョン間互換性（6.0 / 7.0 / 7.4）**：ゲートウェイ固有の `itemid` を除き、静的および LLD の Active アイテムを `(host, OriginalKey)` で送信します。合成された `HostObjectItem` はスキップし、Zabbix 6.0 がハートビート未対応を返した場合はハートビート転送を自動で停止します。
- **障害分離とメモリ上限**：ホスト単位で順序を保つ独立した非ブロッキングのメモリキューを使用します（`max_queue` 件数と総バイト上限 `32 MiB`、1 バッチ上限 `4 MiB`、溢れた場合は最古の項目から破棄、アイドルキューは `10m` で解放、指数バックオフ最大 `30s` で最大 4 回再試行）。既存サーバーの障害が Agent ACK、WAL 書き込み、DataWay 送信、`/readyz` を阻害することはありません。
- **セキュリティと観測性**：`tls_mode: cert` は `zabbix_forward.address` に対してサーバー証明書のホスト名／IP SAN と SNI を検証します。`tls_mode: host` の証明書モードではホスト設定の `subject` と `issuer` を検証します（`subject` が空の場合はホスト名／IP SAN と SNI の検証にフォールバックします）。`tls_mode: psk` はサーバー側で設定済みの `psk_file` を使用します。コンソールからの接続テストは現在有効な送信先または `console.probe_urls` に明示した宛先のみ許可されます。稼働状況は `zabbix-proxy status` および `/metrics` の `zabbix_proxy_forward_*` メトリクスで確認できます。

[必要な API 権限、同期、二重書き込みの詳細](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/zabbix-server-sync.md)
