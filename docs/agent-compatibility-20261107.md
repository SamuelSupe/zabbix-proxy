# 真实 Zabbix Agent 深度验证（2026-11-07）

本文记录 12:24 的独立快照。后续 TLS 1.3 PSK、eventlog 修复和三版本原生语义对照见
[扩展报告](compatibility-extension-20261107.md)，不要把本文旧产物视为包含后续改动。

## 结论和范围

Linux 上的真实 Zabbix Agent/Agent 2 已完成主动、被动、明文、证书和原生 PSK
数据链路验证。测试使用 OrbStack 的 Linux arm64，实际二进制版本为
**6.0.49、7.0.32、7.4.16**，共 18 个 Agent 实例；镜像摘要及 `-V` 原始输出归档。
DataWay 按约定使用模拟接收端，实际解码 Protobuf/gzip，并同步落盘回执。

这证明下述场景可以与真实 Agent 通信，不代表同系列所有补丁版本、Windows，
或完整 Zabbix Server 模板语义兼容。完整缺口继续列于 [兼容清单](compatibility.md)。

## 本轮修复

### 7.x 被动检查没有使用逐项超时

旧实现始终发送裸 key。在真实 **Agent 7.4.16（agentd）** 上，Agent 本地
`Timeout=1`、网关检查项 `timeout: 4s`、UserParameter 执行 2 秒时，收到
`ZBX_NOTSUPPORTED: Timeout while executing a shell script.`，没有成功数值。
复现结果：`test-results/agent-deep-20261107-121002/result.json` 和同目录回执。
Agent 2 的同一 2 秒向量没有复现该失败，不能把结果泛化为两种 Agent 均失败。

