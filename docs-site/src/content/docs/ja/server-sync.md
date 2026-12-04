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

ローカルのインポートと明示的な設定値が優先されます。同期済みの通常アイテム、トリガー、ディスカバリルール、プロトタイプは、ネイティブの識別子を使って履歴を引き継げます。アップグレード後はリンク解除や再作成の前に既存設定を一度同期してください。API 設定元を削除する前に、定義を失うオブジェクトと残る依存関係を確認します。

[必要な API 権限と同期の詳細](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/zabbix-server-sync.md)
