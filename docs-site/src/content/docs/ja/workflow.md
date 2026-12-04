---
title: 設定変更の手順
description: 候補設定と有効な設定を比較し、変更を確認して適用する方法と、設定元の障害からの復旧を説明します。
---

## 設定の確認と比較

```sh
zabbix-proxy compatibility-report -config candidate.yaml -format text
zabbix-proxy inspect-config -config candidate.yaml
zabbix-proxy inspect-config -active -state-dir /var/lib/zabbix-proxy/state
```

最初の二つのコマンドはファイルと設定元を読み取ります。最後のコマンドは稼働中のプロセスから永続化された有効なスナップショットを取得します。報告には設定値の出所、上書き、診断が含まれます。候補が準備完了であれば現行の検査に合格しています。ネイティブ Zabbix と動作が一致する範囲は別途検証してください。

## プレビューと適用

ファイルまたは API の変更を保留するには `reload_mode: manual` を使用します。再読み込みポリシーは起動時設定です。相対参照を維持するため、候補ファイルを現在の設定と同じディレクトリに置いてください。

```sh
zabbix-proxy preview-config -config /etc/zabbix-proxy/candidate.yaml \
  -state-dir /var/lib/zabbix-proxy/state > preview.json
```

`changes`、`diagnostics`、`restart_required`、ディスカバリへの影響、`plan_hash` を確認します。確認済みの候補で主設定をアトミックに置き換え、適用します。

```sh
zabbix-proxy reload-config -config /etc/zabbix-proxy/proxy.yaml \
  -state-dir /var/lib/zabbix-proxy/state -expected-hash 'PLAN_HASH'
```

候補または有効なリビジョンが変わったら再度プレビューします。オフラインで比較するには `preview-config -against previous.yaml` に基準ファイルを指定します。SIGHUP による再読み込みは非同期です。`status` で結果を確認してください。

## ホットリロードと復旧

ホスト、テンプレート、収集ルール、マクロ、API 設定元、DataWay のベース URL・トークン参照・バッチ件数はホットリロードできます。待受先、状態ディレクトリ、ワーカーや受付の上限、グローバル TLS パス、コンソール、Trap 入力、再読み込みポリシーなどの起動時設定の変更は `restart_required` に表示されます。

インポート、API 設定元、計算グラフのコンパイルに失敗すると、ゲートウェイは直近の有効なスナップショットを保持します。受け付け済みで計算待ちのサンプルには元の設定リビジョンが適用されます。DataWay はグローバルな送信先です。切り替えは未確認データと失敗キューの再送にも影響します。[DataWay への送信](../dataway/)を参照してください。
