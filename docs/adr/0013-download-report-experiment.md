# 下载上报实验：按比例降低 announce 里的累计下载量

## 背景

需求是「增加下载上报实验功能」，给出的例子是「实际下载 3Gi 实际上报 1Gi」。仓库已有两套同形态的实验：`[experiments.upload]` 改写上报的上传量，`[experiments.seeding]` 按逐种子声明把 `left` 报成 0。下载上报实验承接相同的「常驻、默认 baseline」形态，用来自测 tracker 能否把上报的下载量与真实传输对不上识别出来。

关键前提与上传实验相同：改写只面向运维自己运行的 tracker，指向第三方 tracker 就是在向它虚报统计。

## 决定

- 新增 `[experiments.download]`：`mode = "baseline" | "underreport"`（默认 `baseline`）、`ratio`（大于 0 且不超过 1），两者都标记 `hotapply`。与 upload / seeding 实验一样没有开关字段，未配置即对照组。
- **改写是真实累计计数的无状态映射**：`reported = round(realDownloaded × ratio)`，只作用于 HTTP(S) announce 的 `downloaded` 参数。不做增量累加，因此上报值在进程内单调、跨重启一致，也不需要持久化实验进度。
- **不做模式推断**：`baseline` 下设置 `ratio` 会报错并提示改成 `underreport`；`underreport` 下缺 `ratio` 报错。这样一份本来想低报的配置不会悄悄停在对照组。
- 不改写 `uploaded` 与 `left`：上传已有独立实验，`left` 由做种声明实验负责；只改一个参数，归因最干净。
- 读取面 `GET /api/v1/experiments/download`（只读，给出设置与每个已 announce 种子的真实下载量、上次上报时真实下载量、上报下载量、上次 announce 时间）；写入面沿用 ADR-0005 的结论：实验的设置不单独开写接口，只通过配置页（`PUT /api/v1/config`）热应用。
- 可观测性：announce 日志每条记录新增 `download_mode`、`reported_downloaded`，模式或比例切换时写一条 `download_settings` 记录；`underreport` 启动时打一条与 upload 实验同级的告警。

## 考虑过的替代方案

- **只做观测（记录真实下载量）**：需求里「实际上报 1Gi」的部分无法满足，没有实验臂就没有可测量的异常。
- **对所有种子批量按倍率放大（像 `amplify` 那样）**：需求明确要的是「少报」，与上传实验的放大方向相反；先做低报这一臂，保持两键配置。
- **连 `uploaded` 或 `left` 一起改**：多余改写只会混淆归因，且会与已有实验互相覆盖同一个参数。
- **在 session 构造里直接读 `cfg.Experiments.Download`**：会与 `WithExperiment` 的注入口范式分叉，也无法在测试里构造 underreport 模式的会话；因此按 upload 实验形态改为 `session.WithDownloadExperiment` 选项，由 `cmd/torrentfs` 映射后传入。

## 影响

- 新配置项自动进入 schema 生成物（示例 TOML、镜像配置、README 速查、内嵌 schema 文档）与 `config print`；README 的手写热应用清单从 18 项增加到 20 项，由 Go 测试逐项比对。
- 只有 HTTP(S) announce 会被改写；UDP-only 种子的实验只被记录、不会到达 tracker。
- 真实的客户端语义被有意破坏：tracker 看到的 `downloaded` 低于实际接收量，ground truth 只存在于实验状态接口与 announce 日志中。
- 越界风险由人承担：把 `underreport` 指向第三方 tracker 就是在向它虚报统计。代码只能给出类型注释与启动告警。
