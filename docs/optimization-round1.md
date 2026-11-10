# 第一轮优化与验证

日期：2026-11-06，Asia/Singapore。本轮集中处理收发队列的积压成本和数据正确性，
继续采用直接本地 WAL，没有引入数据库，也没有减少原有的刷盘提交边界。

## 修改

1. **发件按类别维护有序索引。** 每次取批不再扫描所有类别再排序。
   已投递前缀和失败问题后方的索引空洞都能回收，避免一个长期失败问题让索引一直增长。
   同一问题的失败/退避记录仍然阻止恢复事件提前发送。
2. **状态计数随提交增量更新。** 健康检查和被动调度不再为了统计队列扫描全部发件。
   计数与索引在恢复时从持久状态重建，不构成第二份持久化数据。
3. **减少收件重复解码。** 顺序消费时缓存最近一条不超过 4 MiB 的 WAL 记录的解码结果。
   缓存仅有一条记录，读取结果不暴露可修改的内部指针，清空收件或换批后释放旧缓存。
4. **按字节组批。** 配置的条数限制之外，增加 8 MiB 未压缩 Protobuf 组批限制。
   单条大于该值时独立发送，不能拆开 Protobuf 记录。取批仅缓存最近一条解码事务。
   WAL 事务本身的大小限制仍为 256 MiB；这不是对整个进程内存的硬上限承诺。
5. **运行中发现 WAL 损坏后停止确认新数据。** 读取失败置存储故障状态，阻止后续提交，
   `readyz` 返回不可用；不再允许某个历史查询仅返回 Unknown 后继续确认新数据。
6. **保留被动项的完整 JSON 文本。** 旧协议以 item key 发请求时，响应体是值本身。
   原实现会把形如 `{"data":[{"value":"..."}]}` 的应用数据误作响应信封并截取内部值。
   已移除该猜测，错误状态仍按协议处理。协议依据见
   [Zabbix 6.0 被动检查文档](https://www.zabbix.com/documentation/6.0/en/manual/appendix/items/activepassive#passive-checks)。

WAL 版本保持为 1。新增的发件载荷长度提示是可选字段，旧检查点缺失该字段时从载荷恢复，
无需迁移或清空队列。对旧检查点的字节限制、失败队列顺序和恢复后状态计数均有回归验证。

## 微基准

同一台 Apple Silicon 宿主机、OrbStack Linux arm64、同一开发容器与 Go 工具链。
每项运行 100 次，重复 5 组，表内取中位数；没有使用 race detector 计时。

| 路径 | 优化前 | 优化后 |
| --- | ---: | ---: |
| 1,000 条 event 积压时取 metric 批次 | 10.563 μs/op | 2.866 μs/op |
| 100,000 条 event 积压时取 metric 批次 | 623.637 μs/op | 3.087 μs/op |
| 100,000 条发件的状态查询 | 1,206.867 μs/op | 0.1783 μs/op |
| 每条收件读取并提交（64 条 × 1 KiB 的收件批次） | 2.313 ms/op | 1.176 ms/op |
| 同上，每次内存分配字节 | 166,679 B/op | 3,821 B/op |
| 同上，每次分配次数 | 164 | 9 |

发件基准为一个 metric 等待发送，另有指定数量的 keyevent 积压；测量的是跨类别积压
造成的取批成本。不是整个服务快了同样倍数。收件基准保留真实 WAL 提交和 fsync，
fsync 的单机波动较大；其延迟数字不作为稳定吞吐承诺。内存分配减少约 97.7%。

原始结果：`test-results/optimization-round1/before.txt`、`after.txt`、`comparison.json`。
基准代码：`internal/store/queue_bench_test.go`。复现当前版本：

```sh
docker run --rm -v "$PWD:/src" -v "$HOME/go/pkg/mod:/go/pkg/mod" \
  -v zabbix-proxy-go-build:/root/.cache/go-build zabbix-proxy-dev \
  go test ./internal/store -run '^$' \
  -bench 'BenchmarkQueueBacklog|BenchmarkConsumeReceivedBatch' \
  -benchmem -benchtime=100x -count=5
```

## 运行验证

- Linux arm64 和 amd64 的完整 `go test -race ./...` 通过；amd64 在 OrbStack 执行，
  宿主机为 Apple Silicon，不能称为物理 amd64 主机验收。
- `go vet ./...` 通过，属于静态检查。
- 独立 2 MiB tmpfs 的真实收件/检查点 ENOSPC 恢复测试通过。
- 新增回归覆盖字节边界、超大单条、旧检查点、重复失败计数、恢复重放、索引空洞回收、
  缓存返回值隔离、运行中损坏停止 ACK、被动 JSON 文本保真。
- 官方 Agent/Agent 2 的 6.0、7.0、7.4 × 明文/PSK/证书基础矩阵再次通过 54/54。
  结果：`test-results/matrix-20261106-162124/result.json`。
- 丢弃 Agent 成功响应后的重发、网关强杀重启、下游不可用与 DataWay 落盘后丢响应
  再次通过，事件载荷和身份保持稳定。
  结果：`test-results/wal-20261106-162139/result.json`。

- arm64 运行镜像再次通过 UID 10001、只读根文件系统、WAL 收件和 Duktape 计算检查。
  结果：`test-results/package-20261106-162518/result.json`。

## 本轮产物

`dist/round1/` 包含源码包、Linux amd64/arm64 开发构建、arm64 镜像归档及 `SHA256SUMS`。
本地镜像标签为 `zabbix-proxy:wal-opt1`，镜像 ID 为
`sha256:cbd3a62e7671984491fb1e62a0fbce0b8079dd3ab68f9150a50fb8457ab8181b`。
上一版 `dist/` 根目录归档仍保留；它们不是本轮优化构建，没有推送远程发布。

本轮不是完整兼容发布：完整模板语义、官方 Server 对照、Windows eventlog、24 小时
持续运行及容量资格验证仍未完成，见 [兼容清单](compatibility.md)。
