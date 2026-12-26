---
title: 設定リファレンス
description: YAML の起動時設定、収集オブジェクト、設定元の優先順位、設定例を説明します。
---

主設定は厳格な YAML デコードを使用します。相対パスは主設定ファイルのディレクトリを基準に解決します。[CLI](../cli/) でファイルを検証し、稼働中のインスタンスで有効な設定を確認してください。

## 起動と送信

| 項目 | 既定値または用途 |
| --- | --- |
| `listen` | `127.0.0.1:10051`。エージェントの接続を受け付けます。 |
| `admin` | `127.0.0.1:10052`。ヘルスチェックと任意のコンソールを提供します。 |
| `state_dir` | `var/state`。本番では永続ディレクトリを指定します。 |
| `workers` | 既定は 16。範囲は 1～1024。 |
| `max_frame` | 既定は 16 MiB。バイト単位で 1024～134217728。 |
| `max_pending` | 既定は 1000000 件。 |
| `reload_mode` | `auto` または `manual`。既定は `auto`。 |
| `dataway` | ベース `url`、`token_file`、`batch`（既定 500）。`disabled: true` は DataWay のみ停止します。 |
| `dataway.prometheus` / `dataway.zabbix_server` | 任意の永続[転送先](../dataway/)。既定では無効です。 |
| `zabbix_forward` | 任意のホットリロード対応 Active Agent [試運用二重書き込み](../server-sync/)（Zabbix Server 向け）。既定では無効です。 |
| `tls` / `console` / `snmp_traps` | グローバル TLS ファイル、コンソール（`console.probe_urls` 許可リストを含む）、Trap 入力。起動時設定の変更には再起動が必要です。 |

## 収集と計算

| 項目 | 用途 |
| --- | --- |
| `hosts[].host` / `name` | ホストの技術名と任意の表示名。 |
| `agent_interfaces` / `snmp_interfaces` | ID で接続先を設定し、アイテムを特定のインターフェースに割り当てます。 |
| `items[].key` / `mode` / `value_type` | 完全なアイテムキー、実行モード、データ型。`uint`、`float`、`text`、`string`、`log` を使用できます。 |
| `delay` / `timeout` / `history` / `trends` | 収集間隔、タイムアウト、生の履歴と数値トレンドの保存期間。 |
| `preprocessing` / `discovery` / `triggers` | 順序付きの保存前処理、ディスカバリ定義とプロトタイプ、障害／復旧条件。依存アイテムは `master`、計算アイテムは `formula` を使用します。 |
| `agent_availability` / `snmp_availability` | 到達不能の判定期間、再試行間隔、利用不可時の間隔。既定値はそれぞれ `45s`、`15s`、`60s`。 |
| `host_objects` / `snmp_objects` | HOST オブジェクトと SNMP 機器オブジェクトを生成します。個別に有効化し、間隔を設定できます。 |
| `macros` / `secret_macros` / `vault` | マクロと外部認証情報。外部シークレットマクロには[状態の暗号化](../storage/#状態の暗号化)が必要です。 |
| `regular_expressions` / `correlations` | グローバル正規表現とイベント相関。 |

## 設定元と優先順位

`zabbix_api` が土台です。`imports` のファイルをリスト順に重ね、最後に主設定で明示した項目を適用します。ホストは技術名、アイテムは完全なキーでマージされます。テンプレートとマクロは適用前に展開されます。明示的な空のコレクションやゼロ値で継承値を上書きできます。オブジェクトを無効にするには `enabled: false` を指定します。省略した項目は継承されます。[設定変更の手順](../workflow/)と[テンプレートの移行](../migration/)も参照してください。

実行時の互換バージョンを固定するには `semantics_version` を使用します。インポートには移行元バージョンを含められます。`timezone` はローカル時刻に依存する処理に影響します。機能別の YAML は[設定例](https://github.com/SamuelSupe/zabbix-proxy/tree/main/examples)にあります。
