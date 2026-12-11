# AGENTS.md

给在本仓库工作的 AI Agent。产品行为、领域术语和架构决策以 README、GLOSSARY 和 ADR 为准；本文件只规定执行纪律、修改边界与交付判据。

## 一、外部 PR 处理

- 先读 PR 正文、关联 Issue、完整 diff 和 CI，再判断是否符合项目方向；不能只看作者描述或 CI 状态。
- Bug 修复必须复现原问题；保留作者的有效测试，并补充独立的反向或边界用例。无法复现时明确说明，不编造根因。
- 尊重贡献归属：优先由作者修改自己的 PR；使用他人代码或实质性贡献时保留原作者署名，必要时添加 `Co-authored-by`。
- 有问题就给出具体文件、问题、影响与修改建议，不擅自改贡献者分支。未经授权不合并、不关闭 PR。

## 二、可以做 / 不可以做

- 可以：阅读代码和 Issue、修改任务范围内的代码与文档、补充测试、运行本地验证。
- 不可以：擅自扩大需求、覆盖他人未提交的修改、重写共享分支历史、强推、提交凭据或真实私有种子信息。
- 未经用户授权，不推送、合并、发布、关闭 Issue/PR，或修改 CI 权限、仓库设置和运行中的部署。明确授权的 Skill 操作按其工作流执行，无需逐步重复确认。
- 不删除失败测试、不降低验收标准、不绕过门禁来换取通过；不把未执行、跳过或环境受限的检查写成通过。
- 测试使用临时目录、合成种子和受控 peer/tracker；实验仅限自有或明确授权的测试环境，不对第三方 tracker 发送实验数据。

## 三、改动边界

| 范围 | 约束 |
| --- | --- |
| `internal/session/`、`cache/`、`piecestore/`、`memorybudget/` | 修改读取、并发、缓存或生命周期必须验证取消、资源释放及并发边界；不得引入无界 goroutine、队列或缓存。 |
| `internal/vfs/`、`filesystem/`、`smb/`、`stream/` | 共享语义在共享层修复；不得在协议适配层复制业务逻辑。挂载树保持只读，SMB 不引入 FUSE 依赖。 |
| `internal/config*` | 配置 schema 为唯一来源；不得另建配置定义或持久化入口。修改 schema 后同步生成物与测试。 |
| `internal/api/`、`web/` | API 与前端契约同步；复用现有组件、交互和错误处理。用户可见行为改变时补交互测试，有条件时提供实际页面截图。 |
| `third_party/`、`go.mod`、`go.sum` | 修改依赖或 fork 必须说明原因、影响及必要的回归测试；不顺带升级无关依赖。 |
| `Dockerfile`、部署模板、CI | 保留非 root、最小权限与真实集成测试；不得为解决权限或构建问题默认启用特权容器。 |

不改变既有 ADR 决策，除非任务明确要求重新决策；有冲突先说明。行为变更应同步相关文档，不做无关重构。

## 四、开发与验收

Go 与 Node 版本以 `go.mod` 和 `web/.nvmrc` 为准。干净工作区先构建嵌入的前端资源。

```sh
# 前端及嵌入资源
npm ci --prefix web
npm run typecheck --prefix web
npm run lint --prefix web
npm test --prefix web -- --run
npm run build --prefix web

# Go 质量门禁
go build ./...
go vet ./...
go test ./...
go test -race ./...
golangci-lint run ./...

# 配置生成物
./scripts/config-docs-check.sh
```

- Bug 修复先复现并增加回归测试；开发过程中先跑相关包，交付前执行与改动相关的门禁。仅文档修改不必运行全套测试。
- 涉及部署、认证或 SMB 时，按影响执行 `./scripts/docker-config-smoke.sh`、`./scripts/docker-smb-smoke.sh`。
- 涉及 FUSE 时，真实挂载环境执行 `TF_FUSE_REQUIRED=1 go test -race -run 'TestFuse|TestSessionIncomplete' ./...`；没有 `/dev/fuse` 时标记未验，不以 mock 替代真实挂载验收。
- CI 的实际命令与必需检查以 `.github/workflows/ci.yml`、`.github/actions/go-quality/action.yml` 为准。CI 是四个门禁作业加一个检测作业：`changes`（判断本次改动是否只有 Markdown，结果门控其他四个）、`quality`（前端检查、`go build`、`go vet`、`golangci-lint`、配置生成物校验、流水线契约测试）、`test`（单测与竞态）、`fuse`（真实挂载）、`docker`（配置与 SMB 冒烟），四个门禁与上面的本地门禁一一对应。本地通过不等于远端 CI 通过。

## 五、API 与 JSON 契约

- 不擅自删除或重命名 API 路径、JSON 字段、状态枚举及稳定错误码，不改变其类型、单位、缺省值或含义；不兼容变更需明确决策及迁移说明。
- 修改 API 时同步 Go 响应类型、Web 客户端类型与测试；测试断言实际 HTTP 状态、字段值及结构，不仅检查响应非空。
- 配置的文件值、生效值、来源及重启生效语义不可混淆；保留稀疏 patch、冲突检测、只读原因和凭据脱敏契约。
- 管理接口、日志、错误响应和测试产物不得泄漏密码、Bearer token、tracker passkey 或 STRM 签名凭据；不为调试放宽认证与路径校验。

