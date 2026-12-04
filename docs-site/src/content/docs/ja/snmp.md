---
title: SNMP と ICMP
description: ネットワーク機器のポーリング、Trap、Inform、機器オブジェクト、ICMP を設定します。
---

ゲートウェイは UDP または TCP で SNMP v1/v2c/v3 を直接ポーリングします。コンソールの **データ収集 → SNMP** で機器を管理できます。技術名と基盤の設定はエージェントホストと共通です。

## ポーリングを設定

```yaml
hosts:
  - host: core-switch
    snmp_interfaces:
      - id: snmp1
        main: true
        address: 192.0.2.20:161
        version: 2c
        community_file: secrets/switch-community
        combined_requests: true
    items:
      - key: system.uptime
        mode: snmp
        snmp_oid: sysUpTime.0
        value_type: uint
        delay: 30s
        timeout: 3s
```

各インターフェースに一意の ID を付け、プライマリは一つまでにします。アイテムの `snmp_interface` で個別に指定できます。v3 ではセキュリティ名、レベル、必要な認証・暗号化ファイルを設定します。本番の認証情報はサービスユーザーが読み取り可能な非公開ファイルに置いてください。数値 OID を推奨します。ベンダー MIB はプロセス環境変数 `MIBS` と `MIBDIRS` で読み込みます。

| OID の構文 | 用途 |
| --- | --- |
| 通常の OID、`get[OID]` | 単一の値を取得します。同一インターフェースとタイムアウトを使う通常の OID はまとめて取得できます。 |
| `walk[OID,...]` | 一つ以上の起点を走査します。v2c/v3 は GETBULK、v1 は GETNEXT を使います。 |
| `OID[index,indexOID,value]` | インデックス列の値全体を照合し、対象列を読み取ります。 |
| `discovery[{#MACRO},OID,...]` | 完全なインデックス接尾辞でディスカバリ行を結合します。 |

Zabbix 7.x の SNMP walk/get 構文と対応する保存前処理を使用できます。コンソールの実機テストでは独立した状態で OID と保存前処理の結果を確認できます。有効な SNMP 機器は既定で 5 分ごとに `snmp_object` を生成します。`snmp_objects.enabled`、`interval`、`device_namespace` で調整してください。

## Trap と Inform を受信

ネイティブ UDP では `snmp_traps.listen: 0.0.0.0:1162` を設定します。Snmptrapd/SNMPTT の `ZBXTRAP` ファイルを読むには `snmp_traps.file` を使用します。同じ通知は一つの入力だけに送ってください。待受先は起動時設定です。

UDP 通知の送信元と認証情報を機器設定と照合します。別のアドレスから通知する機器には `trap_sources` を指定してください。対象インターフェースで `mode: snmptrap` と `snmptrap[regex]` または `snmptrap.fallback` を使います。v2c/v3 の Inform は WAL のコミット後に応答します。通常の UDP Trap に応答はありません。ファイル入力は読み取り位置を保存するため、未読のローテーションファイルを保持してください。Trap は[ログ](../dataway/)として送信されます。

## ICMP で到達性を確認

`mode: icmp` を設定し、`icmpping`、`icmppingloss`、`icmppingsec` のいずれかを使用します。キー単体と空のパラメーターリストに対応します。`icmp_interface` がない場合はエージェントのプライマリ、次に SNMP のプライマリを使います。各回 3 個のエコー要求を送信し、全損失時は各キーでそれぞれ 0、100、0 を返します。DNS、コマンド、権限の問題は収集エラーになります。[Linux の権限設定](../deployment/)も参照してください。

[SNMP の設定例](https://github.com/SamuelSupe/zabbix-proxy/blob/main/examples/snmp.yaml) · [プロトコルの詳細と検証記録](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/snmp.md)
