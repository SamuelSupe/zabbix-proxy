---
title: Zabbix エージェント
description: アクティブチェック、パッシブチェック、エージェントインターフェース、双方向の TLS を設定します。
---

ゲートウェイは既存の Zabbix Agent または Agent 2 からアクティブチェックのデータを受信し、パッシブチェックではエージェントに問い合わせます。ホストの識別には技術名 `host` を使用します。利用可能なアイテムキーとプラグインはエージェントによって決まります。

## アクティブチェックとパッシブチェック

| モード | 接続方向 | 設定 |
| --- | --- | --- |
| `active` | エージェント → ゲートウェイ（通常 TCP 10051） | エージェント側で `Hostname` と `ServerActive` をゲートウェイの設定に合わせます。エージェントアイテムの既定モードです。 |
| `passive` | ゲートウェイ → エージェント（通常 TCP 10050） | エージェントの `Server` でゲートウェイの送信元 IP を許可します。ゲートウェイのホストに `address` または `agent_interfaces` を、アイテムに `mode: passive` を指定します。 |

複数のインターフェースがある場合、アイテムの `agent_interface` で明示的に選択できます。省略時はプライマリを使用します。パッシブチェックの可用性、再試行、接続先の世代はインターフェースごとに管理されます。ゲートウェイは 7.x の JSON プロトコルを試し、必要に応じて従来の 6.0 プロトコルを使用します。値のない JSON 応答をゼロとして記録することはありません。

```yaml
hosts:
  - host: linux-01
    address: 192.0.2.10:10050
    transport: unencrypted
    allowed_ips: [192.0.2.10/32]
    items:
      - key: system.uptime
        mode: passive
        value_type: uint
        delay: 30s
        timeout: 3s
```

## 認証と TLS

平文のアクティブ接続には送信元 IP または CIDR の許可リストが必要です。本番環境でネットワークをまたぐ場合は PSK または証明書を使用してください。接続方向はゲートウェイの YAML ではゲートウェイ側から、エージェントの INI ではエージェント側から見た方向です。

| 接続方向 | ゲートウェイのホスト設定 | エージェントの設定 |
| --- | --- | --- |
| ゲートウェイからエージェントへ | `tls_connect`（単一値） | `TLSAccept` |
| エージェントからゲートウェイへ | `tls_accept`（リスト） | `TLSConnect` |

従来の `transport` は両方向を設定します。PSK では、ゲートウェイの `psk_file`、`psk_identity` とエージェントの `TLSPSKFile`、`TLSPSKIdentity` に同じ 16 進数の鍵とアイデンティティを指定します。証明書を使う場合はグローバル設定に `tls.ca`、`tls.cert`、`tls.key` を、ホストに `subject` と必要に応じて `issuer` を OpenSSL RFC2253 形式で指定します。失効リストは `tls.crl` で指定します。両端で通信方式と接続相手の識別情報を許可してください。

## 収集の確認

アクティブチェックでは設定要求に目的のアイテムが返ること、パッシブチェックではエージェントのログにゲートウェイからの接続拒否がないことを確認します。受け付けた件数、キュー、送信先のデータも確認してください。Linux のローテーションログには `log` または `logrt` を使います。ログの読み取り位置は受け付け時に永続化されます。Windows イベントログの検証範囲は[互換性](../compatibility/)を参照してください。

[複数インターフェースの YAML 設定例](https://github.com/SamuelSupe/zabbix-proxy/blob/main/examples/agent-interfaces.yaml)