## 六、故障排查

| 症状 | 首先验证 |
| --- | --- |
| 修改配置后未生效 | `config print --format json --sources`、环境变量覆盖、是否需要重启、实际配置路径。 |
| 配置页面不可写 | 是否加载配置文件、文件及父目录权限、容器 UID/GID、挂载是否只读。 |
| 播放卡顿、seek 超时 | 读取路径、peer 可用性、前瞻读取预算、context 取消与缓存状态；不要先盲目调大超时。 |
| 缓存未满但 OOM | cgroup 限额、内存计划、staging 占用、Go heap/RSS，而非仅看缓存载荷。 |
| SMB/FUSE 无法读取 | 区分协议适配问题与 Session 读取问题；确认输出后端、认证及真实挂载条件。 |
| UI 或修复未出现在部署中 | 确认实际运行版本、镜像 digest、嵌入的 Web 资源及正式发布状态。 |

先收集证据，再改代码。环境问题不得通过关闭安全校验、清空持久化数据或重启生产服务来掩盖。

## 七、发布流程

- `main` 是唯一长期维护的分支，正式版本统一从 `main` 发布，不创建 `develop` 或 release 分支。
- 起始版本 `v0.1.0` 已于 2026-12-11 发布；此后收到发布指令时，根据最近的正式版本及本次变更确定下一个 SemVer 版本：修复递增 patch，向后兼容的新功能递增 minor，不兼容变更递增 major。用户指定版本时以指定版本为准。
- 发布前确认目标 commit 已进入 `main`、相关文档已同步、必需的 CI 检查全部通过。未提交的本地改动不得进入发布产物。
- 自动创建并推送 `vX.Y.Z` 格式的 Git tag，随后基于同一 tag 创建 GitHub Release。不得重复使用、移动或覆盖已发布的 tag。
- Release 标题使用版本号，正文根据上一个正式版本至本次 tag 的实际变更生成，说明新增功能、修复、破坏性变更及必要的升级说明；不编造变更，不复制未经整理的 commit 日志。首个版本 `v0.1.0` 没有上一个正式版本，正文按 `main` 的完整历史归纳。
- 正式镜像由 `.github/workflows/release.yml` 在标签推送时自动构建：先跑与 CI 相同的门禁，再分架构启动校验（`--version` 必须等于标签、OCI label 指向该 commit）并跑配置与 SMB 冒烟，全部通过后才登录 GHCR 推送 `ghcr.io/yakumioto/torrentfs-go:vX.Y.Z`，最后复核 manifest 含 `linux/amd64` 与 `linux/arm64`。不要用本地 `docker build` 推同一 tag 覆盖它。
- 发布后回填 Release 正文里的 manifest digest，并核对远端 tag、Release 与该 digest 指向同一 commit。
- 只有 `vX.Y.Z` 标签构建并推送镜像；pull request 与 `main` 的流水线不构建镜像，也没有定时构建。不要为了"定期刷新基础镜像"重新引入滚动标签或定时构建，刷新走下一次发布。
- 发布指令即授权执行本次打 tag、创建 Release 和对应发布流程，无需逐步确认。发布完成以远端 tag、GitHub Release 及应交付的镜像实际可用为准；任一步失败必须报告，不得宣称发布成功。

### 发布说明格式

Release 正文用中英双语、同一套小节结构，格式取自 `deepseek-ai/deepseek-harness` 的 release note：

1. 首行固定两个语言锚点：`[中文](#cn-vX.Y.Z) | [English](#en-vX.Y.Z)`。
2. 可选「交付物」小节，只列镜像 tag、manifest digest、源码 tag 与 commit、关键文档链接。
3. 中文段以 `<h3 id="cn-vX.Y.Z">新增功能</h3>` 开头，其后按需排 `### 体验优化`、`### 问题修复`、`### 其他变更`；没有内容的小节整节省略。
4. 英文段以 `<h3 id="en-vX.Y.Z">New Features</h3>` 开头，对应 `### Improvements`、`### Bug Fixes`、`### Chores`，与中文段条目一一对应。
5. 每条一句话、动词开头，写用户可感知的行为、边界与影响；不贴 commit 标题，不按时间罗列。
6. 有具体外部贡献者时在条目末尾标 `@user`（英文段 `by @user`）；单人维护的仓库在小节首行统一说明，不逐条重复。
7. 结尾固定一行 `Full Changelog: <compare 链接>`；首个版本没有上一 tag 时用 `https://github.com/yakumioto/torrentfs-go/commits/vX.Y.Z`。

## 八、当前基线

最近核验：2026-12-11。本文件不记录自身所在 commit 的 SHA：那个哈希会被本文件自己的提交立刻作废。接手任务时用 `git rev-parse origin/main` 核对实际 HEAD，再比对下面各项。

