# 缓存容量派生内存预算，暂存缓冲不再无界

> **状态**：已实现。

## 背景

`cache.capacity` 一直是唯一的内存旋钮，README 称"缓存是有硬上限的内存 LRU"。实测它并不构成进程的内存上限：

- 配额只约束**已验证**的分片载荷，且 LRU 只在容量 7/8 的高水位与 3/4 的低水位之间振荡。线上容量 8GB 时驻留载荷最多 6.52GiB，从没到过 8GB。
- Go 默认 `GOGC=100` 让堆长到存活集的 2 倍。内存探针在 1GiB 容量下测得 RSS 稳态 = 存活集 × 2.07（`runtime.GC()` 后不变，`FreeOSMemory()` 才回落），2GiB 容量下线性复现为 3631MiB 对 1.75GiB 载荷。
- 下载中的分片缓冲（staging）完全在账外，`StagingStats` 的注释原文就是"intentionally outside the cache's hard capacity accounting"。它没有总量上限、没有淘汰，只在分片完成、分片失败或种子关闭时释放；被放弃的分片永久占一片内存——20 个在途分片在丢弃全部外部引用、`runtime.GC()` 加 `FreeOSMemory()` 之后仍然是 20 个 × 16MiB。
- 全仓库没有任何 `debug.SetMemoryLimit`、`GOMEMLIMIT`、`SetGCPercent`。

后果是内核 OOM kill，而不是可控的降级：Dec 04 00:10:50 的进程 `anon-rss` 达到 14.03GiB（`total-vm` 15.26GiB）才被杀，此前的八次死亡点停在 8.88–9.40GiB，那只是当晚宿主机可用内存的墙（可用内存曾低到 151MiB），不是进程自己的上限。容器因此每几分钟重启一次，exit code 137，正在播放的连接被直接切断。

## 决定

- **内存计划由容量派生，不新增配置键**。启动时 `memorybudget.Derive(cache.capacity)` 得到三项：载荷上限 = 缓存高水位（容量 7/8）；暂存预算 = 容量的 1/8 夹在 32MiB 与 256MiB 之间，且不超过容量；Go 堆软上限 = 载荷 × 1.2 + 暂存预算 + 256MiB 固定开销。

  8GB 容量因此得到 8,936,870,912 字节（8.32GiB）的堆上限，是载荷的 1.28 倍；默认 2GiB 容量得到 2,791,728,742 字节（2.60GiB），是载荷的 1.48 倍——小容量里固定开销占比更高，这是有意的。

- **用 `debug.SetMemoryLimit` 装上限，而不是 `GOMEMLIMIT` 环境变量**。计划在日志里以 `memory plan installed` 结构化输出（`cache_high_water_bytes` / `staging_bytes` / `heap_limit_bytes`），并且只在程序自己派生时安装一次，这样运维显式设置的 `GOMEMLIMIT` 仍然在计划安装之前生效、之后被计划覆盖，不会被静默忽略。
- **可用内存不足时只告警，不拒绝启动**。读 cgroup v2 / v1 的限额与 `/proc/meminfo` 的 `MemAvailable` 取较小值，计划超出时打 `Warn` 并给出 `overrun_bytes` 与 `suggested_capacity_bytes`（按同一模型反解能装下的最大容量）。进程已经跑起来的部署不该因为宿主机别的进程占了内存就起不来。
- **暂存缓冲有自己的字节预算**。每次为新分片分配缓冲前先按"最久没有被写入"淘汰其他分片的缓冲，正在写的分片永不被淘汰；单片大于整个预算时仍然分配（拒绝会卡住正在读它的人）。被淘汰的缓冲连同 `lastRead` / `lastWrite` 一起清掉，并在生成号（epoch）语义上等价于从未写过——旧的分片句柄不能把新缓冲标成完成，下一次读按 `io.EOF` 处理，anacrolix 会重下。
- **暂存对运维可见**。`GET /api/v1/stats` 增加 `staging` 组：`pieces`、`bytes`、`limit_bytes`、`dropped`、`dropped_bytes`。这是此前唯一没有出现在任何接口上的常驻内存。
- 漂移口径：`cache.capacity` 的文档注释说明它派生整套内存计划、进程大致稳定在它 1.5 倍左右，README 配置表与 `schema-documentation.json` 由生成器重新产出。

## 考虑过的替代方案

- **新增 `cache.memory_budget` 之类的第二个配置键**：被拒。配置系统是 schema 反射派生的，多一个键要同步环境变量、文档生成物、README 表与键表测试，而容量本来就是唯一需要运维决策的旋钮；两个旋钮还会互相矛盾（预算小于容量派生的计划时该听谁的）。
- **只调 `GOGC`（比如 20）**：被拒。它是个全局比例，不随容量缩放，而且把 GC 目标压低意味着一路多烧 CPU 换内存；`SetMemoryLimit` 是按字节的软上限，探针里把 1.75GiB 载荷的 RSS 从 3631MiB 压到 2523MiB，正好落在 1.2 倍载荷附近。
- **把暂存缓冲计入缓存容量**：被拒。在途分片需要整片空间并且不能被淘汰，挤进 LRU 账本只会让可驻留的已完成分片被在途分片挤掉，播放反而更容易断。
- **依赖 cgroup 限额或 OOM killer 兜底**：被拒。线上就是这么死的：容器被 SIGKILL，exit 137，客户端看到的是"无法播放"，而日志里没有任何应用层解释。
- **顺手去掉 `cache.Get` 的整片拷贝**：推迟。命中路径按 `Peek` 注释仍是整片复制（线上二进制每次命中要做 2–3 次 16MiB 的 memcpy），但改动要把接口从"返回值切片"改成"只读切片"或回调，属于另一个决定，不在本 ADR 里混着做。

## 影响

- 8GB 容量的部署，进程峰值预期从 14GiB 降到 8.6GiB 左右（1.28 × 6.52GiB 载荷），仍在宿主机能承受的范围；2GiB 默认配置约 2.6GiB。
- 暂存缓冲被淘汰的分片会被重下，tracker 上的下载量与上传量会略微增加；`staging.dropped` / `dropped_bytes` 是这条通道唯一的观测点。
- `SetMemoryLimit` 是软上限，不是硬保证：载荷加暂存本身超过上限时进程仍会上涨，所以计划不匹配只告警。宿主机可用内存变紧时，靠日志里的 `suggested_capacity_bytes` 决定把容量降到多少。
- 默认容量仍是 2GiB，本次不改默认值：改变默认值会改变所有部署的缓存行为，而这一轮要解决的是"容量看起来生效、进程却涨到两倍"。
- 新增两层回归面：`internal/memorybudget` 的派生/校验/建议容量单测，以及 `internal/piecestore` 的暂存预算淘汰、超大单片、提级与失败记账、无预算时不设限的单测；`internal/api` 的统计测试固化了 `staging` 的 JSON 形状。
