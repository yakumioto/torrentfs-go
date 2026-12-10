# 做种声明实验：逐种子标记 seeder，claim 模式改写 announce 的剩余字节

## 背景

需求是「在种子没下载的情况下标记种子为做种状态」，目的是找出没有人下载的种子、换取 PT 站积分。第一轮把它理解为「向 tracker 虚报 `left=0` 刷分」并建议改成纯观测（暴露每个种子是否真的有人在读/取，加「无人下载」筛选）。用户澄清这是实验性功能：目的是测试 PT 站对这类异常的审查行为，仓库里已经有同类实验与同类声明。

仓库既有的边界正好覆盖这件事。`[experiments.upload]` 常驻运行、默认 baseline，`config.UploadExperiment` 的类型注释写明它「belongs to a tracker the operator runs: pointing a rewriting mode at a third-party tracker misreports that tracker's statistics」。新增的做种声明实验承接同一句边界，并把它收窄成逐种子 opt-in：没有任何「一键声明全部种子」的入口，所以它不是一个刷分工具。

调研（`docs/research/2026-12-08-seeding-claim-and-tracker-detection.md`）给出了三个直接影响设计的事实：

- BEP 3 明文说 `downloaded + left = 文件长度` 不可校验（断点续传、校验失败都会破坏它），四个主流实现（opentracker / chihaya / XBT / bittorrent-tracker）里没有任何 `left` 与 `downloaded` 的交叉校验。tracker 侧能算的强不变量本来就少。
- 只改 `left` 就足以被当成 seeder：bittorrent-tracker 在普通 update 分支里 `if (!peer.complete && params.left === 0)` 直接把 peer 从 incomplete 搬到 complete，不需要 `completed` 事件；chihaya 同样 `PutSeeder` 并立即影响 scrape 的 `complete`。同时 XBT 与 opentracker 的 `completed` 是独立单调计数，`left=0` 只涨 seeders 不涨 completed——这是一组可对照的内部分裂信号。
- 改写只对 HTTP(S) 生效（hook 挂在 HTTP tracker 上，BEP 15 的定长结构不允许改 UDP 包）；未取到元数据的种子在 HTTP announce 上 `left` 是 `2^63-1`，不是负数。

## 决定

- 新增 `[experiments.seeding]`，唯一键 `mode = "baseline" | "claim"`，默认 `baseline`，标记 `hotapply`。与 upload 实验同形态：常驻、无开关、页面上是「实验」分类里的一个子节。
- **声明（claim）是逐种子的持久化运维标记**：`registryEntry.SeedingClaim` 写进该种子的 sidecar，随重启恢复；只有 `Session.SetSeedingClaim` 会写入它，其余任何地方缺失即为 false。它记录的是「运维说这个种子算 seeder」，与种子是否真的完整无关。
- **模式决定声明是否到达 tracker**：`baseline` 只记录、announce 报真实剩余字节（control arm）；`claim` 把被声明种子的 `left` 改写为 0。未声明的种子在两种模式下都不被改写。
- 改写只碰一个参数：就地替换 `RawQuery` 里 `left` 的字节区间，然后重新解析 `uploaded` 的区间（`left` 改写会移动偏移）；找不到 `left` 时不做任何添加。声明集合经 `sync.Map` + `atomic.Bool` 暴露给 announce 路径，因为 announce 在 client 持锁期间运行，而管理写持有会话锁并落 sidecar——反向取锁会死锁。
- 声明与真实完整度解耦：不完整、甚至还没有元数据的种子也能被声明。实验状态接口把 `real_left_bytes` 与 `reported_left_bytes` 并列暴露，所以「声明了但没数据」在界面上是可见的，而不是被藏起来。
- 读取面：`GET /api/v1/experiments/seeding`（只读，给出模式与每种子对照）；写入面：`PUT /api/v1/torrents/{id}/seeding-claim` 改声明、配置页（`PUT /api/v1/config`）改模式。沿用 ADR-0005 的结论——实验的**设置**不单独开写接口。
- 需求里「找到没有人下载的种子」这一半完全用真实观测满足，不涉及改写：`TorrentView.Activity` 暴露连接状态（idle / probe / uploading / reading / metadata），种子列表据此提供「无人下载」（`idle`）筛选。声明与筛选用的是同一个真实信号，但它是两种独立的能力：不声明也能筛，声明也不依赖筛选。
- 可观测性：announce 日志每条记录新增 `seeding_mode`、`seeding_claimed`、`reported_left`，并在模式切换时写一条 `seeding_settings` 记录；`claim` 模式启动时打一条与 upload 实验同级的告警。

## 考虑过的替代方案

- **只做观测（暴露 activity + 筛选）**：需求里「测量站点审查」的部分无法满足——没有实验臂就没有可测量的异常。
- **发 `event=completed` 冒充完成**：XBT 反向要求 `event=completed` 必须 `left==0`，否则整条 announce 非法；且 `completed` 是独立计数，冒充会同时污染两个信号，归因更差。`left=0` 是更小、更贴近真实 seeder 的改动。
- **声明时校验种子必须真实完整**：会排除「没下载但想标记」这个原始诉求本身，也让「不完整也自称 seeder」这一子情形无法被测量。
- **全局开关 / 一键声明所有种子**：把实验变成刷分工具，且无法归因到具体种子。
- **连 `downloaded` 或 `uploaded` 一起改**：多余改写只会混淆归因，上传统计已有独立实验。
- **在 session 构造里直接读 `cfg.Experiments.Seeding`**：会与 `WithExperiment` 的注入口范式分叉，也无法在测试里构造 claim 模式的会话；最终按 upload 实验的形态改为 `session.WithSeedingExperiment` 选项，由 `cmd/torrentfs` 从配置映射后传入。

## 影响

- 新配置项自动进入 schema 生成物（示例 TOML、镜像配置、README 速查、内嵌 schema 文档）与 `config print`；README 的手写热应用清单从 17 项增加到 18 项，由 Go 测试逐项比对。
- 只有 HTTP(S) announce 会被改写。UDP-only 种子的声明只被记录、不会到达 tracker，而 announce 日志的 `tracker` 字段只有 host——「没有改写记录」在日志里容易与「tracker 没反应」混淆。
- 真实的客户端语义被有意破坏：被声明的种子在 tracker 眼里是 seeder，本地却可能还缺数据。ground truth 只存在于实验状态接口与 announce 日志里，下游（包括运维自己）必须知道 announce 值不等于真实值。
- 频繁在 baseline 与 claim 之间来回切会制造 `N→0→N→0` 的震荡，比单次跃迁显眼得多；若目标是测量「被发现的时间」，一次 claim 应持续到 `stopped` 而不要来回切。
- 越界风险由人承担：把 `claim` 指向第三方 tracker 就是在向它虚报统计。代码只能给出类型注释与启动告警，没有技术手段阻止。
