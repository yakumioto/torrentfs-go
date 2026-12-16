# torrentfs

[![CI](https://github.com/yakumioto/torrentfs-go/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/yakumioto/torrentfs-go/actions/workflows/ci.yml)
[![License: MPL 2.0](https://img.shields.io/badge/license-MPL--2.0-blue.svg)](LICENSE)

`torrentfs` 是一个用 Go 编写的**只读 BitTorrent 文件系统**：按需获取种子内容并缓存在内存中，把种子虚拟成一棵只读文件树，通过 **FUSE 挂载**、**内置只读 SMB 共享**或**签名 HTTP 直链（STRM）**对外提供；任务由内嵌的 Web UI / REST API 管理。

适合播放器、媒体库、索引器或命令行工具像读本地文件一样读取种子内容，也适合通过 Docker 在 NAS 或普通 Linux 主机上提供只读 SMB 共享。

> 它不是下载器：不会把完整内容落盘，内存缓存重启即清空；任务、分类、字幕等管理状态会持久化。

## 核心特性

- **按需读取**：读取到哪个 piece 才拉取哪个 piece，缓存是有硬上限的内存 LRU（默认 `2GiB`）。
- **只读文件树**：单文件种子直接呈现为文件，多文件种子保留原目录结构。
- **三种输出**：FUSE 挂载、原生 SMB 共享，或只保留 HTTP（`none`）。
- **原生 SMB**：不依赖 FUSE、Samba、`/dev/fuse` 或宿主挂载传播。
- **Web UI / REST API**：添加磁力或 `.torrent`，管理任务、分类、收藏、批量清理、字幕；`/config` 配置页面管理全部配置项。
- **配置页面**：按分类查看与编辑全部配置项，显示文件值、生效值、来源、类型、默认值与说明，并标注「立即生效」或「重启生效」；一次保存完成整体校验、写回与热应用，支持搜索、改动预览、危险项二次确认与外部修改冲突保护。
- **配置热重载**：进程轮询配置文件摘要，手工编辑或 ConfigMap 更新会走与保存相同的「加载 → 校验 → 应用」路径；非法内容保留当前生效配置并显示失败原因。
- **上传统计实验**：常驻运行、默认 baseline，可在配置页面「实验」分类切换 inject / amplify 并调整参数；仪表盘首页的实验摘要卡展示当前参数与真实/上报对照。
- **做种声明实验**：逐种子标记「做种声明」，默认 baseline（只记录、不上报）；`claim` 模式让被标记的种子在 announce 里把剩余字节报成 0，用于测量 PT 站对这类异常的审查行为。种子列表提供「无人下载」筛选，`GET /api/v1/experiments/seeding` 给出每个种子的真实/上报剩余对照。
- **可选 STRM**：在原文件共享之外生成 `.strm` 文件，内容是一行签名 HTTP 直链，支持 Range / HEAD。
- **单二进制**：Web UI 内嵌；Docker 镜像以非 root（`1000:1000`）运行。

## 快速开始

推荐路径：**Docker → Web UI 添加任务 → SMB 读取**。SMB 模式不需要 `/dev/fuse`、额外 capability 或放宽 AppArmor。

### 1. 构建镜像

```bash
git clone https://github.com/yakumioto/torrentfs-go.git
cd torrentfs-go
docker build --build-arg VERSION="$(git describe --tags --always --dirty 2>/dev/null || echo dev)" -t torrentfs .
```

### 2. 准备目录和凭据

镜像默认以 `1000:1000` 运行。推荐显式指定非 root 的 `--user "$PUID:$PGID"`（`PUID/PGID` 若提供必须与它一致），并准备一个运行身份可读写的 torrents 目录：

```bash
HOST_UID="$(id -u)"; HOST_GID="$(id -g)"
if [[ "$HOST_UID" == 0 || "$HOST_GID" == 0 ]]; then PUID=1500; PGID=1500; else PUID="$HOST_UID"; PGID="$HOST_GID"; fi
export PUID PGID
sudo install -d -o "$PUID" -g "$PGID" -m 0755 /srv/torrents

export TORRENTFS_USERNAME=torrentfs
read -r -s -p 'HTTP/SMB password: ' TORRENTFS_PASSWORD; printf '\n'
export TORRENTFS_PASSWORD
```

### 3. 启动

```bash
docker run --detach --name torrentfs \
  --publish 127.0.0.1:8080:8080 \
  --publish 127.0.0.1:445:1445 \
  --publish 6881:6881/tcp \
  --publish 6881:6881/udp \
  --user "$PUID:$PGID" \
  --env PUID --env PGID \
  --cap-drop ALL \
  --security-opt no-new-privileges:true \
  --mount type=bind,src=/srv/torrents,dst=/torrents \
  --env TORRENTFS_HTTP_LISTEN_ADDR=0.0.0.0:8080 \
  --env TORRENTFS_HTTP_AUTH_ENABLED=true \
  --env TORRENTFS_BACKEND=smb \
  --env TORRENTFS_USERNAME \
  --env TORRENTFS_PASSWORD \
  torrentfs
```

HTTP/SMB 只向本机发布，peer 端口发布 TCP/UDP 以接受入站连接。LAN 播放请改为绑定可信 LAN 地址并配置防火墙。也可使用仓库里的 [Compose 模板](docker-compose.yaml)，按注释填写镜像 tag 和密码后运行 `docker compose up -d`。

镜像内 `/etc/torrentfs/torrentfs.toml` 及其目录归 `1000:1000` 所有，配置文件权限为 `0644`。以默认身份（`1000:1000`）运行时，配置页面可以把改动直接写回该文件；写回会在同目录创建临时文件并保留一份 `.bak`。使用自定义 `--user PUID:PGID` 时，需先把该目录（或挂载卷）chown 到同一身份，否则配置页面会降级为只读。Compose 模板用命名卷 `torrentfs-config` 持久化这个目录，容器重建后改动仍在，执行 `docker compose down -v` 可删除卷、回到镜像默认配置。若以自定义 TOML 启动，请把运行用户可写的文件或目录挂载到 `/etc/torrentfs`，否则配置页面会降级为只读并显示原因。

### 4. 添加任务并读取

1. 打开 `http://127.0.0.1:8080/`，输入密码登录。
2. 在 Web UI 上传 `.torrent`，或添加有可用来源的磁力链接。
3. 用支持 SMB 的文件管理器或播放器打开 `smb://127.0.0.1/torrentfs`，用户名 `torrentfs`、密码同上；Windows 路径为 `\\127.0.0.1\torrentfs`。
4. 需要调整配置时打开 `http://127.0.0.1:8080/config`（实验配置在 `/config#experiments`）；实验的实时数据在首页仪表盘的实验摘要卡上就能看到。

```sh
smbclient //127.0.0.1/torrentfs -U torrentfs -m SMB3
```

磁力链接可能先处于 `adding`；`ready` 只表示元信息可用、能建立文件视图，读取仍可能等待 peers。

### 原生运行

需要 Go 1.27+ 与 `web/.nvmrc` 指定的 Node.js：

```bash
./scripts/build-web.sh
go build -o ./torrentfs ./cmd/torrentfs
mkdir -p ./torrents
./torrentfs ./torrents
```

`<torrents-dir>` 是唯一必填的位置参数，必须已存在且不是符号链接；省略配置时使用默认值（HTTP `127.0.0.1:8080`、认证关闭、`backend=none`）。需要自定义时，复制 `torrentfs.example.toml` 为 `torrentfs.toml` 后用 `-config` 指定。

## 访问方式

| `backend` | 行为 | 依赖 |
| --- | --- | --- |
| `none`（默认） | 不输出文件树，只保留 Web UI / HTTP API | 无 |
| `smb` | 内置只读 SMB，导出 `torrentfs` 共享 | 无 FUSE / Samba |
| `fuse` | 创建只读 FUSE 挂载 | Linux FUSE3、`/dev/fuse`、允许挂载的主机策略 |

```toml
backend = "smb"   # fuse / smb / none

# 一套凭据服务 SMB 与 HTTP
username = "torrentfs"
password = ""      # 优先用 TORRENTFS_PASSWORD 传入

# 选择 fuse 时配置挂载点
[fuse]
# mountpoint = "/srv/mnt"

[smb]
listen_addr = "0.0.0.0:1445"
```

不写 `backend` 就是 `none`：配置了挂载点也不会自动切换到 FUSE，要用 FUSE 必须显式写 `backend = "fuse"`。

**STRM（可选）**：设置播放器可达的 `strm.base_url` 后，SMB 会额外提供 `torrentfs-strm` 共享（FUSE 用 `fuse.strm_mountpoint`），视频会生成一行签名 URL 的 `.strm` 文件：

```toml
[strm]
base_url = "http://192.168.1.10:8080"
```

`.strm` 链接是只读、文件级签名凭据，不需要 Bearer token；常见视频扩展名会转为同名 `.strm`，ISO 转为 `.iso.strm`；基址必须从播放器可达，不要填容器内部的 `localhost`。链接自带过期时间（默认 30 天，`http.stream.link_ttl`），复制到别处或长期保存的副本到期后返回 403，重新读取共享或重新导出即可；从早期版本升级时，已导出的链接会立即失效一次（签名格式升级，见 [ADR-0009](docs/adr/0009-strm-links-are-expiring-credentials.md)）；`/stream` 同时最多服务 8 条读取，超出返回 503 与 `Retry-After`。

SMB 的 STRM 共享由 `smb.strm` 三态控制，默认 `auto`（配了 `strm.base_url` 就提供）；`on` 强制提供（必须有 `strm.base_url`），`off` 强制不提供：

```toml
[smb]
strm = "off"
```

## 配置

- 配置优先级：**环境变量 > TOML 文件 > 内置默认值**。环境变量在进程生命周期内固定；配置文件可以在运行中更新（见下面的热应用与热重载）。
- 完整配置项与注释见 [torrentfs.example.toml](torrentfs.example.toml)；容器默认配置见 [docker/torrentfs.toml](docker/torrentfs.toml)。
- 关键默认值：HTTP `127.0.0.1:8080`（认证默认关闭）、`backend=none`、SMB `0.0.0.0:1445`、cache `2GiB`、单次读取超时 `30s`。
- 每个配置项都有对应的环境变量，由配置项点路径机械派生：点路径转大写、`.` 换成 `_`、加 `TORRENTFS_` 前缀。例如 `http.auth.token_ttl` → `TORRENTFS_HTTP_AUTH_TOKEN_TTL`，`cache.capacity` → `TORRENTFS_CACHE_CAPACITY`。没有例外。
- **配置文件入口**：`TORRENTFS_CONFIG` 指定配置文件路径，`-config` 参数优先于它。**不做隐式搜索路径**：不指定就是不带配置文件启动，不会去猜某个路径。
- **热应用与热重载**：配置文件加载后即生效。配置页面（`/config`）保存时依次完成整体校验、原子写回与热应用；进程另外每约 2 秒检查配置文件摘要，外部编辑或 ConfigMap 更新会走同一条「加载 → 校验 → 应用」路径。可热应用的配置项立即作用于运行中进程，其余写回后标记「重启生效」。
- 可热应用的是 20 个配置项：`log.level`、`http.max_upload_size`、`http.auth.token_ttl`、`connections.reading_conns`、`connections.uploading_conns`、`connections.read_grace`、`upload_rate.limit`、`upload_rate.schedule_start`、`upload_rate.schedule_end`、`experiments.seeding.mode`、`experiments.download.mode`、`experiments.download.ratio`、`experiments.upload.mode`、`experiments.upload.rate`、`experiments.upload.multiplier`、`experiments.upload.jitter`、`experiments.upload.cap`、`handoff.transmission.url`、`handoff.transmission.username`、`handoff.transmission.password`。其余配置项重启生效；`password` 不热应用，因为 HTTP 与 SMB 共用同一个口令，热改会让两个输出不一致。这份清单与 schema 的 `hotapply` 标签由 Go 测试逐项比对。
- 外部编辑未通过校验时，进程保留最近一次成功加载的配置，页面显示最近一次自动重载的时间与失败原因；页面自己写回不会触发重载。环境变量在热重载时不会重新读取，重载只是「同一环境 + 新文件」的重新合并。
- **配置页面写回需要可写配置文件**：进程必须对配置文件及其所在目录都有写权限；原子写回会在同目录创建临时文件、保留上一份 `.bak`，并沿用原文件权限。镜像默认把 `/etc/torrentfs` 交给运行用户（`1000:1000`），Compose 模板用命名卷 `torrentfs-config` 持久化；只读挂载、只读根文件系统，或卷属主与自定义 `PUID/PGID` 不一致时，页面降级为只读并显示原因（`file_not_writable`），保存不会写入，进程继续使用当前配置。
- **只读原因**：整页或单个配置项不可编辑时以稳定的机器可读 code 区分——环境变量覆盖（`environment_override`，键级）、口令（`secret`，键级；值从不显示、不可编辑，保存其他配置时原样保留）、未加载配置文件（`not_configured`，整页）与配置文件不可写（`file_not_writable`，整页）。没有配置文件启动时，上传限速与实验设置也只能在带配置文件启动后管理。
- **保存语义**：保存只提交改动键（稀疏 patch）并附带页面渲染时的文件基线摘要，写回只包含配置文件原本承载的键与本次改动的键，注释与顺序由 schema 生成器重写；若文件已被其他写入者改动，基线不一致返回 `409` 冲突，页面不会静默覆盖。写盘失败返回 `persistence_unavailable`（HTTP 503），文件与运行值都不变；若重命名已提交但目录同步失败，返回 `durability_unconfirmed`（HTTP 503），新值已经生效但无法确认持久化，页面提示「重启后可能无法保留」。页面不提供重启按钮。
- **生成物**：`torrentfs.example.toml`、`docker/torrentfs.toml`、本页配置速查表与内嵌 schema 文档都由配置 schema 生成；`./scripts/config-docs-check.sh` 逐字节校验，CI 的 `config-docs` job 会在漂移时失败。
- **未知变量会报错**：`TORRENTFS_` 前缀下拼错的名字在启动时会被点名，不会被静默忽略后按默认值启动。`TF_` 前缀是给测试开关、CI 冒烟与 Compose 插值用的，不属于配置命名空间。
- **凭据**：顶层 `username` / `password` 一对凭据，SMB 登录与 HTTP 登录共用同一个口令。`username` 仅 SMB 登录使用，**Web 登录只校验密码**，不需要用户名。`password` 在 `backend = "smb"` 或 `http.auth.enabled = true` 时必填，`username` 仅在 `backend = "smb"` 时必填。优先用 `TORRENTFS_USERNAME` / `TORRENTFS_PASSWORD` 传入；在 TOML 里写明文口令会在启动时打一条不含口令值的告警。
- 绑定非 loopback 地址时必须启用认证；Bearer token 只存在内存中，重启失效。配置页面与其他管理接口使用同一认证边界；未启用认证时仅 loopback 可达。

### 内存预算

`cache.capacity` 不是进程内存的全部去向，但它是唯一的旋钮，其余都从它派生。启动时进程按下面的模型算出内存计划，用 `debug.SetMemoryLimit` 装成 Go 堆的软上限，并打一条 `memory plan installed` 日志：

| 部分 | 8GB 容量时 | 说明 |
| --- | --- | --- |
| 分片载荷 | 7GB | 缓存高水位 = 容量的 7/8；LRU 在高水位与 3/4 低水位之间淘汰，所以驻留量到不了容量本身 |
| 暂存缓冲 | 256MiB | 下载中的分片用的整片缓冲；容量的 1/8，夹在 32MiB 与 256MiB 之间，超预算时按最久未写入淘汰 |
| 堆余量 | 1.4GB | 载荷的 1/5，留给 GC 与命中路径的临时拷贝 |
| 固定开销 | 256MiB | 种子的客户端状态、连接缓冲等不随容量缩放的部分 |

合计 8.32GiB（载荷的 1.28 倍）。默认 2GiB 容量合计 2.60GiB，小容量里固定开销占比更高。容量按宿主机真正能腾出的内存定，不要"看起来 8GB 就填 8GB"：不装上限时 Go 默认让堆长到存活集的 2 倍，一个容量 8GB 的部署实测被杀在 14GiB。

计划装不下当前可用内存（cgroup 限额与 `/proc/meminfo` 的 `MemAvailable` 取较小值）时，启动日志会打 `memory plan exceeds the memory available to this process`，并给出 `overrun_bytes` 与 `suggested_capacity_bytes`，进程照常启动。`GET /api/v1/stats` 的 `staging` 组（`pieces`、`bytes`、`limit_bytes`、`dropped`、`dropped_bytes`）暴露暂存缓冲的占用、预算与被回收量——这是此前唯一没有出现在任何接口上的常驻内存。
- 上传限速由 `[upload_rate]` 配置（`limit`、`schedule_start`、`schedule_end`），可在配置页面、配置文件或环境变量中设置；保存后立即生效，时间窗使用严格 24 小时 `HH:MM` 且必须在同一自然日内。旧的 `.metadata/upload_rate.json` 会在启动时并入配置文件并归档为 `.migrated`；配置文件不可写或未加载时，以旧侧车值只读运行并打印告警，下一次成功写回后的启动完成归档。只读降级时环境变量仍然优先；侧车补上的值在页面上来源显示为「配置文件」，因为来源模型只有内置默认值 / 配置文件 / 环境变量三种，页面同时会标明只读原因。迁移细节见[升级与破坏性变更](#升级与破坏性变更)。

### 配置页面与实验展示

- `/config` 配置页面左侧是常驻分类导航，右侧是可搜索的单页内容区；支持搜索、改动预览（同时显示旧值与新值）、脏状态离开提醒与危险项二次确认；保存后按「已生效 / 重启后生效」分组展示结果，并显示最近一次保存与自动重载的状态。
- 实验配置集中在「实验」分类，可从 `/config#experiments` 深链直达。实验的实时数据——当前运行参数与真实/上报上传的对照——展示在仪表盘首页的实验摘要卡上，卡片提供跳转到该分类的「修改实验设置」按钮；种子详情页保留同一组对照数据。独立的只读监控页（`/experiments`）已下线，不再提供，其内容已并入仪表盘实验摘要卡（见 [ADR-0006](docs/adr/0006-remove-experiments-monitor-page.md)）。
- 做种声明实验（`[experiments.seeding]`）与上传统计实验是同一套形态：常驻、默认 baseline、`mode` 可热应用。声明本身是逐种子的运维标记，存在该种子的 sidecar 里并随重启保留；只有 `mode = "claim"` 时才在 announce 里改写剩余字节，所以「已声明」与「已上报」是两件事。种子列表的「无人下载」筛选按连接状态 `idle` 判定，`GET /api/v1/experiments/seeding` 并列展示每个种子的真实与上报剩余字节。
- 下载上报实验（`[experiments.download]`）与前两者同一套形态：常驻、默认 baseline、`mode` 与 `ratio` 可热应用。`baseline` 如实上报真实累计下载量，`underreport` 按 `ratio`（(0, 1]）把 `downloaded` 改写为 `真实值 × ratio`；改写只作用于 HTTP(S) announce 里的 `downloaded` 参数，不改 `uploaded` 与 `left`。`GET /api/v1/experiments/download` 并列展示每个已 announce 种子的真实下载量、上次上报时真实下载量与上报值。
- 不可编辑的配置项与只读部署会在页面上给出具体原因（环境变量覆盖、`password`、没有配置文件、配置文件不可写）；外部修改导致的保存冲突以 `409` 提示并要求重新读取，不会覆盖磁盘上的改动。页面没有重启按钮，需要重启的改动会在保存结果中单独列出。

### 配置项速查

下表由配置 schema 生成，与 [torrentfs.example.toml](torrentfs.example.toml) 同源；各配置项的完整注释见该文件。

<!-- BEGIN generated:readme-reference -->
| 配置项 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `backend` | `TORRENTFS_BACKEND` | `none` | Backend selects the output backend: none, fuse, or smb. |
| `username` | `TORRENTFS_USERNAME` | `` | Username is the login name the SMB output accepts. The HTTP login does not check a user name, so the key is only required for the SMB output. |
| `password` | `TORRENTFS_PASSWORD` | `` | Password is the plaintext password shared by the SMB output and the HTTP login. It is required for the SMB output and for enabled HTTP authentication, and it has no default. |
| `connections.listen_host` | `TORRENTFS_CONNECTIONS_LISTEN_HOST` | `` | ListenHost is the address the session listens on for peer connections. Empty lets the client pick its default. |
| `connections.listen_port` | `TORRENTFS_CONNECTIONS_LISTEN_PORT` | `0` | ListenPort is the TCP/UDP port for incoming peer connections. 0 selects a random free port. |
| `connections.reading_conns` | `TORRENTFS_CONNECTIONS_READING_CONNS` | `50` | ReadingConns is the peer connection allowance for a torrent that is being read: a file handle is open, or one was open within ReadGrace. A torrent whose whole content is already in the piece cache does not use it, because playback is served from the cache. It must be at least 1. |
| `connections.uploading_conns` | `TORRENTFS_CONNECTIONS_UPLOADING_CONNS` | `10` | UploadingConns is the peer connection allowance while a torrent is uploading but nobody is reading it. There is no session-wide budget; every torrent's allowance is decided independently. A value of 0 disables the uploading allowance, leaving a cached torrent its probe connection. |
| `connections.read_grace` | `TORRENTFS_CONNECTIONS_READ_GRACE` | `2m0s` | ReadGrace is how long a torrent keeps its reading allowance after its last file handle closes. It covers a seek, a pause or a player reconnect without dropping the peer connections. It must be positive. |
| `connections.disable_ipv4` | `TORRENTFS_CONNECTIONS_DISABLE_IPV4` | `false` | DisableIPv4 turns off every IPv4 listener, dialer, and DHT server. |
| `connections.disable_ipv6` | `TORRENTFS_CONNECTIONS_DISABLE_IPV6` | `false` | DisableIPv6 turns off every IPv6 listener, dialer, and DHT server. Only one family may be disabled: disabling both leaves no transport. |
| `connections.no_port_forwarding` | `TORRENTFS_CONNECTIONS_NO_PORT_FORWARDING` | `true` | NoPortForwarding disables UPnP/NAT-PMP port mapping. It defaults to true so a deployment with no UPnP device behaves the same as one that has a device but no mapping rule. |
| `connections.bootstrap_nodes` | `TORRENTFS_CONNECTIONS_BOOTSTRAP_NODES` | `[]` | BootstrapNodes overrides the default DHT bootstrap hosts with explicit host:port entries. Entries are resolved per address family and filtered to the family of the socket that asks for them. Empty uses the client's built-in bootstrap list. |
| `proxy.socks5_url` | `TORRENTFS_PROXY_SOCKS5_URL` | `` | Socks5URL is an optional SOCKS5 or SOCKS5H endpoint. |
| `cache.capacity` | `TORRENTFS_CACHE_CAPACITY` | `2GiB` | CapacityBytes is the maximum number of bytes retained in memory. The process derives the rest of its memory plan from this value, so it is the only knob to size: pieces are admitted up to the cache high-water mark of 7/8 of it, buffers for pieces still being downloaded get an eighth of it (between 32MiB and 256MiB), and the Go heap is capped at 1.2 times the high-water mark plus that staging budget plus a fixed 256MiB. In practice the process settles between 1.1 and 1.3 times this value (2GiB plans 2.60GiB, 8GB plans 8.32GiB), so size it against the memory the host can actually spare. |
| `identity.tracker_user_agent` | `TORRENTFS_IDENTITY_TRACKER_USER_AGENT` | `qBittorrent/4.4.0` | TrackerUserAgent is sent as the User-Agent header on HTTP tracker announces. |
| `identity.peer_id_prefix` | `TORRENTFS_IDENTITY_PEER_ID_PREFIX` | `-qB4400-` | PeerIDPrefix is the prefix of the generated 20-byte BitTorrent peer ID. |
| `identity.extended_handshake_client_version` | `TORRENTFS_IDENTITY_EXTENDED_HANDSHAKE_CLIENT_VERSION` | `qBittorrent/4.4.0` | ExtendedHandshakeClientVersion is sent as the BEP 10 extended handshake v field. |
| `http.listen_addr` | `TORRENTFS_HTTP_LISTEN_ADDR` | `127.0.0.1:8080` | ListenAddr is the address the HTTP service binds. Empty disables the service. The default binds loopback only. |
| `http.auth.enabled` | `TORRENTFS_HTTP_AUTH_ENABLED` | `false` | Enabled turns on the HTTP login. It is required for a listener that is not bound to the loopback address. |
| `http.auth.token_ttl` | `TORRENTFS_HTTP_AUTH_TOKEN_TTL` | `30m0s` | TokenTTL is the inactivity window of a login token. A valid request slides the window; the tokens live in memory and die with the process. |
| `http.max_upload_size` | `TORRENTFS_HTTP_MAX_UPLOAD_SIZE` | `10MiB` | MaxUploadBytes caps any uploaded request body: a .torrent upload or a managed subtitle file. |
| `http.trusted_proxies` | `TORRENTFS_HTTP_TRUSTED_PROXIES` | `[]` | TrustedProxies lists the reverse proxies whose forwarding headers are believed. When the immediate peer is one of these addresses or networks, the client address is read from the last X-Forwarded-For hop that is not itself trusted. Empty means the peer address is always the client. |
| `http.stream.link_ttl` | `TORRENTFS_HTTP_STREAM_LINK_TTL` | `720h0m0s` | LinkTTL is how long a generated STRM link stays valid. Expiry is part of the signature, so a copied link stops working without any server state. It is read at startup; a new value takes effect after a restart. |
| `strm.base_url` | `TORRENTFS_STRM_BASE_URL` | `` | BaseURL is the player-reachable HTTP(S) URL, optionally with a reverse proxy path prefix. Empty disables signed streaming links. |
| `log.level` | `TORRENTFS_LOG_LEVEL` | `info` | Level is the minimum level of a log record: debug, info, warn, or error. Debug is disabled by default. |
| `log.format` | `TORRENTFS_LOG_FORMAT` | `text` | Format is the shape of a log record: text for humans or json for log collectors. |
| `log.add_source` | `TORRENTFS_LOG_ADD_SOURCE` | `false` | AddSource adds the source file and line to every log record. |
| `filesystem.read_timeout` | `TORRENTFS_FILESYSTEM_READ_TIMEOUT` | `30s` | ReadTimeout bounds a single read of a piece from the torrent. |
| `filesystem.prefetch.window_bytes` | `TORRENTFS_FILESYSTEM_PREFETCH_WINDOW_BYTES` | `32MiB` | WindowBytes is how far ahead of the playback cursor pieces are read. It also decides which foreground reads count as inside the playback window, so shrinking it makes more seeks look like new anchor positions. |
| `filesystem.prefetch.budget_bytes` | `TORRENTFS_FILESYSTEM_PREFETCH_BUDGET_BYTES` | `16MiB` | BudgetBytes caps the bytes of concurrent read-ahead downloads summed across every torrent in the session. At least one piece is always admitted, so a budget smaller than one piece cannot stall playback. |
| `fuse.mountpoint` | `TORRENTFS_FUSE_MOUNTPOINT` | `` | Mountpoint is the directory the file tree is mounted on. |
| `fuse.strm_mountpoint` | `TORRENTFS_FUSE_STRM_MOUNTPOINT` | `` | STRMMountpoint is the directory the signed-streaming view is mounted on. |
| `fuse.allow_other` | `TORRENTFS_FUSE_ALLOW_OTHER` | `false` | AllowOther passes allow_other to the kernel, lifting FUSE's default restriction that only the mounting user may access the mount. |
| `smb.listen_addr` | `TORRENTFS_SMB_LISTEN_ADDR` | `0.0.0.0:1445` | ListenAddr is the address the SMB service binds. |
| `smb.strm` | `TORRENTFS_SMB_STRM` | `auto` | STRM switches the STRM share of the SMB output: auto, on, or off. |
| `upload_rate.limit` | `TORRENTFS_UPLOAD_RATE_LIMIT` | `` | Limit is the aggregate payload upload rate across every torrent and peer. The empty value disables upload limiting. A window requires a positive limit. |
| `upload_rate.schedule_start` | `TORRENTFS_UPLOAD_RATE_SCHEDULE_START` | `` | ScheduleStart is the start of the daily window in strict 24-hour HH:MM (local time). Both boundaries empty means the limit applies around the clock. It must be set together with ScheduleEnd and must be earlier than it. |
| `upload_rate.schedule_end` | `TORRENTFS_UPLOAD_RATE_SCHEDULE_END` | `` | ScheduleEnd is the end of the daily window in strict 24-hour HH:MM (local time), excluded from the window. Both boundaries empty means the limit applies around the clock. |
| `experiments.upload.mode` | `TORRENTFS_EXPERIMENTS_UPLOAD_MODE` | `baseline` | Mode selects the reporting model: baseline, inject, or amplify. It defaults to baseline, the control arm that reports the real counters. There is no inference: a rate or multiplier needs its mode or the experiment refuses to start. |
| `experiments.upload.rate` | `TORRENTFS_EXPERIMENTS_UPLOAD_RATE` | `` | Rate is the average synthetic growth of the reported upload in inject mode. |
| `experiments.upload.multiplier` | `TORRENTFS_EXPERIMENTS_UPLOAD_MULTIPLIER` | `0` | Multiplier grows the reported upload by this factor of the real payload bytes in amplify mode. |
| `experiments.upload.jitter` | `TORRENTFS_EXPERIMENTS_UPLOAD_JITTER` | `20` | Jitter is the per-announce deviation from the nominal increment, in percent. It defaults to 20 percent; zero disables the deviation. |
| `experiments.upload.cap` | `TORRENTFS_EXPERIMENTS_UPLOAD_CAP` | `0B` | Cap is the per-torrent ceiling on the cumulative reported upload. |
| `experiments.upload.seed` | `TORRENTFS_EXPERIMENTS_UPLOAD_SEED` | `0` | Seed fixes the random jitter sequence for reproducible runs. Zero lets the process choose one. The seed is fixed at startup; a new value takes effect after a restart. |
| `experiments.upload.announce_log` | `TORRENTFS_EXPERIMENTS_UPLOAD_ANNOUNCE_LOG` | `` | AnnounceLog is the JSON Lines file that receives one record per tracker announce. Empty disables it. The file is opened at startup; a new value takes effect after a restart. |
| `experiments.upload.peer_sample_interval` | `TORRENTFS_EXPERIMENTS_UPLOAD_PEER_SAMPLE_INTERVAL` | `0s` | PeerSampleInterval is how often peer activity is sampled into the announce log. It is read at startup; a new value takes effect after a restart. |
| `experiments.seeding.mode` | `TORRENTFS_EXPERIMENTS_SEEDING_MODE` | `baseline` | Mode selects what the announce reports for a claimed torrent: baseline reports the client's real remaining bytes, the control arm that measures the claim without sending it; claim reports zero, the anomaly under test. It defaults to baseline, and a torrent that is not claimed is never rewritten in either mode. The experiment belongs to a tracker the operator runs: pointing claim mode at a third-party tracker misreports that tracker's statistics. |
| `experiments.download.mode` | `TORRENTFS_EXPERIMENTS_DOWNLOAD_MODE` | `baseline` | Mode selects the reporting model: baseline or underreport. It defaults to baseline, the control arm that reports the real counters. There is no inference: a ratio needs its mode or the experiment refuses to start. |
| `experiments.download.ratio` | `TORRENTFS_EXPERIMENTS_DOWNLOAD_RATIO` | `0` | Ratio scales the reported downloaded counter in underreport mode: the announce reports real downloaded times this factor, in the range (0, 1]. |
| `handoff.transmission.url` | `TORRENTFS_HANDOFF_TRANSMISSION_URL` | `` | URL is the Transmission RPC endpoint, for example http://127.0.0.1:9091/transmission/rpc. An empty value disables the handoff feature. The endpoint is applied without a restart. |
| `handoff.transmission.username` | `TORRENTFS_HANDOFF_TRANSMISSION_USERNAME` | `` | Username is the HTTP basic authentication user name of the RPC endpoint. Transmission without authentication leaves it empty. |
| `handoff.transmission.password` | `TORRENTFS_HANDOFF_TRANSMISSION_PASSWORD` | `` | Password is the HTTP basic authentication password of the RPC endpoint. Transmission without authentication leaves it empty. |
<!-- END generated:readme-reference -->

### 检查与查看配置

两个子命令只处理配置，不需要 torrents 目录：

```sh
# 部署前校验：配置正确时静默退出 0，有问题时打印全部错误并退出 2
torrentfs config check --config ./torrentfs.toml

# 查看生效配置；口令一律显示为 <redacted>
torrentfs config print --config ./torrentfs.toml
torrentfs config print --format json --sources   # 附带每个值的配置来源
```

`--sources` 会标出每个值来自**内置默认值**、**配置文件**还是**环境变量**，用来排查"为什么没生效"。打印结果是**报告**，不是配置文件——脱敏后的占位符无法回灌。

`config print` 把报告写到标准输出，`config check` 的诊断写到标准错误，所以 `torrentfs config print --format json | jq` 可以直接管道处理。

正常启动时日志里也会记录一份脱敏的生效配置摘要（`effective configuration`）。


### 迁移对照表

已删除的名称在启动时会报错并给出替代写法，不会被静默忽略。

本表由程序内的删除表生成（`go run ./internal/config/cmd/config-doc migration-table`），测试会逐行比对两者是否一致。

| 已删除 | 替代写法 |
| --- | --- |
| `mount` | `filesystem.read_timeout`、`fuse.allow_other` |
| `mount.read_timeout` | `filesystem.read_timeout` |
| `mount.allow_other` | `fuse.allow_other` |
| `filesystem.backend` | `backend` |
| `smb.strm_enabled` | `smb.strm` |
| `http.auth.username` | `username` |
| `http.auth.password_hash` | `password` |
| `http.auth.password_hash_file` | `password` |
| `smb.username` | `username` |
| `smb.password_file` | `password` |
| `lab` | `experiments.upload` |
| `lab.upload_mode` | `experiments.upload.mode` |
| `lab.upload_rate` | `experiments.upload.rate` |
| `lab.upload_multiplier` | `experiments.upload.multiplier` |
| `lab.upload_jitter` | `experiments.upload.jitter` |
| `lab.upload_cap` | `experiments.upload.cap` |
| `lab.upload_seed` | `experiments.upload.seed` |
| `lab.announce_log` | `experiments.upload.announce_log` |
| `lab.peer_sample_interval` | `experiments.upload.peer_sample_interval` |
| `-mountpoint` | `fuse.mountpoint` |
| `-strm-mountpoint` | `fuse.strm_mountpoint` |
| `TORRENTFS_MOUNT_READ_TIMEOUT` | `TORRENTFS_FILESYSTEM_READ_TIMEOUT` |
| `TORRENTFS_MOUNT_ALLOW_OTHER` | `TORRENTFS_FUSE_ALLOW_OTHER` |
| `TORRENTFS_SMB_ENABLED` | `TORRENTFS_BACKEND` |
| `TORRENTFS_STRM_ENABLED` | `TORRENTFS_SMB_STRM` |
| `TORRENTFS_FILESYSTEM_BACKEND` | `TORRENTFS_BACKEND` |
| `TORRENTFS_SMB_STRM_ENABLED` | `TORRENTFS_SMB_STRM` |
| `TORRENTFS_SMB_USERNAME` | `TORRENTFS_USERNAME` |
| `TORRENTFS_SMB_PASSWORD_FILE` | `TORRENTFS_PASSWORD` |
| `TORRENTFS_LAB_UPLOAD_MODE` | `TORRENTFS_EXPERIMENTS_UPLOAD_MODE` |
| `TORRENTFS_LAB_UPLOAD_RATE` | `TORRENTFS_EXPERIMENTS_UPLOAD_RATE` |
| `TORRENTFS_LAB_UPLOAD_MULTIPLIER` | `TORRENTFS_EXPERIMENTS_UPLOAD_MULTIPLIER` |
| `TORRENTFS_LAB_UPLOAD_JITTER` | `TORRENTFS_EXPERIMENTS_UPLOAD_JITTER` |
| `TORRENTFS_LAB_UPLOAD_CAP` | `TORRENTFS_EXPERIMENTS_UPLOAD_CAP` |
| `TORRENTFS_LAB_UPLOAD_SEED` | `TORRENTFS_EXPERIMENTS_UPLOAD_SEED` |
| `TORRENTFS_LAB_ANNOUNCE_LOG` | `TORRENTFS_EXPERIMENTS_UPLOAD_ANNOUNCE_LOG` |
| `TORRENTFS_LAB_PEER_SAMPLE_INTERVAL` | `TORRENTFS_EXPERIMENTS_UPLOAD_PEER_SAMPLE_INTERVAL` |

## 升级与破坏性变更

本次发布启用配置页面与热重载，并把上传限速、上传统计实验两组运行时设置并入配置 schema；随后又移除了独立的 `/experiments` 监控页，把其内容并入仪表盘实验摘要卡（见 [ADR-0006](docs/adr/0006-remove-experiments-monitor-page.md)）。升级前请按下面的说明处理；已删除的名称不会被静默忽略。

### 配置键与环境变量

- 删除 `[lab]` 节，改名 `[experiments.upload]`：`lab.upload_mode` → `experiments.upload.mode`、`lab.upload_rate` → `experiments.upload.rate`、`lab.upload_multiplier` → `experiments.upload.multiplier`、`lab.upload_jitter` → `experiments.upload.jitter`、`lab.upload_cap` → `experiments.upload.cap`、`lab.upload_seed` → `experiments.upload.seed`、`lab.announce_log` → `experiments.upload.announce_log`、`lab.peer_sample_interval` → `experiments.upload.peer_sample_interval`；`TORRENTFS_LAB_*` 环境变量同步改为 `TORRENTFS_EXPERIMENTS_UPLOAD_*`。旧键、旧环境变量与旧命令行参数在启动时报错并指出新名字，完整对照见上面的[迁移对照表](#迁移对照表)。
- **实验常驻**：不再有启用/禁用开关，也没有「实验未启用」错误；默认 `experiments.upload.mode = "baseline"`（只观测、不改写）。模式不再推断：旧配置只写 `rate` 或 `multiplier`、不写 `mode` 时启动报错，并提示补 `mode = "inject"` 或 `mode = "amplify"`。
- **上传限速成为配置项**：`[upload_rate]` 的 `limit`、`schedule_start`、`schedule_end` 及派生的环境变量（如 `TORRENTFS_UPLOAD_RATE_LIMIT`）；时间窗要求正限额、`start < end` 且在同一自然日内。以前「上传限速只能在 Web UI 设置、不通过 TOML / 环境变量」的行为已取消。
- `seed`、`announce_log`、`peer_sample_interval` 在启动时读取，配置页面保存后标记「重启生效」；`mode`、`rate`、`multiplier`、`jitter`、`cap` 保存后立即生效。
- **没有配置文件启动的部署**：配置页面始终只读，上传限速与实验设置也不能再从 Web UI 调整；需要以 `-config`（或 `TORRENTFS_CONFIG`）指定配置文件后重启。

### 旧侧车迁移

- `.metadata/upload_rate.json` 与 `.metadata/lab_settings.json` 两个侧车退役，配置 schema 成为唯一持久化位置。启动时若配置文件可写，侧车值只补配置文件缺失的键（手写值优先），随后把侧车归档为 `<原文件名>.migrated`。
- 配置文件不可写或没有配置文件时，以侧车值作为本次运行的启动值继续工作并打印告警，侧车保留；环境变量仍然优先，侧车不会覆盖它提供的值。来源模型只有内置默认值 / 配置文件 / 环境变量三种，侧车补上的值在页面上以「配置文件」作为最接近的来源显示，页面同时标注只读原因。文件恢复可写后的下一次启动会再次尝试迁移，配置页面成功写回过也不会跳过仍缺失的键。没有配置文件启动时页面始终只读，上传限速与实验设置也只能在带配置文件启动后管理。

### 下线的旧接口与旧入口

旧 API 路径与页面路由不在启动迁移表里：它们没有对应的配置项，进程启动时不会因为客户端还在调用它们而报错。删除的接口一律返回 `404`，删除的页面路由不再匹配任何页面。

| 已删除 | 状态 | 替代 |
| --- | --- | --- |
| `GET /api/v1/lab` | `404` | `GET /api/v1/experiments/upload` |
| `PUT /api/v1/lab/settings` | `404` | 配置页面「实验」分类（`PUT /api/v1/config`） |
| `PUT /api/v1/experiments/upload/settings` | `404` | 配置页面「实验」分类（`PUT /api/v1/config`） |
| `GET` / `PUT` `/api/v1/settings/upload-rate` | `404` | 配置页面「上传限速」分类（`PUT /api/v1/config`） |
| 页面路由 `/lab` | 不再匹配页面 | 配置页面「实验」分类 + 仪表盘实验摘要卡 |
| 页面路由 `/experiments` | 不再匹配页面 | 配置页面「实验」分类（设置）+ 仪表盘实验摘要卡（实时对照） |

- Web UI 删除上传限速对话框、实验页的设置表单，以及 `/experiments` 只读监控页本身；配置在 `/config`（实验集中在 `/config#experiments`）。实验的实时对照数据迁入仪表盘实验摘要卡，种子详情页对照保留。
- 配置页面是唯一写配置文件的地方；不提供进程重启或退出按钮。

### 容器部署变化

- 镜像内 `/etc/torrentfs` 及其中的 `torrentfs.toml` 现在归运行用户 `1000:1000` 所有，配置文件权限固定为 `0644`（不受构建上下文 umask 影响），因此配置页面可以直接写回。Compose 模板用命名卷 `torrentfs-config` 挂载 `/etc/torrentfs` 持久化改动；`docker compose down -v` 删除卷并回到镜像默认配置。
- 升级已有部署时，旧的 bind mount 或命名卷不会因新镜像改变属主：自定义 `PUID/PGID` 需要一次性 `chown` 该目录，或者接受配置页面降级为只读；只读挂载、只读根文件系统同样会让页面只读。自定义 TOML 部署请把运行用户可写的文件或目录挂载到 `/etc/torrentfs`。

## 数据与状态

- `<torrents-dir>/<infohash>.torrent` 保存 canonical metainfo，`<torrents-dir>/.metadata/` 保存任务、分类、字幕和 STRM 密钥；`.metadata` 不会出现在 FUSE/SMB 中。
- 迁移后的旧侧车以 `.migrated` 后缀留在 `.metadata` 中，仅用于审计，程序不再读取。
- 任务只能通过 Web UI/API 添加，手工复制 `.torrent` 到目录不会自动导入。
- 内容缓存（piece 数据、完成状态、传输计数）只在内存中，重启清空；管理状态会恢复。
- 同一个 `torrents-dir` 同一时刻只允许一个进程管理。

## 安全提示

- HTTP 默认仅监听 loopback；公开监听必须启用认证，并放在 TLS 反向代理之后。代理之后要把代理地址或网段写进 `http.trusted_proxies`，否则登录退避按代理地址计数，一个客户端的失败会连带其他人。
- 文件输出完全只读：字幕请通过 Web UI/API 上传，不要用 `docker cp` 写入挂载点。
- SMB 只读、要求签名，不应直接暴露到互联网。
- SMB / HTTP-only 模式可 `--cap-drop ALL`；只有 FUSE 模式需要 `/dev/fuse`、`SYS_ADMIN` 和宿主挂载传播。
- 备份数据目录时请一并保护签名密钥 `stream_key`。

## 开发与测试

```bash
# 前端
npm ci --prefix web
npm run typecheck --prefix web
npm run lint --prefix web
npm test --prefix web -- --run
npm run build --prefix web

# 后端
go build ./...
go vet ./...
go test ./...
go test -race ./...

# 生成物与内嵌 schema 文档的逐字节校验
./scripts/config-docs-check.sh
```

CI 分四个作业跑同一套门禁：`quality`（前端检查、`go build`、`go vet`、`golangci-lint`、配置生成物逐字节校验、流水线契约测试）、`test`（单测与竞态）、`fuse`（真实挂载）、`docker`（配置与 SMB 冒烟）。改动只涉及 Markdown 时不触发。

## 发布

正式版本从 `main` 打 `vX.Y.Z` 标签发布，`.github/workflows/release.yml` 会自动完成后续步骤；先把待发布 commit 合入 `main`，再在 `main` 的 HEAD 上打标签：

```bash
git switch main && git pull --ff-only
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

- 工作流先校验仓库、标签格式（仅接受 `vX.Y.Z`）与事件 commit，再跑完整的构建、单测、竞态、lint 和真实 FUSE 挂载测试。
- 测试通过后分架构构建 `linux/amd64`、`linux/arm64` 镜像并做启动校验（`--version` 必须为该标签、OCI 标签指向该 commit），`--platform` 拉起容器跑配置冒烟，再跑 SMB 端到端冒烟。
- 全部校验通过才登录 GHCR 并推送多架构镜像 `ghcr.io/yakumioto/torrentfs-go:vX.Y.Z`，最后核对已发布 manifest 同时包含两种架构，并把 manifest digest 写入工作流摘要。
- 标签只发布镜像，不会自动创建 Release；正文按上一正式版本至该标签的实际变更撰写，镜像 digest 与 tag 一并记录。
- 已发布的标签不可重复使用、移动或覆盖；只有 `vX.Y.Z` 标签会构建并推送镜像，pull request 与 `main` 的流水线既不构建镜像，也没有定时构建。

## 许可证

本项目使用 [Mozilla Public License 2.0](LICENSE)。