- 远端仓库：`origin` = `git@github.com:yakumioto/torrentfs-go.git`，默认分支 `main`，远端只有 `main` 一个分支（合并后自动删除 head 分支）。
- 合并方式：`main` 受 Protected ruleset（id `23522207`）保护，必须通过 PR 合并，只允许 squash 与 rebase，要求线性历史；直接 push 被拒绝（GH013）。该 ruleset 不要求审批数，但**自 2026-12-11 起配置了四项必需状态检查并启用 strict**：`build, vet, lint, generated files`、`unit and race tests`、`real FUSE mount tests (required)`、`container smoke tests`。这四项就是 `ci.yml` 四个作业的 `name:`，改作业名等于静默解除门禁，必须同一次改动里更新 ruleset。
- 纯文档改动：`ci.yml` 的触发器不带路径过滤，改由 `changes` 作业判断是否只有 Markdown，四个门禁用 job 级 `if:` 自行跳过（被 `if:` 跳过的作业报 Success，所以必需检查不会卡住）。因此纯文档 PR 会看到四个检查「Skipped 但 Success」。不要把过滤挪回 workflow 级：被路径过滤跳过的 workflow 不产生检查记录，必需检查会永远停在 Pending，文档 PR 就再也合不进去。
- 版本与发布：首个正式版本 `v0.1.0` 已于 2026-12-11 发布（tag 指向 `4a06d7c`，Release 为 latest 且非 pre-release）；历史遗留的 `nightly-20260916-6a5bfa0-35141298317` tag 与其 Pre-release 已于同日删除。
- 镜像：`ghcr.io/yakumioto/torrentfs-go`，正式 tag 为 `v0.1.0`（manifest digest `sha256:2712220ba27b14f909bc33e63e2b9fa32e2a91a23c9856bc3ece108d5b38e14a`）。2026-12-11 起只有发布标签构建镜像，Nightly 流水线与 `:nightly` 滚动标签已移除；同日把这个包里的历史 nightly 版本全部删除，现在只剩 `v0.1.0` 的索引与它的两个平台清单。
- STRM 视图的删除竞态：`TestFuseStrmRecoversAfterURLRaceDeletesAndReaddsSameHash` 曾长期偶发 `retain old torrent directory: ... no such file or directory`。根因是用例在签名回调里同步删除，删除抢在子项 lookup 之前完成，目录真的不存在（`deleting` 的 torrent 立刻不可签名），属用例构造问题；生产语义（删除后子项报 ENOENT）是正确的。2026-12-11 改为句柄持有之后显式触发删除，并断言「陈旧零尺寸快照不得被当成成功返回的空文件」。再遇到该用例失败，先看是不是又把删除放回了签名回调。
- 分片下载的终态竞态：2026-12-11 前后，`internal/session` 的分片下载测试在 CI 与 Nightly 上持续偶发失败，表现为「session 关闭被记成 `completed`」「终态已可见但终态日志还没写」「过期后仍按读取状态计算连接宽限」。根因同一类：终态发布早于后台 goroutine 收敛。修复方式是让完成断言同时看 `taskCtx.Err()`、把日志与读活动的时间戳放在终态发布的可观测序列里、并让测试等待后台收敛再推进假时钟，回归用例见 `TestPieceDownloadSessionCloseMarksRecordCancelled`、`TestPieceDownloadLogsStartAndFinish`、`TestPieceDownloadExpiresWhenTimeoutElapsesWithNoPeer`。再遇到同族失败，先查终态与后台 goroutine 的收敛顺序，不要直接判偶发并重跑。
- 未独立验证：本地全套 `go test ./...`/`go test -race ./...`（只在 CI 上与本次改动相关包上跑过）、真实播放器长时播放、NAS 部署。

这只是最近一次观察，不代表后续 commit。接手任务时核对实际 HEAD 与检查结果；状态变化后按需更新。交付时列明改动、已执行检查及结果、未验项和阻塞，不记录未经验证的结论。

## 九、Issue / PR 回复边界

- 只回复当前 Issue/PR 自身的复现、根因、修复、验证、影响版本或需要补充的信息。
- 区分已实现、已合并、已发布、已部署；不能承诺未确认的版本或时间。
- 不披露维护者本机环境、其他任务、内部讨论或凭据，不代替维护者做产品决定。
- 发评论前核对仓库、编号和当前状态；关闭前说明原因及验证证据。不得以关闭 Issue 代替完成验收。

## Agent skills

### CI/CD

流水线的作业切分、实测耗时、缓存与必需检查的坑见 `docs/agents/ci-cd.md`。

### Issue tracker

Issues and specs live as GitHub issues in `yakumioto/torrentfs-go`, managed with the `gh` CLI. See `docs/agents/issue-tracker.md`.

### Triage labels

Five canonical triage labels using the default names (`needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`). See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: root `GLOSSARY.md` plus `docs/adr/`. See `docs/agents/domain.md`.