现在先发送 JSON `passive checks` 和整数秒 timeout，识别结构化 value/error；
6.0 明确拒绝 JSON 时重新连接、回退裸 key，并缓存旧接口能力一小时。
地址或认证身份变更会重新探测。JSON 中的业务文本保持原样；没有 value/error
的 Agent 2 结果表示暂无数据，不写零值、不产生错误或恢复事件。
行为依据：[官方 Agent 协议与回退约定](https://www.zabbix.com/documentation/7.4/en/manual/appendix/items/activepassive)。

### 原生 TLS 丢失 Go socket 截止时间

OpenSSL 接管 `tcp.File()` 后，原先的 Go deadline 不再约束复制出的 fd，且
固定的十秒 socket timeout 不能表示跨多次读取的总期限。现在保留绝对 deadline，
到期 shutdown 原生连接，打断握手或读写；计时器停止和 fd 关闭相互同步，避免
计时器误操作复用后的 fd。请求取消或服务退出也会中断尚未完成的原生握手。
被动请求的连接、TLS 和旧协议回退共享同一总期限。

原生回归分别验证停滞握手到期、握手期间取消、真实 PSK 握手后持续分段读取，后者不能靠不断收到
少量字节延长总期限。被动采集的秒和纳秒时间戳也改为从同一次时钟读取生成。

### 一个无效检查项会拒绝整个主动批次

旧处理器遇到已停用或被动检查项便返回整批 failed，阻碍同批合法数据持久化。
现在逐项剔除无效值，持久化合法值后返回 success 与 processed/failed 计数。
跨主机数据、未知项也按值拒绝。存储失败和容量不足仍返回 failed，不能误确认。

回归通过压缩帧发送混合批次、重复相同 session/value ID，核对合法的同时间戳
样本没有被合并、重发不重复入队；另用不足容量验证整笔接收回滚。
这与官方“失效检查项不重试，合法值继续处理”的批次约定一致。

## 实际验证记录

以下路径均相对于仓库根目录。真实 Agent 发出的数据与测试客户端构造的协议
边界向量分别列示，构造向量不能代替真实 Windows Agent 验收。

| 验证 | 结果和证据 |
| --- | --- |
| 基础 18 组合，含依赖项和计算项 smoke | **90/90**；`test-results/matrix-20261107-122414/result.json` |
| 真实 Agent 状态场景 | **通过**；`test-results/agent-deep-20261107-122414/result.json`；18 个 Agent 的 108 条指定日志逐条核对，无缺失或重复；覆盖追加/rename 轮转、缺失文件错误和恢复、配置添加/停用、网关 SIGKILL、下游暂停、真实 Agent 缓冲重连、Agent 重启和游标 |
| 协议/认证边界向量 | 同一 deep 目录；配置 revision no-op、heartbeat、压缩混合批次、session/value 去重、日志元数据、证书 subject/CA/缺少客户端证书、错误 PSK identity/secret、明文降级拒绝 |
| WAL ACK 遗失与响应丢失 | `test-results/wal-20261107-122415/result.json`；重启后 2 条输出仍在，相同批次不重复入队，下游丢响应后发生至少一次重试且载荷/事件 ID 不变，最终 outbox=0 |
| 官方 Server 语义抽样对照 | `test-results/semantics-20261107-121821/result.json`；固定 7.0.32，24 个预处理向量及 LLD、覆盖规则、计算项、Trigger 依赖/问题恢复事件序列通过 |
| Go 运行回归 | OrbStack arm64 `go test -race ./...` 通过；覆盖混合批次、满队列回滚、JSON/旧被动协议、暂无数据和原生 TLS 期限 |
| 静态检查 | `go vet ./...` 通过；不是运行验收 |
| amd64 构建与运行回归 | OrbStack amd64 仿真下 `go test -race ./...` 和两个命令构建通过；日志在 `dist/agent-qualification/validation/amd64-test-build.log`，不代表物理 amd64 主机上的完整 Agent 矩阵 |
| 演示实例更新 | `test-results/agent-runtime-20261107-122644/result.json`；最终二进制已加载，readyz 和控制台 HTTP 200；配置 v4、配置文件和 DataWay 目标保留 |
| 运行镜像 | `test-results/package-20261107-122414/result.json`；UID 10001、只读根目录、WAL 收件、Duktape、控制台鉴权/发布及 DataWay 凭据发布通过 |

测试脚本 `scripts/agent-deep.py` 可以用 `--versions`、`--variants`、`--modes`
缩小范围，`--timeout-only` 仅执行慢检查项，`--subnet` 选择空闲 Docker 网段。
每次独立创建并清理自己的容器和网络；不会修改运行中的控制台配置。

本次最终 deep 测试运行于 12:24:14–12:26:51（UTC+8），是功能场景验证，不能当作
长稳或容量测量。共通过 20 个阶段断言，收到 7,158 条回执；该数量不是吞吐基准。
被测 arm64 网关 SHA256 为
`9dec5b524184bf435c3a2f6d2dcc967e95f24dd8852dda197a2c96d914e7b6cc`。

## 本地交付快照

`dist/agent-qualification/` 包含 Linux arm64/amd64 可执行文件、源码包、验证记录和
SHA256SUMS。arm64 本地运行镜像为 `zabbix-proxy:agent-qualified`，镜像 ID：
`sha256:94cde170c71a557e19c3720340a2d79bccd115aeb2b3b7d9dd5c0cc28063d827`。
标签仅表示本报告所列场景通过，未作完整兼容版本发布，也未推送远程镜像注册表。

## 尚未通过的验收范围

- Windows Agent/Agent 2 和 `eventlog[]`；本轮日志元数据构造向量只验证网关传递。
- 三个系列的完整预处理、宏、LLD 生命周期、计算函数和 Trigger 语义；目前原生
  语义对照只覆盖固定 7.0.32 的指定向量。
- 全部日志格式、copytruncate/快速多重轮转、编码和权限变化、跨平台插件场景。
- TLS 1.3 PSK、证书吊销/过期及完整密码套件组合。
- 24 小时持续运行与容量测量、真实磁盘断电、所有收件/计算/投递指令点崩溃。
- 真实 DataWay 下游查询；本任务按用户决定使用模拟服务。

因此当前可表述为“已验证指定 Linux Agent 版本和场景的数据链路兼容”，
仍不能表述为“完整替代 Zabbix Server”或“所有存量模板直接迁移均兼容”。
