# CI/CD 现状与收敛方案

面向后续 Agent 的研究笔记：一次 CI/CD 简化为什么这么改、证据在哪、哪些看起来能省时间但其实会削弱门禁、还有哪些取舍需要人拍板。

- 决策结果见 `docs/adr/0012-ci-pipeline-single-release-image.md`（本文件不重复决定，只保留证据、推理与接手须知）。
- 核验时间：2026-12-11。改造在 PR #130（提交 `7955e26`）里落地。所以第一节「现状盘点」描述的是**改造前**的形态，第二节起是改造后的形态。
- 耗时数据全部来自本仓库真实的 GitHub Actions run（`gh run view` 的步骤时间戳）；只有标了「预估」的才是按步骤实测相加推算的。
- 本文件的所有判断都尽量落到一手来源（docs.github.com / go.dev / actions 仓库 / docker 文档 / golangci-lint 官方文档），链接随判断给出。

## 零、接手速查

先记住这八条，再决定要不要读完全文。

1. **四个门禁作业 + 一个检测作业**：`quality`（Go+Node 的静态检查）、`test`（Go 单测与竞态）、`fuse`（真实挂载）、`docker`（容器冒烟）按「需要的运行时能力」切，四者只依赖 `changes` 检测作业，彼此并行；`changes` 判断本次改动是否只有 Markdown。
2. **每个作业都必须先建 `web/dist`**：Go 包用 `//go:embed` 嵌入前端产物（`web/embed.go:9`），任何要编译 Go 的作业都绕不开 `npm ci && npm run build`。这就是「作业数不能无限拆」的物理原因，也是每个作业约 50s 前端固定成本的来源。
3. **`release.yml` 是唯一构建并推送镜像的地方**，由 `vX.Y.Z` 标签触发。PR 与 `main` 的流水线不构建、不推送镜像。
4. **nightly 已删除**：`nightly.yml`、`:nightly` 滚动标签、`scripts/nightly-build.sh` 一并移除；同一天把 GHCR 包里的历史 nightly 版本全部删除，现在只有 `v0.1.0`。
5. **必需检查已启用，且路径过滤只能在 job 级**：ruleset `23522207` 把四个作业名配成必需检查并开了 strict。被 workflow 级 `paths-ignore` 跳过的 workflow 不产生检查记录，必需检查会永远 Pending；job 级 `if:` 跳过的作业则报 Success。所以纯文档 PR 由 `changes` + `if:` 跳过四个门禁（详见第三节问题 7），`test_ci_runs_on_every_pull_request` 守住这条。
6. **冒烟脚本用 `TF_SMOKE_IMAGE` 复用同一次镜像构建**：`docker` 作业先 `docker build` 一次打上 `torrentfs-ci-smoke:<sha>`，两个脚本都通过这个环境变量指向它；不设时脚本才会各自构建（本地单跑脚本就是这种情况）。
7. **action 固定到 commit SHA，不要随手升级**：`actions/checkout@11d5960a…`(#v4)、`actions/setup-node@49933ea5…`(#v4)、`actions/setup-go@40f1582b…`(#v5) 都是完整 SHA + 版本注释。升级一个 action 会改变门禁行为与供应链来源，应当是一个单独的决定，并核对它的 changelog；混在功能 PR 里升级等于让评审同时面对业务改动与门禁实现改动。
8. **去掉非竞态的 `go test ./...` 是另一个决定**，不是笔误也不是遗漏：它改变的是 `AGENTS.md` 第四节声明的门禁集合（第五节未决 2 与「不建议做」表有完整理由）。

---

## 一、现状盘点（改造前）

### 1.1 三个 workflow

| 文件 | 触发 | 作业数 | 是否构建/推送镜像 | 说明 |
| --- | --- | --- | --- | --- |
| `.github/workflows/ci.yml` | `push[main]`、`pull_request[main]` | 6 | 否（但两个 smoke 作业各自 `docker build` 一次） | `test`(build/vet/unit/race)、`lint`、`config-docs`、`docker-config`、`docker-smb`、`fuse` |
| `.github/workflows/nightly.yml` | **`push[main]`**、`workflow_dispatch` | 5 | 是，推 `nightly-<日期>-<sha>-<run>` 与 `nightly` | 跑的门禁与 `ci.yml` 完全重复，多出来的只有镜像。2026-11 的 commit `ca5abaf`（"避免无提交时每日重建 Nightly 镜像" #62）把原来的 `schedule: cron "17 16 * * *"` 换成了 `push[main]` |
| `.github/workflows/release.yml` | `push` tags `v*.*.*` | 6 | 是，推 `ghcr.io/yakumioto/torrentfs-go:vX.Y.Z` | guard → quality/test/fuse → image（双架构 validation 构建 + smoke + 多平台推送 + manifest 复核） |

关键事实：**「每日构建」其实早已不是每日**。`ca5abaf` 之后，Nightly 在每次 push 到 `main` 时都跑一遍完整门禁再构建镜像，等于把一次合并的 CI 成本翻了一倍。用户说的「移除每日构建」，落到代码上就是删掉这条与 CI 重复的 `push[main]` 流水线（以及随之无人消费的 `:nightly` 滚动标签）。

### 1.2 真实耗时（`gh run list` / `gh run view`）

最近 16 次 `ci.yml` run：**作业分钟中位数 20.7 分钟（1240s 作业秒合计），墙钟中位数 8.6 分钟（517s）**。

> 与 ADR-0012 记录的同一类数字对照：它引用的一次全绿 run 作业耗时是 `build, vet, unit and race tests` 7m37s、`golangci-lint` 3m29s、`real FUSE mount tests` 2m49s、`Docker single-container SMB smoke` 3m04s、`Docker configuration smoke` 2m06s、`Configuration documentation is in sync` 16s，合计约 19 分钟。本节的表与之同量级，差值（相差 5–15s 的那几项）来自作业总时长含 runner 领取与清理，而本表按步骤时间戳累计。引用时可以只用 ADR 那张表。

单次作业耗时（秒）：

| run | 触发 | test | lint | fuse | docker-smb | docker-config | config-docs |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 48748938624 | PR #129 | 457 | 209 | 169 | 179 | 113 | 17 |
| 48744389029 | push main | 437 | 200 | 187 | 187 | 128 | 14 |
| 48743028494 | PR | 522 | 222 | 192 | 168 | 104 | 16 |
| 48742623376 | PR | 530 | 217 | 219 | 186 | 106 | 16 |
| 48734036618 | push main | 516 | 139 | 196 | 190 | 140 | 12 |
| 48732731695 | PR | 538 | 152 | 219 | 137 | 153 | 17 |
| **中位 / 最大** | | **508 / 564** | **213 / 252** | **219 / 268** | **176 / 190** | **132 / 153** | **16 / 28** |

另外两条流水线：

| run | 流水线 | 作业耗时 | 整体墙钟 |
| --- | --- | --- | --- |
| 48744420779 | Release（v0.1.0） | guard 4s、lint 179s、fuse 155s、test 522s、**image 1082s** | 27 min |
| 48744389031 | Nightly（push main） | guard 3s、lint 183s、fuse 218s、test 528s、**image 936s** | 24m35s |

即：**每次合并到 `main` 现在要烧约 20.7（CI）+ 31.1（Nightly，3 + 183 + 528 + 218 + 936 = 1868s）≈ 52 作业分钟**，其中 15.6 分钟纯粹用于构建一个没人消费的滚动镜像。100 次 run 窗口（2026-10-18 → 2026-12-11）内：CI 69 次（56 成功 / 12 失败）、Nightly 30 次（27 成功 / 3 失败）、Release 1 次。

### 1.3 步骤级拆解（run 48748938624，全绿）

`test` 作业 457s：

| 步骤 | 耗时 | 备注 |
| --- | --- | --- |
| checkout | 1s | |
| setup-node + npm 缓存恢复 | 5s | key `node-cache-Linux-x64-npm-9df8401b…` |
| `npm ci --prefix web` | 7s | "added 283 packages … in 6s" |
| typecheck + lint | ~5s | |
| `vitest` | 21s | |
| `vite build` | 14s | 产出 `web/dist` 供 `//go:embed` |
| setup-go + 缓存恢复 | 7s | key `setup-go-Linux-x64-ubuntu26-go-1.27.0-792fc31b…` |
| 工作流契约测试（venv + PyYAML） | 12s | |
| `go build ./...` | **59s** | 冷编译 |
| `go vet ./...` | 9s | |
| `go test ./...` | **113s** | `internal/session` 独占 97.7s |
| `go test -race ./...` | **198s** | `internal/session` 109.2s |

`fuse` 作业 169s：checkout→`vite build` 与上面完全重复（约 50s），`apt-get install fuse3` 5s，而真正跑测试的 `go test -race -run 'TestFuse|TestSessionIncomplete' ./...` 用了 102s——其中 `internal/session` 实测 **21.6s**，其余包 "no tests to run"，剩下全是约 70 个模块下载 + 冷编译。

`docker-config` 作业 113s：`docker build` **97s**（BuildKit 步骤 #22 37.9s、#28 28.1s、#23 16.1s、#16 14.6s），跑检查只花 12s。
`docker-smb` 作业 179s：应用镜像 **113s**、客户端镜像 13s、真实检查 47s。
`config-docs` 作业 17s：setup-go 10s + 脚本 2s。

三条结论：

1. **墙钟由 `test` 决定**（508s，其余作业 ≤268s）。再多拆作业不会缩短墙钟，只会增加账单。
2. **每个作业的固定成本约 2 分钟**：checkout + `npm ci` + `vite build` + `setup-go` + 冷编译（前端被 `//go:embed` 依赖，任何要编译 Go 的作业都得先建 `web/dist`）。6 个作业 ≈ 10 分钟纯重复。
3. **两个 docker 作业各自从零重建同一个镜像**（97s + 113s ≈ 210s），没有 BuildKit 缓存导出。两个脚本都支持 `TF_SMOKE_IMAGE`，本可以一次构建、两处复用。

---

## 二、目标流水线（3–4 作业，只有 tag 出镜像）

### 2.1 作业图

```
  push[main] / pull_request[main]
        │
        ▼
  ┌── ci.yml ────────────────────────────────────────────────┐
  │  quality        test          fuse           docker      │   ← 四个作业并行，无 needs
  │  Go + Node      Go + dist     /dev/fuse      容器运行时    │
  └──────────────────────────────────────────────────────────┘

  push tags v*.*.*
        │
        ▼
  ┌── release.yml ────────────────────────────────────────────────────────┐
  │  guard ──┬── quality ──┐                                               │
  │          ├── test ─────┼──► image（双架构 validation → 两种 smoke       │
  │          └── fuse ─────┘      → 多平台推送 → manifest 复核）             │
  └───────────────────────────────────────────────────────────────────────┘
```

- 四个检查名（= job 的 `name:`，也是将来配 required checks 时要填的字符串）：
  `build, vet, lint, generated files`、`unit and race tests`、`real FUSE mount tests (required)`、`container smoke tests`。
- 切分依据是**需要的运行时能力**，不是检查类别：

| 作业 | 内容 | 需要的能力 | 依赖关系 |
| --- | --- | --- | --- |
| `quality` | 前端 typecheck / lint / vitest / build、`go build`、`go vet`、工作流契约测试、`scripts/config-docs-check.sh`、`golangci-lint` | Go + Node | 无 |
| `test` | `go test ./...`、`go test -race ./...` | Go + `web/dist` | 无 |
| `fuse` | `TF_FUSE_REQUIRED=1 go test -race -run 'TestFuse\|TestSessionIncomplete' ./...` | `/dev/fuse` | 无 |
| `docker` | 先 `docker build` 一次打 `torrentfs-ci-smoke:<sha>`，再用 `TF_SMOKE_IMAGE` 跑 `scripts/docker-config-smoke.sh` 与 `scripts/docker-smb-smoke.sh` | 容器运行时 | 无 |

四个作业彼此无 `needs`，完全并行——这样任何一块红了只影响自己，归因直接。

### 2.2 预期耗时（按上面步骤实测相加，非实测）

| 作业 | 改造前 | 预估改造后 | 依据 |
| --- | --- | --- | --- |
| `quality` | test 的静态部分 + lint 213s（各自重复前端） | ~306s | 前端 52s + setup-go 7s + 契约 12s + build 59s + vet 9s + config-docs 17s + lint 约 150s |
| `test` | 508s | ~345s | 只建 `dist`（约 27s）+ setup-go 7s + 113s + 198s |
| `fuse` | 219s | ~141s | 只建 `dist` + apt 5s + 102s |
| `docker` | 132 + 176 = 308s（两个作业各构建一次镜像，97s + 113s） | ~195s | 一次构建约 113s + 配置检查 12s + 客户端镜像 13s + SMB 检查 47s |

作业分钟 20.7 → 约 16.5（−20%），**墙钟 8.6 min → 约 5.8 min（−33%）**，而每次合并到 `main` 的总成本 52 → 约 16.5 作业分钟（−68%）。真正的大头是删掉 Nightly，不是合并作业；合并作业主要买的是墙钟和失败归因，不是账单。

### 2.3 YAML 骨架（可直接落地；`.github/workflows/` 下的实际文件才是唯一权威）

```yaml
name: CI

on:
  push:
    branches: [main]
  pull_request:
    branches: [main]

# 不要在触发器上写 paths-ignore：被路径过滤跳过的 workflow 不产生检查记录，
# 而四个作业名是必需检查，纯文档 PR 会永久 Pending。跳过放在 job 级 if: 上。

permissions:
  contents: read                      # 常规门禁不需要任何写权限

concurrency:
  group: ci-${{ github.ref }}
  cancel-in-progress: ${{ github.event_name == 'pull_request' }}   # main 的 run 是合并记录，不取消

jobs:
  quality:
    name: build, vet, lint, generated files
    runs-on: ubuntu-latest
    timeout-minutes: 30
    steps:
      - uses: actions/checkout@v4
        with: {persist-credentials: false}
      - uses: ./.github/actions/go-quality
        with: {mode: quality}

  test:
    name: unit and race tests
    runs-on: ubuntu-latest
    timeout-minutes: 30
    steps:
      - uses: actions/checkout@v4
        with: {persist-credentials: false}
      - uses: ./.github/actions/go-quality
        with: {mode: test}

  fuse:
    name: real FUSE mount tests (required)
    runs-on: ubuntu-latest
    timeout-minutes: 30
    env: {TF_FUSE_REQUIRED: "1"}       # 没有 /dev/fuse 时必须失败，不能静默 skip
    steps:
      - uses: actions/checkout@v4
        with: {persist-credentials: false}
      - uses: ./.github/actions/go-quality
        with: {mode: fuse}

  docker:
    name: container smoke tests
    runs-on: ubuntu-latest
    timeout-minutes: 45
    steps:
      - uses: actions/checkout@v4
        with: {persist-credentials: false}
      - name: Build the smoke image once
        run: |
          set -euo pipefail
          docker build \
            --build-arg "VERSION=$(git describe --tags --always --dirty 2>/dev/null || printf 'dev')" \
            --tag "torrentfs-ci-smoke:${{ github.sha }}" .
      - name: Run Docker configuration smoke
        env: {TF_SMOKE_IMAGE: "torrentfs-ci-smoke:${{ github.sha }}"}
        run: ./scripts/docker-config-smoke.sh
      - name: Run single-container SMB smoke
        env: {TF_SMOKE_IMAGE: "torrentfs-ci-smoke:${{ github.sha }}"}
        run: ./scripts/docker-smb-smoke.sh
```

镜像只在发布时出现，`release.yml` 的头两段是全部「门控」逻辑：

```yaml
name: Release
on:
  push:
    tags: ['v*.*.*']      # PR / main 上的 workflow 文件里根本没有构建镜像的 job
permissions: {}           # 默认零权限，写权限逐个 job 显式收
concurrency:
  group: torrentfs-release-${{ github.ref_name }}
  cancel-in-progress: false

jobs:
  guard: {if: "${{ github.repository == 'yakumioto/torrentfs-go' }}", ...}   # 再校验 SemVer 形状与 commit
  quality/test/fuse: {needs: guard, ...}                                     # 与 ci.yml 同一套门禁
  image:
    needs: [guard, quality, test, fuse]
    if: needs.guard.result == 'success' && needs.quality.result == 'success'
        && needs.test.result == 'success' && needs.fuse.result == 'success'
    permissions: {contents: read, packages: write}
    timeout-minutes: 90
```

（上面 release 段是缩略示意：`:` 后带 `...` 的行代表该 job 的既有步骤，字段级细节以 `.github/workflows/release.yml` 为准。`ci.yml` 那段与现行文件等价，唯一差异是 `actions/*` 在这里写成 `@v4`/`@v5` 便于阅读——**仓库里的实际文件一律固定到完整 commit SHA**，见第零节第 7 条，改文件时不要照着这段骨架把 SHA 退化成版本号。）

`ci.yml` 的作业数、`nightly.yml` 的消失、「只有 release 能推镜像」由 `.github/tests/test_pipeline_contract.py` 断言（`test_the_pull_request_gate_stays_small`、`test_no_workflow_runs_on_a_schedule`、`test_only_the_release_workflow_publishes_images`），改坏了会直接在 `quality` 里红。

---

## 三、七个问题

### 问题 1：3–4 个作业怎么切最合理

**结论**：按「需要的运行时能力」切（Go+Node / Go+dist / `/dev/fuse` / 容器运行时），而不是按检查类别切。前端检查、`go build`、`go vet`、契约测试、生成物校验、`golangci-lint` 全部塞进同一个 `quality` 作业的同一串 step；只有设备/权限需求不同的才独立成 job。

**证据**

- 拆 job 的唯一收益是并行，而并行的价值取决于关键路径。本仓库实测关键路径由 `test`（508s）单独占满，其余 5 个作业全部更短，因此**把它们拆开不会让 PR 早一分钟变绿**。
- 每个作业的固定成本（checkout + `npm ci` + `vite build` + `setup-go` + 冷编译）约 2 分钟，6 个作业 ≈ 10 分钟纯重复；`fuse` 作业 219s 里真实测试只有 21.6s，其余都是固定成本。
- 计费按作业实际运行分钟累计，**并行的部分照付**：「If you run a workflow on a standard Linux runner and it takes 10 minutes to complete, $0.06 USD is deducted (10 × $0.006 USD)」——[GitHub Actions 计费](https://docs.github.com/en/billing/concepts/product-billing/github-actions)。所以并行度不换算成墙钟，只换算成账单。
- 作业之间默认没有依赖，任一失败不影响其他作业继续跑；只有 `needs` 才会把失败/跳过传播下去：「If a job fails or is skipped, all jobs that need it are skipped unless the jobs use a conditional expression that causes the job to continue」——[workflow syntax](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax)。

**本项目落地**：`quality` / `test` / `fuse` / `docker` 四块，彼此无 `needs`。曾经考虑把 `fuse` 与 `docker` 合成一块（能凑成「三步」、串行约 8 分钟仍在关键路径内），被否，理由是失败归因：只挂一个作业时看不出是挂载路径坏了还是容器路径坏了（记录在 ADR-0012）。

### 问题 2：「PR/main 不构建镜像」怎么表达最稳

**结论**：用**独立的 release workflow + tag 触发**，不要在同一条 workflow 里对镜像 job 加 `if: startsWith(github.ref, 'refs/tags/v')`。

**三种做法对比**

| 做法 | required checks 表现 | 权限面 | 检查名噪音 | 适用判断 |
| --- | --- | --- | --- | --- |
| 单 workflow + job 级 `if:` 门控镜像 job | 被 `if` 跳过的 job「The job reports "Success"」，对 required 友好 | 整条 workflow 共享一份 `permissions`，PR 上也会带着 `packages: write` 的能力声明 | PR 上多一个永远 skipped 的 job | 能跑，但权限面过大 |
| **独立 release workflow（tags 触发）** | PR 上这个 workflow 根本不出现，也就没有检查名 | 可以 `permissions: {}` 起步、只在 Image job 上给 `packages: write` | 干净 | ✅ 本项目选择 |
| `workflow_call` 复用同一份门禁 | 检查名变成「调用方 / 被调用 job」形式，改名时容易对不上 ruleset | 由调用方声明 | 需要维护两层 ref 关系 | 门禁确实要复用、且希望一处修改生效时才值得 |

**关键差别（一手来源）**：GitHub 的 required status checks 排查文档有一张「Handling skipped but required checks」表——被 **path/branch filter 或 commit message 跳过的 workflow**：「Associated checks stay in a "Pending" state and block merging」；而被 **job 级 `if:` 条件跳过的 job**：「The job reports "Success"」。见 [Troubleshooting required status checks](https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks)。同一页还写明 `skipped` 与 `neutral` 都算成功状态、required check 必须在最近 7 天内于最新 commit SHA 上成功过，以及只有 `push`/`pull_request`/`pull_request_review`/`pull_request_target`/`deployment`/`deployment_status` 触发的 workflow 所报检查能满足 required checks。

**本项目落地**：`release.yml` 只有 `on.push.tags: ['v*.*.*']`，`permissions: {}`，写权限只出现在 Image job；`ci.yml` 里不存在任何构建/推送镜像的步骤。`workflow_call` 没有被采用——两条 workflow 各自调同一个复合 action `./.github/actions/go-quality` 已经实现了「一处修改、两处生效」，比可复用 workflow 少一层 ref 间接（[Reusing workflows](https://docs.github.com/en/actions/how-tos/reuse-automations/reuse-workflows)：同仓库 `uses: ./.github/workflows/x.yml` 与调用方使用同一 commit）。

### 问题 3：FUSE 与 Docker 集成测试在托管 `ubuntu-latest` 上能不能跑

**结论**：能，而且本项目已经在跑。`ubuntu-latest` 是完整 VM（当前解析到 `ubuntu-26.04`，runner image `ubuntu26/20261129.15`），有 passwordless `sudo`、有 `/dev/fuse`、有可用的容器运行时。**不能**把这个能力当成理所当然地搬到 `ubuntu-slim` 上。

**证据**

- `ubuntu-slim` 明确是非特权容器：「The container for `ubuntu-slim` runners runs in unprivileged mode. This means that some operations requiring elevated privileges—such as mounting file systems, using Docker-in-Docker, or accessing low-level kernel features—are not supported.」，且单 CPU runner 的作业上限 15 分钟——[GitHub-hosted runners](https://docs.github.com/en/actions/reference/runners/github-hosted-runners)。同页写明标准 Linux/macOS VM 有 passwordless `sudo`。反过来读：完整的 `ubuntu-latest` VM 支持挂载文件系统与 Docker-in-Docker。
- 本仓库实测：`fuse` 作业里 `sudo apt-get install -y fuse3` 之后 `test -e /dev/fuse` 通过，随后 `TF_FUSE_REQUIRED=1 go test -race -run 'TestFuse|TestSessionIncomplete' ./...` 真实挂载成功（run 48748938624）。
- 容器里做 FUSE 挂载才需要额外特权（`--device /dev/fuse`、`CAP_SYS_ADMIN` 或 `--privileged`）。本项目的 Docker 冒烟**不需要**：它验的是非 root 运行、配置写回与热应用、SMB 服务端行为，SMB 走内核 CIFS 而不是 FUSE。这也符合 `AGENTS.md` 三节「不得为解决权限或构建问题默认启用特权容器」。

**简化时怎么处理**：不要为了少一个作业把 FUSE 测试并进没有 `/dev/fuse` 保证的作业；保留独立的 `fuse` 作业 + `TF_FUSE_REQUIRED=1`，让环境缺失时**失败**而不是静默跳过（复合 action 里的 `test "${TF_FUSE_REQUIRED:-}" = "1"; test -e /dev/fuse` 就是这个作用）。如果将来为了省钱换 `ubuntu-slim`，这三个作业会立刻红——那时应该改回 `ubuntu-latest`，而不是加 `--privileged`。

### 问题 4：移除 Nightly 的代价与控制

**结论**：删。基础镜像与依赖不会自动刷新是可接受的风险，补偿手段是「刷新 = 发一个新版本」，长期再补依赖机器人。**不要**为了「定期刷新基础镜像」重新引入与 CI 重复的滚动流水线。

**证据与事实**

- `schedule` 的语义：POSIX cron、默认 UTC、可选 IANA 时区、只在**默认分支的最新提交**上运行、最短间隔 5 分钟——[workflow syntax](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax)。注意 `on.schedule` 只接受 `cron`，不能加 `paths` 之类过滤，所以定时构建只能整跑或整不跑。
- 本仓库的「每日构建」其实在 `ca5abaf` 之后已经变成 `push[main]`，每次合并在 CI 之外再加 24–30 分钟。它跑的门禁与 `ci.yml` 完全一致，多出来的产物只有 `:nightly*` 镜像，而部署用的是正式版本 tag → **`main` 上的镜像没有消费者**。
- 删掉之后的不再发生的事：`Dockerfile` 里的 `node:22.23.2-bookworm-slim` / `golang:1.27` / `debian:bookworm-slim` 不会因为上游打了安全补丁就自动进入新镜像；`go.mod`、`web/package-lock.json` 的依赖也不会被夜间构建顺手验证。GHCR 上已存在的 nightly 版本已于 2026-12-11 全部删除（`gh api .../versions/<id> -X DELETE`），包内只剩 `v0.1.0`。

**补偿手段（官方能力）**

| 手段 | 一手来源 | 说明 |
| --- | --- | --- |
| Dependabot `docker` / `docker-compose` / `gomod` / `npm` 生态 | [Supported ecosystems](https://docs.github.com/en/code-security/dependabot/ecosystems-supported-by-dependabot/supported-ecosystems-and-repositories) | `docker` 生态为 v1 支持，可以把 `Dockerfile` 里 `FROM` 的镜像更新提成 PR；本项目目前**未配置** |
| Renovate | [docs.renovatebot.com](https://docs.renovatebot.com/) | 覆盖 docker/gomod/npm，可分组、可自动合并 |
| 手动 `workflow_dispatch` | [workflow syntax](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax) | 需要时手动跑一次；注意它报的检查**不能**满足 required status checks |
| 打 tag 走正式发布 | `.github/workflows/release.yml` | 最稳的一种「刷新」：新版本 → 新基础镜像 → 新 digest |

没有任何官方文档给出「镜像项目可以没有 schedule」的推荐做法，最接近的官方表述就是 Dependabot 生态页本身：基础镜像漂移属于依赖更新问题，用依赖机器人的 PR 解决，而不是用一条重复的 CI 流水线解决。取舍建议：现在删掉重复流水线，把「刷新 = 发版」写进 `AGENTS.md` 第七节（已写），等真的被基础镜像 CVE 咬到再花 10 分钟接 Dependabot。

### 问题 5：缓存与固定成本的实测口径

**结论**：`actions/setup-go` 的默认缓存（`cache: true`）**只稳定复用了模块缓存，编译缓存（`GOCACHE`）实际是冻结的**，所以每次 PR 的 `go build` 仍是冷编译。3–4 作业方案下不需要为此手写 `actions/cache`；如果要真正复用编译产物，正确做法是给每个作业一个「每次都保存、按前缀恢复」的键，而不是把 `**/*.go` 塞进 `cache-dependency-path`。

**证据**

- `setup-go` 的缓存默认开启，默认 key 取 `go.mod` 哈希，`cache-dependency-path` 支持 glob 与多行；缓存失败只 warning 不失败——[actions/setup-go README](https://github.com/actions/setup-go)。
- 官方 advanced-usage 明确写着编译缓存不会随源码变化而更新：「Besides dependencies, the action can also cache build outputs (the `GOCACHE` directory). **By default, this cache is not updated based on source changes** to help avoid unpredictable and frequent cache invalidation. To invalidate the cache when source files change, include source files in the `cache-dependency-path` input.」，并警告 `**/*.go` 会造成「new caches on many commits」、缓存变多、上传下载变慢——[advanced usage § Cache invalidation on source changes](https://github.com/actions/setup-go/blob/main/docs/advanced-usage.md)。**这正好解释了实测**：缓存 key 命中了（`setup-go-Linux-x64-ubuntu26-go-1.27.0-…`），但 `go build ./...` 仍要 59s、`fuse` 作业还要重新下载约 70 个模块——key 只在 `go.mod` 变化时才换，编译产物停留在旧源码上，`GOCACHE` 里没有新包的条目。
- `actions/cache` 的作用域与保存语义：key = `version + key + branch`，默认分支的缓存对其他分支可见；exact key 命中时不写新缓存；fork PR 的 run 只能恢复不能保存；每仓库 10 GB、一周未访问即淘汰——[actions/cache README](https://github.com/actions/cache)。这就是「固定 key → 命中一次后永久陈旧」的根因。
- `go test` 自带结果缓存（`(cached)`），但 hosted runner 每次都是新 VM，跨 run 只能靠 `GOCACHE` 传递；`-count=1` 可显式禁用——本地 `go help test` / [cmd/go 文档 `Test packages`](https://pkg.go.dev/cmd/go#hdr-Test_packages)。
- 实测固定成本口径：`npm ci` 6–7s（283 个包，缓存已命中），`vite build` 13–14s，`npm run typecheck`+`lint` 约 5s，`vitest` 21s，`setup-go` 6–7s。**前端这一串约 50s 是每个作业的硬开销**，这是「能合并就合并」的主要理由。

**本项目落地**：不手写 `actions/cache`。`quality`/`test`/`fuse` 各自跑 `setup-go` 默认缓存（同一 key、同一分支 → 共享模块缓存，这是想要的），编译缓存的重叠属于 superset 语义，可以接受。若真要加速编译，做法是给每个作业的 `cache-dependency-path` 追加一个含作业名的稳定文件（官方 multi-target 写法），而不是把源码 glob 进去。

### 问题 6：timeout / concurrency / fail-fast

**结论**：`concurrency.group` 按 ref 分组，只对 PR 取消进行中的 run；每个 job 都要显式 `timeout-minutes`（默认 360 分钟太长，一次僵死的 run 能烧掉 6 小时额度）。

**证据与取值**

- `concurrency`：同一组同时只允许一个运行或一个 pending；`cancel-in-progress: true` 会取消正在进行的那个；`group` 常用 `${{ github.workflow }}-${{ github.ref }}`——[Control workflow concurrency](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-workflow-concurrency)、[workflow syntax](https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax)。
- `jobs.<job_id>.timeout-minutes` 默认 **360**（同一页 workflow syntax）。
- 步骤的默认状态检查是 `success()`：「A default status check of `success()` is applied unless you include one of these functions」，所以前一步失败后同一作业的后续步骤会被跳过，除非显式 `if: always()` / `failure()`——[Expressions § Status check functions](https://docs.github.com/en/actions/reference/workflows-and-actions/expressions#status-check-functions)。

**本项目取值**（`timeout-minutes` 与实测对比，约 5–9 倍余量）：

| 作业 | timeout | 实测/预估 | 说明 |
| --- | --- | --- | --- |
| `quality` | 30 | ~5 min | 含 `go install golangci-lint`（从源码构建，最易抖动的一步） |
| `test` | 30 | ~6 min | `-race` 在慢 runner 上可到 250s+ |
| `fuse` | 30 | ~2.5 min | 挂载偶发慢，不收紧 |
| `docker` | 45 | ~5 min | 两个 smoke 脚本，每个都自带 `timeout 1800 docker build` 等内部超时；这里的 45 分钟是外层兜底 |
| Release `image` | 90 | 实测 18 min（双架构 validation + 两次 smoke + 多平台推送） | 冷构建双架构本身就慢，不能再压 |

`concurrency.group: ci-${{ github.ref }}`：PR 的 ref 是 `refs/pull/N/merge`，所以不同 PR 互不取消、同一 PR 的新 push 取消旧的；`cancel-in-progress` 用 `${{ github.event_name == 'pull_request' }}` 让 `main` 的 run 永不被取消（它是合并结果的记录）。顺带一个副作用要知道：`docker` 作业里两个脚本是串行 step，第一个失败时第二个会被默认的 `success()` 跳过——省分钟，但也意味着同一次 run 里第二个 smoke 不会给出结果。

### 问题 7：required checks 收敛后的影响

**结论**：2026-12-11 起四个作业名是必需检查（strict 模式），所以**改名等于静默解除门禁**，`test_the_gates_report_their_own_names` 拦住这一类。同时那次改动把 `paths-ignore` 从触发器上拿掉、换成 job 级 `if:`——这两件事必须成对做，只做后者会让纯文档 PR 永久 Pending。

**事实**

- 本仓库 ruleset `23522207`（条件 `ref_name.include: ["~DEFAULT_BRANCH"]`，enforcement active）的规则是 deletion / non_fast_forward / pull_request(0 approvals, thread resolution, squash+rebase) / required_linear_history / required_status_checks。**2026-12-11 之后 `required_status_checks` 是下面四项，`strict_required_status_checks_policy: true`**（PR 必须与 `main` 同步且四项全绿才能合并）。
- 配的是这四个 **job `name:`**（不是 job id）：`build, vet, lint, generated files`、`unit and race tests`、`real FUSE mount tests (required)`、`container smoke tests`。
- 「旧检查名残留导致 PR 永远 pending」的坑是真实的，而且有两条不同的成因：
  1. ruleset 里写着一个已经不存在的检查名 → 那个 check 永远不会出现，PR 停在 "Expected"。
  2. **workflow 被 `paths-ignore` / 分支过滤跳过** → 官方原文：「Associated checks stay in a "Pending" state and block merging」。这就是为什么要配必需检查就必须把过滤下沉到 job 级。
- 排查文档还给两条容易忘的约束：required check 必须是最近 7 天内在最新 commit SHA 上的成功状态（长期不动的分支/PR 会突然要求重跑）；`workflow_dispatch` 触发的 run 所报的检查**不满足** required checks。

**改 ruleset 的正确姿势**（写操作，未经授权不要执行；`gh api` 需要 `admin:repo` 权限）：

```sh
# 1) 先取当前完整定义（PUT 是整体替换，直接拼一个小 body 会把别的规则删掉）
gh api repos/yakumioto/torrentfs-go/rulesets/23522207 > ruleset.json
# 2) 只在 required_status_checks 那条 rule 的 parameters 里填 required_status_checks 数组
# 3) 用完整 body 覆盖
gh api -X PUT repos/yakumioto/torrentfs-go/rulesets/23522207 --input ruleset.json
```

规则本身的含义见 [Available rules for rulesets](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets)。

**已落地的做法**（2026-12-11）：`changes` 作业永远运行，用 `git fetch --depth=1 origin <base>` + `git diff --name-only FETCH_HEAD HEAD | grep -qv '\.md$'` 判断有没有非 Markdown 改动，结果经 `outputs.code` 传给四个门禁；四个门禁的条件是 `!cancelled() && needs.changes.outputs.code != 'false'`。

- 用 `!= 'false'` 而不是 `== 'true'`：检测作业万一失败时输出为空，条件仍然为真，四个门禁照常跑，不会靠「检测不到」白拿一个绿灯；`!cancelled()` 让作业在检测失败（而不是 workflow 被取消）时继续。
- 纯文档 PR 上四个门禁是 **Success（Skipped）**，不是 Pending——这是「被 `if` 跳过的 job 报 Success」的直接应用，也是必需检查能通过的原因。
- 已知代价：纯文档 PR 也会启动一次 workflow，`changes` 作业约 10–20 秒（checkout + 一次浅 fetch）。这是为「必需检查不会永久 Pending」付的必要成本。

---

## 四、不建议做

这些都能让数字变小，但会让门禁变哑。

| 做法 | 表面收益 | 为什么不能做 |
| --- | --- | --- |
| 删掉 `go test -race ./...`（或只保留 `-race`） | 省 113s / 198s | 竞态是本仓库的主要故障类别（`AGENTS.md` 八节记录了两族终态竞态，都只有 `-race` 抓得到）。两遍都保留：非竞态那遍给快速失败信号，`-race` 那遍给内存模型保证 |
| 把 `fuse` 并进没有 `/dev/fuse` 保证的作业，或加 `continue-on-error` | 少一个作业 / 少 2 分钟 | 环境类测试一旦「跳过即通过」，就是把「未验」写成「通过」；`AGENTS.md` 四节明令没有 `/dev/fuse` 时标记未验，不以 mock 替代真实挂载验收 |
| 把 docker 冒烟改成 mock、或只 `docker build` 不启动 | 省 3–4 分钟 | 非 root 运行、配置写回与热应用、SMB 认证/写拒绝、SIGTERM 边界这些真实行为只有跑起来才验得到 |
| 用 `paths-ignore` 按「只改了 Go 就跳过前端」细粒度裁剪 | 省几十秒 | Go 包 `//go:embed` 了 `web/dist`，前端产物与 Go 编译是同一个输入；而且 workflow 级 path filter 与 required checks 互斥（见问题 7）。要省就往下沉到 job 级 `if:`，别动触发器 |
| 为了少装一遍工具链把 `golangci-lint` 换成预编译二进制 | 省 60–90s | 复合 action 里已有注释说明理由：release 二进制可能落后于 `go.mod` 的 `go 1.27.0` 指令，用旧 type-checker 会误报/漏报。官方也建议「installing a specific version」，但没有说可以忽略 Go 版本匹配——[golangci-lint CI installation](https://golangci-lint.run/docs/welcome/install/ci/) |
| 让 `config-docs-check` 只在改 `internal/config` 时才跑 | 省 17s | 生成物是「schema 单一来源」契约的落地证据，跳步会在别的 PR 里漏掉漂移 |
| 把 `quality` 与 `test` 合成一个作业「显得步骤少」 | 作业数 4→3 | 关键路径会从约 6 分钟变成约 8–9 分钟（lint 与单测串行），纯粹为了好看 |
| 给任何检查加 `continue-on-error: true` | 立刻变绿 | 等于把门禁降级成建议；`AGENTS.md` 二节明确不许绕过门禁换取通过 |
| 重新引入定时构建「以便定期刷新基础镜像」 | 心理安慰 | 它跑的是与 CI 完全重复的门禁，只多出没人消费的镜像；刷新走发布或依赖机器人（问题 4） |
| 把 FUSE 测试改为 `-short` 跳过 | 省 100s | 与本仓库的验收语义直接冲突：真实挂载是交付判据之一 |

---

## 五、未决问题（需要人拍板）

1. ~~**是否真的启用 required status checks**~~：已由用户拍板启用（2026-12-11，strict 模式，四个作业名），`paths-ignore` 同时下沉成 job 级 `if:`（问题 7 记录了这个成对改动）。遗留的小决定：`changes` 检测作业本身要不要也配成必需检查——现在没有配，因为它失败时四个门禁会照常运行（`!cancelled()`），不加门禁也不会漏验。
2. **是否删掉非竞态的 `go test ./...`**（−113s）。两者跑同一组用例，`-race` 更严格；但它改变的是 `AGENTS.md` 四节声明的门禁集合，属于独立决定，本次没动。
3. **是否引入 Dependabot / Renovate** 来补偿 nightly 删除。收益是基础镜像与依赖不再靠人肉发现；代价是每周若干 PR 与相应 CI 分钟，且 `docker` 生态的更新会打进镜像 digest。
4. **`fuse` 作业是否在 PR 上常跑，还是按路径（`internal/vfs/`、`filesystem/`、`smb/`、`stream/`、`internal/session/`）条件触发**。常跑 = 每次 PR 约 141s、但覆盖最全；按路径 = 省钱，但漏判一次就等于「没验」。当前选择常跑。
5. **Release 是否值得加 buildx 的 GHA 层缓存**（`--cache-to type=gha,mode=max` / `--cache-from type=gha`，参数见 [docker buildx GHA cache](https://docs.docker.com/build/cache/backends/gha/)）。双架构 image 作业实测 1082s，缓存后预计能砍掉一半以上；代价是恢复一份外部缓存、以及 10 GB 缓存配额的占用，且缓存不可完全复现「干净构建」的保证。
6. ~~**GHCR 上残留的 `:nightly` 标签怎么处理**~~：已处置。2026-12-11 经发布者授权删除该包中除 `v0.1.0` 以外的 147 个历史版本（每个 nightly 构建会留下 1 个带标签的索引 + 2 个无标签平台清单，所以按版本删而不是只删标签）；删完复核 `docker manifest inspect ghcr.io/yakumioto/torrentfs-go:v0.1.0` 仍返回双架构 index、digest 未变。这一步需要 `gh` 带 `read:packages` + `delete:packages` 作用域。

已落地、不必再议的一条：`docker` 作业改成**一次镜像构建 + `TF_SMOKE_IMAGE` 复用**（原先是两个作业各建一次，97s + 113s）。代价是第二个冒烟脚本验的镜像来自本作业的构建，两个脚本之间不再互相独立；这也是「合并作业换取分钟数」的典型代价，接受它是因为失败时仍能从步骤名区分是哪套冒烟挂了。

---

## 附：本文件引用的全部一手来源

- 计费口径：https://docs.github.com/en/billing/concepts/product-billing/github-actions
- 工作流语法（`schedule` / `needs` / `timeout-minutes`）：https://docs.github.com/en/actions/reference/workflows-and-actions/workflow-syntax
- 并发控制：https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-workflow-concurrency
- required checks 与 skipped 行为：https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks
- 可复用 workflow：https://docs.github.com/en/actions/how-tos/reuse-automations/reuse-workflows
- 托管 runner 能力（`ubuntu-slim` 非特权 / 标准 VM 有 sudo）：https://docs.github.com/en/actions/reference/runners/github-hosted-runners
- ruleset 规则：https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets
- 状态检查函数 `success()` 默认语义：https://docs.github.com/en/actions/reference/workflows-and-actions/expressions#status-check-functions
- Dependabot 支持的生态（含 `docker`、`docker-compose`）：https://docs.github.com/en/code-security/dependabot/ecosystems-supported-by-dependabot/supported-ecosystems-and-repositories
- `actions/setup-go` 缓存语义（GOCACHE 不随源码更新）：https://github.com/actions/setup-go/blob/main/docs/advanced-usage.md
- `actions/cache` 键与作用域：https://github.com/actions/cache
- `go test` 结果缓存与 `-count=1`：https://pkg.go.dev/cmd/go#hdr-Test_packages
- `golangci-lint` CI 安装建议：https://golangci-lint.run/docs/welcome/install/ci/
- buildx 的 GHA 缓存后端：https://docs.docker.com/build/cache/backends/gha/
- Renovate：https://docs.renovatebot.com/
