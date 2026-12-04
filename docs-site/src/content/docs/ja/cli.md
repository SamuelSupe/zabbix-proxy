---
title: CLI リファレンス
description: 起動、設定の確認、プレビュー、キュー、障害、ディスカバリを操作するコマンドをまとめます。
---

設定を読み込むコマンドには `zabbix-proxy COMMAND -config /etc/zabbix-proxy/proxy.yaml` を指定します。以下のフラグは対応する各コマンドに指定してください。Unix 制御ソケット `control.sock` のモードは 0600 です。オンライン操作にはアクセス権のあるローカルアカウントを使用します。

## 起動と設定

| コマンド | 用途 |
| --- | --- |
| `version` | バージョン、OS、アーキテクチャ、ビルドのリビジョンを表示します。 |
| `run` / `run-cluster` | 単体ゲートウェイ、またはクラスター YAML を使ってノードを起動します。 |
| `check-config` | 候補設定が実行可能か確認します。 |
| `compatibility-report` | 移行時の診断を表示します。形式は `-format json\|text` で指定します（既定は JSON）。 |
| `inspect-config` | 候補設定の値の出所を表示します。稼働中のスナップショットは `-active -state-dir DIR` で確認します。 |
| `preview-config` | 影響、適用を妨げる項目、`plan_hash` を表示します。オフラインでファイルと比較するには `-against FILE` を使います。 |
| `reload-config` | 稼働中のインスタンスに適用します。`-expected-hash HASH` を指定すると一致する計画だけが適用されます。 |

## キュー、障害、ディスカバリの管理

| コマンド | 用途 |
| --- | --- |
| `status` | 滞留件数、失敗件数、設定状態を確認します。 |
| `replay-failed` | 送信に失敗したデータをキューに戻します。 |
| `problems` | 未解決の障害を一覧表示します。サービスが稼働している必要があります。 |
| `close-problem -host HOST -trigger ID -fault FAULT` | `df_fault_id` で指定した手動クローズ可能な障害をクローズします。稼働中のサービスが必要です。 |
| `set-discovered-state -host HOST -item KEY -enabled false` | 検出済みアイテムの状態を設定します。検出済みトリガーには `-trigger ID` を使います。リソースを一つ指定し、サービスの稼働中に実行します。 |
| `encrypt-state -state-dir DIR` | 設定した状態暗号鍵でオフライン移行します。[ストレージと復旧](../storage/)を参照してください。 |

`status` と `replay-failed` は稼働中の制御ソケットを優先し、オフラインでは排他書き込みロックを取得します。YAML を解析できない場合などは両方とも `-state-dir` を直接指定できます。オフラインで開く際にストレージ形式が更新されることがあります。
