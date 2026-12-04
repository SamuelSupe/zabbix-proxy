---
title: クイックスタート
description: 実際の Zabbix エージェントを接続し、モック DataWay で収集から送信までを確認します。
---

同じ Linux 環境でゲートウェイ、モック DataWay、Zabbix Agent または Agent 2 を実行します。デコードされた受信記録で収集と送信を確認します。

## 前提条件

macOS では OrbStack の Linux を使用します。リポジトリのルートから 2 つの Linux バイナリをビルドします。開発コンテナには Go と必要なネイティブライブラリが含まれています。

```sh
make dev-image
make build
mkdir -p var/docs-demo
cp examples/token.example var/docs-demo/mock.token
```

## デモを起動

`var/docs-demo/proxy.yaml` を作成します。この構成では通信をループバックに限定し、デモ専用の状態ディレクトリを使用します。

```yaml
listen: 127.0.0.1:10051
admin: 127.0.0.1:10052
state_dir: state
dataway:
  url: http://127.0.0.1:8080
  token_file: mock.token
hosts:
  - host: demo-agent
    transport: unencrypted
    allowed_ips: [127.0.0.1/32]
    items:
      - key: system.uptime
        value_type: uint
        delay: 10s
      - key: agent.version
        value_type: text
        delay: 10s
```

一つ目のターミナルでモック受信側を起動します。

```sh
./bin/mock-dataway -listen 127.0.0.1:8080 -output var/docs-demo/receipts.jsonl
```

別のターミナルで設定を検証し、ゲートウェイを起動します。

```sh
./bin/zabbix-proxy check-config -config var/docs-demo/proxy.yaml
./bin/zabbix-proxy run -config var/docs-demo/proxy.yaml
```

## エージェントを接続

同じ Linux 環境のエージェントに以下の値を設定し、起動または再起動します。このホストでデモ用ポートが空いていることを確認してください。

```ini
Hostname=demo-agent
ServerActive=127.0.0.1:10051
```

別のマシンやコンテナのエージェントから接続する場合は、到達可能なゲートウェイアドレスを指定し、待受先と送信元の許可リストを調整します。本番設定と認証は[Linux への導入](../deployment/)と[Zabbix エージェント](../agent/)を参照してください。

## 受信記録を確認

```sh
curl -fsS http://127.0.0.1:10052/readyz
./bin/zabbix-proxy status -config var/docs-demo/proxy.yaml
tail -n 10 var/docs-demo/receipts.jsonl
```

`host` が `demo-agent` の受信記録を探します。`system.uptime` に対する `/v1/write/metric` の記録と、`agent.version` に対する `/v1/write/keyevent` の記録を確認します。最初の到着時間はアクティブチェックの更新間隔とバッファー間隔に依存します。届かない場合は[トラブルシューティング](../troubleshooting/)の順に受付、キュー、送信を調べてください。

終了時に両方のフォアグラウンドプロセスを停止します。次回は同じディレクトリを再利用するか、新しい状態・受信記録のパスを指定して最初から実行してください。
