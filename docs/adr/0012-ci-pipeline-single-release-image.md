# 常规门禁收敛为四个作业，只有发布标签构建镜像

> **状态**：已实现。

## 背景

一次 pull request 会跑六个作业：`test`（build/vet/单测/竞态）、`lint`、`config-docs`、`docker-config`、`docker-smb`、`fuse`。2026-12-11 一次全绿 run 的作业耗时如下：

| 作业 | 耗时 |
| --- | --- |
| build, vet, unit and race tests | 7m37s |
| golangci-lint | 3m29s |
| real FUSE mount tests | 2m49s |
| Docker single-container SMB smoke | 3m04s |
| Docker configuration smoke | 2m06s |
| Configuration documentation is in sync | 16s |

合计约 19 分钟的运行时间，其中 `test`、`lint`、`fuse` 各自完整跑了一遍 `npm ci`、`npm run typecheck`、`npm run lint`、`npm test`、`npm run build`，因为 Go 包用 `//go:embed dist/*` 嵌入前端产物（`web/embed.go:9`），任何需要编译 Go 的作业都得先把 `web/dist` 建出来。

另有一条 `nightly.yml`：它在**每次 push 到 `main`** 时（不是定时）重跑同一套门禁，再构建并推送 `:nightly-<日期>-<短 SHA>-<run>-<attempt>` 与 `:nightly` 两个标签，耗时 25–35 分钟（2026-12-11 07:09Z 的 run 用 30 分钟）。它跑的门禁与 CI 完全重复，多出来的只有镜像，而 `main` 上的镜像没有消费者——部署用的是正式版本 tag。

## 决定

- **常规门禁收敛为四个作业**，按"需要的运行时能力"切分，而不是按检查类别：

  | 作业 | 内容 | 需要的能力 |
  | --- | --- | --- |
  | `quality` | 前端 typecheck / lint / vitest / build、`go build`、`go vet`、工作流契约测试、配置生成物逐字节校验、`golangci-lint` | 只要 Go 与 Node |
  | `test` | `go test ./...`、`go test -race ./...` | Go 与 `web/dist` |
  | `fuse` | `go test -race -run 'TestFuse\|TestSessionIncomplete' ./...`（`TF_FUSE_REQUIRED=1`） | `/dev/fuse` |
  | `docker` | `scripts/docker-config-smoke.sh`、`scripts/docker-smb-smoke.sh` | 容器运行时 |

  前三种能力没法塞进同一个作业，其余检查合并进同一作业，省掉重复的 checkout、`setup-go` 与前端构建。

- **只有 `v*.*.*` 标签构建镜像**。PR 与 `main` 的流水线不构建、不推送镜像；`nightly.yml`、`:nightly` 滚动标签，以及无人引用的 `scripts/nightly-build.sh` 一并删除。镜像的唯一来源是 `.github/workflows/release.yml`。
- **前端检查只跑一次**。`test` 与 `fuse` 只需要 `web/dist` 供嵌入，因此这两个作业只 `npm ci && npm run build`；typecheck、lint、vitest 留在 `quality`。
- **纯文档改动不跑四个门禁，但 workflow 照常触发**：`changes` 作业先判断本次改动是否只有 Markdown，四个门禁作业据此用 job 级 `if:` 自行跳过。workflow 上一律不用 `paths-ignore`（理由见「影响」第一条）。
- **`docker` 作业只构建一次镜像**：两个冒烟脚本在未设 `TF_SMOKE_IMAGE` 时各自 `docker build`，此前因此白跑两次同样的构建（约 210 秒）。现在作业先建一次并以 `TF_SMOKE_IMAGE` 传给两个脚本。
- **同一分支的新 push 取消旧 run**：`concurrency.group: ci-${{ github.ref }}`，`cancel-in-progress` 只对 pull request 为真——`main` 的 run 不取消，它是合并结果的记录。
- **流水线形状由测试守着**：`.github/tests/test_pipeline_contract.py` 断言只有 release workflow 能推送镜像、任何工作流都不得有 `schedule` 触发、`ci.yml` 的作业数不超过 4；同时守住镜像发布契约（单次多架构推送、只推版本 tag、每个构建都注入 `VERSION`、校验构建 `load` 而不 `push`、只接受 `v*.*.*`）。

