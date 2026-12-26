---
title: 転送先の設定
description: DataWay、Prometheus Remote Write、Zabbix Sender、HTTP Stream 受信の設定方法を説明します。
---

コンソールの「管理 → 転送先の設定」で保存すると、すぐに反映されます。追加の 2 つの送信先は既定で無効です。必要な送信先を有効にしてください。

```yaml
dataway:
  url: https://dataway.example.com
  token_file: secrets/dataway.token
  batch: 500
  prometheus:
    enabled: true
    url: https://prometheus.example.com/api/v1/write
  zabbix_server:
    enabled: true
    address: zabbix.example.com:10051
```

送信先ごとに受信確認と再試行を行います。コピーごとに共通の `max_pending` 容量を消費します。無効化すると滞留分は保留され、新規のコピーは作成されません。アドレスやトークンの変更後は滞留分と再送分も新しい送信先に送ります。進行中の送信は旧送信先で完了する場合があります。

- **Prometheus** では Remote Write の受信を有効にします。Bearer トークンには `dataway` 配下の `prometheus.token_file` を使用できます。値は float64、時刻はミリ秒です。2⁵³ を超える整数は精度が低下する場合があります。`zbx_measurement` と `zbx_field` は元の測定名とフィールドを表します。
- **Zabbix Server（`dataway.zabbix_server`）** には同じ技術ホスト名とアイテムキーを持つトラッパーアイテムが必要です。Sender は独自の永続出力 WAL を介して前処理前の数値文字列とナノ秒を保持して転送します。派生メトリクスと自己監視は対象外です。トラッパーアイテムやプロキシを作成せずに試運用中の Active Agent データを既存の Zabbix Server へ二重書き込みする場合は、[Zabbix Server との同期](../server-sync/)の `zabbix_forward` を使用してください。
- **DataWay** はメトリクス、ログ、イベント、オブジェクトを受け取ります。ルール定義は `zabbix_monitor_rule` です。`dataway.disabled: true` で DataWay だけを停止できます。

## DataWay のベース URL

到達可能な HTTP(S) のベース URL を指定してください。ゲートウェイは書き込みパスを追加し、送信時にトークンファイルを読み込み、gzip 圧縮した Protobuf を送信します。

## 送信経路と命名

| データ | パス | 内容 |
| --- | --- | --- |
| 数値 | `/v1/write/metric` | 数値は元の型を保持します。 |
| ログ | `/v1/write/logging` | `log` アイテムと SNMP Trap は `message` を使用し、`source` と `service` は設定できます。 |
| イベント | `/v1/write/keyevent` | `text` と `string` は `df_message` を使用します。トリガーの状態変化と収集エラーもこの経路で送信されます。 |
| オブジェクト | `/v1/write/object` | エージェントの HOST オブジェクトと SNMP ネットワーク機器オブジェクト。 |

メジャーメントにはキーの最初のドットより前の部分を、フィールドにはキーと空でないパラメーターを使用します。ディスカバリで展開した LLD パラメーターはタグになります。完全なキーは `item_key` に保持され、明示した `measurement` と `field` が優先されます。

```text
system:system.uptime
net:net.if.in.bytes{ifname="eth0",item_key="net.if.in[eth0,bytes]"}
```

エンコード済みの滞留データは以前のメジャーメント名を保持します。古いクエリを移行するときは過去の `zabbix_agent` も対象に含めてください。

## 受信確認、再試行、隔離

4 種類のデータには独立した出力 WAL と送信処理があります。配信は少なくとも 1 回で、応答が失われた場合は重複することがあります。DataWay のキャッシュが受信を確認しても、取り込みはワークスペースで検索してください。バッチには件数と非圧縮 8 MiB の上限があり、単体で超過するレコードは単独送信されます。HTTP 400/413/422 ではバッチを縮小し、単独でも拒否されるレコードを隔離します。認証、流量制限、サービスのエラーでは滞留データを保持して間隔を空けて再試行します。

`status` でチャネル別の保留数と失敗数を確認します。原因を取り除いてから `replay-failed` で隔離されたデータをキューに戻します。送信先を切り替える前に、旧送信先への送信を完了させる必要があるか確認してください。未確認のデータ、新しい出力、再送は新しい送信先を使います。送信中のリクエストは旧送信先で完了する場合があります。ワークスペースをまたぐと障害と復旧が別々に記録されることがあります。

## Zabbix HTTP Stream の受信

「設定 → 待受ポートとプロキシの自己監視」で Stream アドレスを保存し、生成された Bearer トークンをコピーして再起動します。送信元でコネクタワーカーを有効にし、HTTP コネクタから数値型（浮動小数点または符号なし整数）の Item values を NDJSON で `POST /v1/history` に送信します。ネットワークをまたぐ場合は TLS リバースプロキシを使用します。1 バッチは 4,096 件かつ 2 MiB 以下、各行は 128 KiB 未満です。

200 はバッチの永続化を示します。応答が失われると再送で重複する場合があります。400 ではデータ、401 では認証を確認し、413 ではバッチを分割します。503 は容量と有効な送信先を確認して再試行します。全送信先が無効でも 503 になります。Zabbix への転送には `key` または `key_` を指定するか、[送信元アイテムを同期](../server-sync/)してホストと `itemid` からキーを復元します。未解決分は同期後に失敗キューから再送します。ループ防止のため転送済みの値を送信対象から除外してください。
