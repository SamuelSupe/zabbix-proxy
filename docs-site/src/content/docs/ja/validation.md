---
title: 検証
description: ネイティブ環境との比較、実エージェント、復旧、移行の検証記録と再現コマンドを案内します。
---

ここで紹介するのはリポジトリに記録された既存の結果です。サイトのビルド時にこれらのテストは実行されません。再検証の際は入力、イメージのダイジェスト、バージョン、報告を保存してください。モックの受信記録と本番ワークスペースでの結果は区別して記録します。

## ネイティブ動作と移行の検証記録

| 報告 | 対象範囲 |
| --- | --- |
| [3 バージョンのネイティブ比較](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/native-matrix-20261118.md) | 6.0.49、7.0.32、7.4.16 各 26 ケース、計 78/78 の過去の結果。 |
| [公式テンプレートの移行](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/compatibility.md) | MySQL、PostgreSQL、Generic Network Device、Cisco IOS の代表的なチェックと復旧経路。 |
| [実エージェント](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/agent-compatibility-20261107.md) | 公式 Agent と Agent 2、アクティブ設定の更新、ログカーソル、ローテーション。 |
| [ランタイムの回帰検証](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/runtime-regressions.md) | 送信、状態の復旧、実行時の境界条件、Go 1.27.5 検証および v1.2.0 セキュリティ強化。 |
| [フェイルオーバー訓練](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/shared-nothing-ha.md) | ドメインの分離、切り替え、受信記録の突き合わせ。 |

## Linux での再現

リポジトリのルートから実行します。依存関係、必要なイメージ、フラグは各報告を確認してください。ネイティブのエクスポート／API 比較、エージェント通信、送信、WAL 復旧にはそれぞれ個別の検証があります。

```sh
make dev-image
make test
make check
make build
python3 scripts/agent-matrix.py --seconds 120
python3 scripts/wal-recovery.py
```

`make test` は Go の競合検出器を有効にします。`make check` は静的解析です。実エージェント用スクリプトには公式コンテナイメージが必要です。通常は `test-results/` に結果が保存されます。対象範囲、スキップ、受信記録、保存された入力を確認してください。

## その他の検証資料

- インターフェースと可用性は[複数インターフェース](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/agent-interfaces-20261108.md)と[パッシブ可用性](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/passive-agent-availability-20261108.md)を参照してください。
- テンプレート実行は[関数仕様の JSON](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/contracts/zabbix-functions.json)、[保存前処理の状態](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/preprocessing-state-20261108.md)、[テンプレートの動作仕様](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/template-semantics.md)で確認できます。
- ディスカバリとイベントは[ネストしたルール](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/lld-nested-sync-20261109.md)、[消失リソースの削除](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/lld-reclamation-20261110.md)、[グローバル相関](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/event-correlation-lld-20261108.md)を参照してください。
- 出力と永続化は[HOST オブジェクト](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/host-object-20261108.md)、[出力チャネル](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/output-channels-20261108.md)、[WAL の回収](https://github.com/SamuelSupe/zabbix-proxy/blob/main/docs/wal-retention-20261109.md)で説明しています。

[すべての原報告を閲覧](https://github.com/SamuelSupe/zabbix-proxy/tree/main/docs)。一部の報告は中国語です。