## 考虑过的替代方案

- **保留 Nightly 作为 `main` 上的集成信号**：被拒。它跑的是同一套门禁，多出来的只有镜像；`main` 上的镜像没有消费者，正式部署用版本 tag。
- **把 `fuse` 与 `docker` 合并成第三个作业**：可行，串行约 8 分钟，仍在 `test` 的关键路径内，能凑成"三个步骤"。被拒是为了失败归因：只挂一个作业时，看不出是挂载路径还是容器路径坏了。
- **在作业内按改动文件跳步**：被拒。作业仍然要启动、checkout、装工具链，省下的只是几步，却要多维护一套条件判断。
- **用 `needs` 把 `web/dist` 作为产物传给 `test`/`fuse`**：被拒。传产物会把并行作业串成链，关键路径变成 `quality + test`，比现在每个作业各建一次（约 1.5 分钟）更长。
- **去掉 `go test ./...` 只留 `-race`**：推迟。两者跑同一组用例，`-race` 更严格，去掉非竞态那一遍能再省约 3 分钟；但那会改变 `AGENTS.md` 第四节声明的门禁集合，属于另一个决定，本次不动。
- **保留定时构建以便定期刷新基础镜像**：推迟。刷新基础镜像的正规做法是让依赖机器人提 PR（当前未配置），而不是用一条与 CI 重复的流水线；本次只删除重复，不引入新的依赖更新机制。

## 影响

- 一次 pull request 的作业从 6 个降到 4 个；`main` 上少一条 25–35 分钟的重复流水线，也不再产生滚动镜像。
- 检查名称从六个变成四个，2026-12-11 起这四个名字（`build, vet, lint, generated files`、`unit and race tests`、`real FUSE mount tests (required)`、`container smoke tests`）在 Protected ruleset（id `23522207`）上被配置为必需状态检查，开启 `strict_required_status_checks_policy`：PR 必须与 `main` 同步且四项全绿才能合并。改名会静默解除对应门禁，`test_the_gates_report_their_own_names` 守住了这层。
- **路径过滤必须留在 job 级，不能回到 workflow 级**：被 workflow 级 `paths-ignore` 跳过的 workflow 不产生任何检查记录，GitHub 会让对应的必需检查一直停在 Pending 并阻止合并；而 job 级 `if:` 跳过的作业报 Success。所以「纯文档不跑门禁」由 `changes` 检测作业 + 四个门禁的 `if:` 实现，`test_ci_runs_on_every_pull_request` 断言 workflow 触发器上不得出现 `paths`/`paths-ignore`。
- 门禁的依据是「改动里有没有非 `.md` 文件」，所以文档 PR 上四个必需检查是 Success 但没有真正执行——这是有意的：纯文档不可能改动构建、测试或镜像。反过来，检测作业自身失败时四个门禁会照常运行（`!cancelled()`），不会靠「检测不到」蒙一个绿灯。
- 原 `:nightly` 标签不再更新。2026-12-11 当天把 `ghcr.io/yakumioto/torrentfs-go` 里除 `v0.1.0` 以外的历史版本全部删除（含索引与平台清单共 147 个版本），包内只剩 `v0.1.0`；删除后复核 `docker manifest inspect` 仍返回含 `linux/amd64` 与 `linux/arm64` 的 index，digest 未变。
- 前端断言只在 `quality` 里出现：`test`/`fuse` 失败即为 Go 侧问题，归因更直接，但单个作业的失败信息面变窄了。
- 删除定时构建后，基础镜像与依赖不会自动刷新；要刷新就发一个新版本（打 tag 走 `release.yml`），或先补上依赖机器人。
