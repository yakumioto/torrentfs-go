# 做种声明（`left = 0`）与 tracker 侧可检测性：一手来源梳理

## 0. 元信息与方法

- 仓库：`yakumioto/torrentfs-go`，基线 commit `8938da5`（分支 `fix/tracker-announce-liveness`）。工作区当时已有**未提交**的做种声明实验实现（`internal/experiments/seeding.go` 未跟踪，`internal/config/config.go`、`internal/experiments/{reporter,recorder}.go` 已改动），本笔记按这份实现的形状描述影响面。
- 调研日期：2026-12-08。
- 一手来源分三类，逐条标注：
  - **规范**：bittorrent.org 上的 BEP 原文（BEP 3 / BEP 15 / BEP 21）。
  - **代码**：四个真实 tracker 实现的源码（opentracker、chihaya、XBT Tracker、bittorrent-tracker），以及本仓库 Go module cache 里的 fork `github.com/yakumioto/torrent@v1.61.0-bep27.6`。
  - **学术**：一篇 TU Wien 学位论文（只取到摘要页，正文 PDF 未取到）。
- 标注约定：**【规范】**/**【代码】** 为一手；**【推断】** 是从一手事实推出的、无直接来源的结论；**【二手】** 是非一手材料，且明确说明可信度问题。
- 本文只做事实梳理，不评估"怎样才算好的作弊手法"。

## 1. 结论摘要

1. **BEP 3 没有"`left == 0` 即 seeder"这句话**。规范只把 `left` 定义为"还需下载的字节数"。`left == 0 ⇔ seeder` 是**事实标准**：四个独立 tracker 实现全部只按 `left` 的**零/非零**分类，无例外（见 §2）。
2. **四个实现都不拿 `downloaded` 或种子体积去交叉验证 `left`**。唯一存在的硬交叉校验来自 XBT Tracker，方向是反的：`event=completed` 必须同时 `left == 0`，否则整个 announce 判为非法（§2.3）。
3. **决定性限制**：BEP 3 原文明确否定了"`downloaded + left = 文件长度`"这类校验的合法性——`left` 可能因续传和校验失败重下而**不能**由 `downloaded` 与文件长度算出。因此 tracker 侧能算的强不变量本来就少，这是"虚假做种能不能被发现"的边界条件，不是实现疏忽（§4.1）。
4. **`left = 0` 但数据不全这件事，规范里本来就有另一种表达**：BEP 21（partial seed）要求这类 peer 保持真实 `left > 0`，并**每轮 announce 带 `event=paused`**；BEP 21 还明说 partial seed 目前被算作 `incomplete`。也就是说"不完整但不想下载"在生态里是常态，**不**靠 `left = 0` 表达（§4.3）。
5. **只改 `left`、不发 `completed` 留下的痕迹**全部在 announce 流内部可算：同一 `(info_hash, peer_id)` 的 `left` 从 N 直接跳到 0、`downloaded` 却继续增长、从未出现 `completed`（§3.2）。这些都是**【推断】**级别的"可算"，规范没有要求 tracker 去算。
6. **`left = -1` 在本仓库实际链路上只出现在一半**：fork 在 **HTTP** 上把负数换成 `math.MaxInt64`（`9223372036854775807`），**UDP** 上才真的发 `-1`（§5）。这直接影响 claim 的改写条件，见 §7.5。

## 2. `left` 的规范定义（BEP 3）

**来源**：<https://www.bittorrent.org/beps/bep_0003.html>（BEP 3, "The BitTorrent Protocol Specification", Status: Final, Last-Modified 2017-02-04）

### 2.1 四个 announce 参数的原文

> `info_hash` — The 20 byte sha1 hash of the bencoded form of the info value from the metainfo file. This value will almost certainly have to be escaped.

> `uploaded` — The total amount uploaded so far, encoded in base ten ascii.

> `downloaded` — The total amount downloaded so far, encoded in base ten ascii.

> `left` — **The number of bytes this peer still has to download, encoded in base ten ascii. Note that this can't be computed from downloaded and the file length since it might be a resume, and there's a chance that some of the downloaded data failed an integrity check and had to be re-downloaded.**

> `event` — This is an optional key which maps to started, completed, or stopped (or empty, which is the same as not being present). If not present, this is one of the announcements done at regular intervals. An announcement using started is sent when a download first begins, and one using completed is sent when the download is complete. **No completed is sent if the file was complete when started.** Downloaders send an announcement using stopped when they cease downloading.

### 2.2 `left == 0 ⇔ seeder` 的地位

- BEP 3 全文没有出现 "seeder" 与 `left` 的判定关系；它只在 peer 行为层面提到 "If a downloader has a complete file, it uses its upload rate rather than its download rate to decide who to unchoke."（choking 算法一节）。这是**行为**描述，不是 announce 语义。
- **事实标准由实现确立**：§2 的四个实现全部把 `left` 的零/非零直接当作 seeder/leecher 判据（opentracker/ot_http.c:557-563、chihaya/middleware/hooks.go:52-57、XBT/tracker_input.h:9-17、bittorrent-tracker/lib/server/swarm.js:78-82）。没有哪个实现用别的方式判定 seeder。
- 结论：可以放心当作事实标准使用 —— 但引用时要说"实现事实"，不能说"BEP 3 规定"。

### 2.3 "seeder 判定"之上还叠了别的语义

`left` 不只用于分类，还用作**策略闸门与 peer 选择开关**，这决定了改写 `left` 会连带改变 tracker 的响应行为（不只是计数）：

- XBT：`if (in.left_ && user && !user->can_leech) return bts_can_not_leech;`、`wait_time`、`peers_limit` 三道闸门都以 `in.left_` 非零为前提（`xbt-master/Tracker/tracker.cpp:696-714`）。**【代码】**
- chihaya：`AnnouncePeers(infoHash, seeder, ...)`，seeder 只能拿到 leecher（`chihaya-main/storage/memory/peer_store.go:455-470`）。**【代码】**
- XBT 同向：`if (ti.is_seeder() && !i.second.left) continue;`（`xbt-master/Tracker/tracker.cpp:772`、`:806`）。**【代码】**

## 3. tracker 侧如何分类 peer（四个真实实现）

### 3.1 opentracker（C，`ot_http.c`）

**来源**：Debian 源码镜像 `1.0+git20250425.b20b0b8-1`，即上游 `ot_http.c`。
<https://sources.debian.org/src/opentracker/1.0+git20250425.b20b0b8-1/ot_http.c/>

参数表把 `left` 映射到 case 2、`event` 到 case 3（`ot_http.c:495-503`）：

```c
static ot_keywords keywords_announce[] = {{"port", 1},    {"left", 2}, {"event", 3}, {"numwant", 4}, {"compact", 5}, {"compact6", 5}, {"info_hash", 6},
static ot_keywords keywords_announce_event[] = {{"completed", 1}, {"stopped", 2}, {NULL, -3}};
```

`left` 的处理（`ot_http.c:557-563`）：

```c
    case 2: /* matched "left" */
      if ((len = scan_urlencoded_query(&read_ptr, write_ptr = read_ptr, SCAN_SEARCHPATH_VALUE)) <= 0)
        HTTPERROR_400_PARAM;
      if (scan_fixed_int(write_ptr, len, &tmp))
        tmp = 0;
      if (!tmp)
        OT_PEERFLAG(&ws->peer) |= PEER_FLAG_SEEDING;
```

`event` 的处理（`ot_http.c:564-579`）：`completed` ⇒ `PEER_FLAG_COMPLETED`，`stopped` ⇒ `PEER_FLAG_STOPPED`，**与 `left` 完全独立置位，无交叉校验**。

三个可直接引用的事实：

1. **只判零/非零**，`tmp` 的数值本身被丢弃；没有任何"和 downloaded 比对"的代码。
2. **解析失败 fail-open**：`scan_fixed_int` 失败时 `tmp = 0` ⇒ 这条 announce 被当作 seeder（`ot_http.c:560-563`）。这是实现层面的既成事实。
3. `PEER_FLAG_SEEDING` 的**唯一消费者**是过期清理时的计数（`ot_clean.c:43` `else if (OT_PEERFLAG_D(peers, peer_size) & PEER_FLAG_SEEDING) (*removed_seeders)++;`）；HTTP/UDP 两条路径只写不读它做分类判定。**【代码】**

UDP 路径同理，且注释把意图写明了（`ot_udp.c:145-168`）：

```c
    /* We do only want to know, if it is zero */
    left     = inpacket[64 / 4] | inpacket[68 / 4];
...
    if (!left)
      OT_PEERFLAG(ws->peer) |= PEER_FLAG_SEEDING;
```

### 3.2 chihaya（Go）

**来源**：<https://github.com/chihaya/chihaya>（`main`，本笔记按 tar 包内容引用文件路径）

分类在 middleware，`left == 0` 与 `event == completed` 是**两个独立分支**，注释解释了为什么分开（`chihaya-main/middleware/hooks.go:41-59`）：

```go
	switch {
	case req.Event == bittorrent.Stopped:
		err = h.store.DeleteSeeder(req.InfoHash, req.Peer)
		...
	case req.Event == bittorrent.Completed:
		err = h.store.GraduateLeecher(req.InfoHash, req.Peer)
		return ctx, err
	case req.Left == 0:
		// Completed events will also have Left == 0, but by making this
		// an extra case we can treat "old" seeders differently from
		// graduating leechers. (Calling PutSeeder is probably faster
		// than calling GraduateLeecher.)
		err = h.store.PutSeeder(req.InfoHash, req.Peer)
		return ctx, err
	default:
		err = h.store.PutLeecher(req.InfoHash, req.Peer)
		return ctx, err
	}
```

- `left` 是**必填**：缺失或非数字直接 400（`chihaya-main/frontend/http/parser.go:88-92` `request.Left, err = qp.Uint("left", 64)` → `bittorrent.ClientError("failed to parse parameter: left")`）。
- 响应侧也用 `left`：`seeding := req.Left == 0`（`middleware/hooks.go:108`），决定返回种子还是 leecher（`storage/memory/peer_store.go:455-470`）。
- **没有**任何 `left` 与 `downloaded` 的一致性检查：`Left`/`Downloaded`/`Uploaded` 各自独立解析（`frontend/http/parser.go:88-101`）。
- scrape 的 `complete`/`incomplete` 直接来自 store 里的 seeder/leecher 集合（`middleware/hooks.go:95-99`），所以一次 `left = 0` 的普通 announce 会**立即**被计入 `complete`（`_onAnnounceUpdate` 那类语义，见 §3.4）。

### 3.3 XBT Tracker（C++，唯一做交叉校验的实现）

**来源**：<https://github.com/OlafvdSpek/xbt>（`master`）

判定就是 `left` 的布尔值（`xbt-master/Tracker/tracker_input.h:9-17`）：

```cpp
  bool is_seeder() const
  {
    return !left_;
  }

  bool is_leecher() const
  {
    return left_;
  }
```

**唯一的硬交叉校验**在 `valid()` 里（`xbt-master/Tracker/tracker_input.cpp:71-81`）：

```cpp
bool tracker_input_t::valid() const
{
  return downloaded_ >= 0
    && (event_ != e_completed || !left_)
    && info_hash_.size() == 20
    && left_ >= -1
    && peer_id_.size() == 20
    && port_ >= 0
    && uploaded_ >= 0;
}
```

即：`event=completed` 必须 `left == 0`，否则整条 announce 非法。反过来**不成立**——`left == 0` 不需要 `completed`。分类落地在 `xbt-master/Tracker/tracker.cpp:746-751`：

```cpp
    peer.left = in.left_;
    ...
    (peer.left ? t.leechers : t.seeders)++;
```

`completed` 同时累加独立的计数器（`tracker.cpp:754-755`：`if (in.event_ == tracker_input_t::e_completed) t.completed++;`），所以 **`left = 0` 会涨 `seeders`，但不会涨 `completed`** —— 这两个数在 scrape 里是分开对外暴露的，构成一条可对照的内部分裂。

UDP 输入路径读取同一个字段（`xbt-master/Tracker/transaction.cpp:84` `ti.left_ = read_int(8, &r[utia_left], r.end());`）。

### 3.4 bittorrent-tracker（Node.js，WebTorrent）

**来源**：<https://github.com/webtorrent/bittorrent-tracker>（`master`，`lib/server/`）

解析：`left` 缺失被当成 `Infinity`（`lib/server/parse-http.js:27-28`）：

```js
    params.left = Number(params.left)
    if (Number.isNaN(params.left)) params.left = Infinity
```

分类与计数（`lib/server/swarm.js:77-84` 与 `:105-137`）：

```js
    if (params.left === 0) this.complete += 1
    else this.incomplete += 1
    this.peers.set(id, {
      type: params.type,
      complete: params.left === 0,
```

```js
  _onAnnounceCompleted (params, peer, id) {
    ...
    this.complete += 1
    this.incomplete -= 1
    peer.complete = true
```

最关键的是普通 update 分支——**不需要 `completed` 事件，`left === 0` 就把 peer 从 incomplete 搬到 complete**（`lib/server/swarm.js:131-136`）：

```js
    if (!peer.complete && params.left === 0) {
      this.complete += 1
      this.incomplete -= 1
      peer.complete = true
    }
```

这条代码是"只改 `left` 就足以让 tracker 把我算成 seeder"的最直接证据。`scrape` 直接回 `complete`/`incomplete` 两个计数（`swarm.js:64-69`）。

### 3.5 小结（可引用的判定表）

| 实现 | seeder 判据 | 与 `completed` 交叉校验 | 与 `downloaded` 交叉校验 | 备注 |
| --- | --- | --- | --- | --- |
| opentracker | `left == 0`（仅零/非零） | 否 | 否 | 解析失败 fail-open 当 seeder |
| chihaya | `left == 0`（必填） | 否（`completed` 单独分支 `GraduateLeecher`） | 否 | 立即影响 scrape `complete` |
| XBT Tracker | `!left` | **是**：`completed ⇒ left == 0`，否则非法 | 否 | `left` 还被用作 can_leech / wait_time / peers_limit 闸门 |
| bittorrent-tracker | `left === 0` | 否（update 分支即翻转） | 否 | 缺失 `left` ⇒ `Infinity` ⇒ leecher |

`left` 与 `downloaded` 的一致性检查在**四个实现里一个都没有**。

## 4. `event` 语义与"只改 `left`、不发 `completed`"的痕迹

### 4.1 规范语义（BEP 3，原文见 §2.1）

- `started`：下载首次开始时发送。
- `completed`：下载完成时发送；**若开始时就已完整，则不发 `completed`**。
- `stopped`：停止下载时发送。
- 缺省/空：定期 announce。

所以"从没开始过下载"的 peer 依规范**不应该**发 `completed`。本仓库这条路径也确实发不出来。

### 4.2 本仓库 fork 的 `completed` 触发条件

`github.com/yakumioto/torrent@v1.61.0-bep27.6/client-tracker-announcer.go:806-807`：

```go
	if !state.sentCompleted && t.sawInitiallyIncompleteData && t.haveAllPieces() {
		return tracker.Completed, time.Now()
	}
```

`haveAllPieces()` 要求 `t._completedPieces` 位图**当前**覆盖全部分片（`torrent.go:1380-1384`）。而本仓库的分片完成度被定义为"是否仍在内存缓存里"（`internal/piecestore/store.go:509-521`）：

```go
func (p *piece) Completion() storage.Completion {
	...
	return storage.Completion{Ok: true, Complete: s.cache.Has(p.key)}
}
```

配合淘汰后的 `UpdateCompletion()` 刷新（`internal/session/prefetch.go:923`、`:988`），`haveAllPieces()` 在缓存容量小于种子体积时基本不可能长期为真。**结论：只要缓存装不下整个种子，这条链路上 `completed` 事件实际不会被发出**——这正是"做种声明"实验成立的前提，也意味着 `completed` 的缺席不是实验引入的伪影，而是常态。

### 4.3 可观测特征清单（`left = 0` 且从不 `completed`）

以下每条都是**【推断】**：事实基础是 BEP 3 的参数定义 + §2 的实现行为；但没有任何一份规范要求 tracker 去做这些比对。

1. **`left` 的跳变**：同一 `(info_hash, peer_id)` 的 `left` 序列出现 `N > 0 → 0` 的一次跃迁，且中间没有 `event=completed`。若 claim 开启前已发过若干轮真实 announce，tracker 手上就有这条基线。
2. **`downloaded` 仍在增长**：`left = 0` 与 `downloaded` 继续增加同时出现，与 BEP 3 对 `left` 的定义（"还需下载的字节数"）语义冲突。注意**不能**升级成"`downloaded + left ≠ 文件大小` ⇒ 作弊"——BEP 3 原文明确否定了这条式子（§2.1）。
3. **`completed` 计数不涨**：XBT 的 `t.completed`（`tracker.cpp:754-755`）与 bittorrent-tracker 的 `complete`（`swarm.js:77-84`）是两个不同的量，`left = 0` 只影响后者。scrape 里如果同时能看到 `seeders` 与 `completed`，两者对不上就是痕迹。
4. **切换 claim 会造成 `left` 反复**：`[experiments.seeding]` 的 `mode` 是 `hotapply:"true"`（`internal/config/config.go:184`），运行期从 `baseline` 切到 `claim` 再切回，会让同一 peer 的 `left` 序列出现 `0 → N → 0`，比单次跃迁显眼得多（见 §7.3）。
5. **不发 `event=paused`**：BEP 21 要求 partial seed **每轮**带 `event=paused`（§5.3 引用）。本仓库不发，所以真实 partial seed 的规范痕迹也是缺席的——这条既是"不像真实 partial seed"，也是"更像假的完整 seeder"。

### 4.4 `left = 0` 之后 tracker 的响应会变

不是痕迹而是**副作用**，会污染测量的自变量：

- chihaya：此后只返回 leecher（`storage/memory/peer_store.go:455-470`）。
- XBT：此后不再返回其他 seeder（`tracker.cpp:772`），并绕过 `can_leech` / `wait_time` / `peers_limit` 三道闸门（`tracker.cpp:696-714`）。

也就是说 claim 一开，客户端拿到的 peer 集合就变了，下载/上传速率随之变化。测量 "tracker 多久发现" 时，这条会影响并行的 `[experiments.upload]` 观测（上传量增长模式改变）。

## 5. `left = -1`

### 5.1 规范层面

- BEP 3 与 BEP 15 都**没有**提到 `-1`（原文两处 `left` 定义见 §2.1 与 §6）。
- 生态里被容忍：XBT 的 `valid()` 只要求 `left_ >= -1`（`xbt-master/Tracker/tracker_input.cpp:76`），比 `>= 0` 松一档，说明它见过 `-1` 并选择接受。**【代码】**

### 5.2 本仓库 Go module cache 里的实现

路径：`$(go env GOMODCACHE)/github.com/yakumioto/torrent@v1.61.0-bep27.6/`

`torrent.go:1083-1089`：

```go
// Bytes left to give in tracker announces.
func (t *Torrent) bytesLeftAnnounce() int64 {
	if t.haveInfo() {
		return t.bytesLeft()
	} else {
		return -1
	}
}
```

即 **`-1` 的唯一条件是"还没有 metadata"**（`haveInfo()` 为假）。有 metadata 时走 `bytesLeft()`（`torrent.go:1074-1080`），按"未完成分片长度 − 已置脏字节"累加，绝不会是负数。

announce 请求组装在 `torrent.go:2270-2299`：

```go
		// The following are vaguely described in BEP 3.

		Left:     t.bytesLeftAnnounce(),
		Uploaded: t.connStats.BytesWrittenData.Int64(),
		// There's no mention of wasted or unwanted download in the BEP.
		Downloaded: t.connStats.BytesReadUsefulData.Int64(),
```

### 5.3 HTTP 与 UDP 不对称（对本仓库直接有用）

HTTP 客户端把负数换成 `math.MaxInt64`（`tracker/http/http.go:36-45`）：

```go
	// The AWS S3 tracker returns "400 Bad Request: left(-1) was not in the valid range 0 -
	// 9223372036854775807" if left is out of range, or "500 Internal Server Error: Internal Server
	// Error" if omitted entirely.
	left := ar.Left
	if left < 0 {
		left = math.MaxInt64
	}
	q.Set("left", strconv.FormatInt(left, 10))
```

- **HTTP(S) tracker 上"无 metadata"表现为 `left = 9223372036854775807`，不是 `-1`。**
- **UDP 上真的发 `-1`**：`tracker/udp/announce.go:17` 的字段注释 `Left int64 // If less than 0, math.MaxInt64 will be used for HTTP trackers instead.` 说明 UDP 侧不做替换，64 位原样写入 BEP 15 结构（offset 64，见 §6）。

## 6. UDP tracker（BEP 15）

**来源**：<https://www.bittorrent.org/beps/bep_0015.html>（Status: Accepted, Standards Track）

announce **请求是定长二进制结构，没有 URL 查询串**：

> IPv4 announce request:
>
> Offset Size Name Value
> 0 64-bit integer connection_id
> 8 32-bit integer action 1 // announce
> 12 32-bit integer transaction_id
> 16 20-byte string info_hash
> 36 20-byte string peer_id
> 56 64-bit integer downloaded
> **64 64-bit integer left**
> 72 64-bit integer uploaded
> 80 32-bit integer event 0 // 0: none; 1: completed; 2: started; 3: stopped

规范还说 "Do not expect packets to be exactly of a certain size"，但字段**位置**固定，没有任意扩展位可供中间件插入查询参数。

opentracker 的读取印证了这一点（`ot_udp.c:145-146`）：`left = inpacket[64 / 4] | inpacket[68 / 4];`——正好是 offset 64 的两个 32 位字。

**结论（对本仓库）**：HTTP 中间件式的查询串改写**只在 HTTP(S) tracker 上可行**。本仓库的 hook 挂在 fork 的 HTTP 客户端上（`tracker/http/http.go:101` `err = opt.HttpRequestDirector(req)`），UDP 路径不经过它，要覆盖 UDP 必须另做 UDP 代理。这是【规范 + 代码】双重确认的事实，不是实现选择。

## 7. 公开资料里关于"tracker 侧假做种检测"的说法

### 7.1 学术（可用，但只取到摘要）

- **Amanshauser, M. (2009), _On the detection of cheating on private BitTorrent trackers_, Diploma Thesis, TU Wien.**
  <https://repositum.tuwien.at/handle/20.500.12708/184318>（handle `20.500.12708/184318`）
  摘要原文（摘录）：
  > "Private BitTorrent trackers … the tracker has to rely on traffic statistics that the peers provide themselves. As a result, malicious peers can misrepresent the traffic volume that they have exchanged, refuse to report back, or pretend not to be connected at all."
  >
  > "The first technique checks for the consistency of the traffic volumes that peers report **within a single BitTorrent swarm**. The second technique aggregates and correlates the activity of peers when they are active in **multiple swarms**. Our evaluation shows the effectiveness of both approaches …"

  这是我在公开可查材料里找到的、**唯一**针对同一问题（tracker 只能看自报数据）的学术性研究。它给出的两个方向（swarm 内一致性、跨 swarm 相关）正好对应 `left`/`uploaded`/`downloaded` 的可比性讨论。
  **限制**：学位论文不是同行评审；**正文 PDF 未取到**（reposiTUm 的 bitstream 路径无法猜测，本环境只拿到记录页与摘要），所以上面的技术细节只有摘要级别的可信度。标注为**【二手（学术、摘要级）】**。

### 7.2 其他搜索结果的可信度（明确不可用）

- `salivity.github.io` 下的 "How Private Trackers Detect Fake Upload Cheating"、"Impact of Duplicate IP Announcements on Private Trackers" 等页面：无作者、无引用、无发布日期证据，措辞与结构高度模式化，**是自动生成的 SEO 内容**。**【二手，不可信】**
- `github.com/Guillain-RDCDE/Seedforger` 的 `docs/papers/01-swarm-integrity.md`：同一类自动生成文本（2026 年日期、"Paper 1 — Reconciling the swarm" 式自述），无实验、无引用。**【二手，不可信】**
- 论坛/Wayback 存档的 ratio-cheat 工具介绍（如 filesharefreak 2010）：只能证明"这类工具存在"这一社会事实，不能证明 tracker 侧的检测机制。**【二手】**

### 7.3 事实与二手的分界

- **事实（规范/代码）**：`left` 的定义；四个实现按 `left` 零/非零分类；XBT 的 `completed ⇒ left == 0`；BEP 3 对 `downloaded + left = 长度` 的否定；BEP 15 的定长结构；BEP 21 的 `paused` 约定。
- **推断**：tracker 可以用 `left` 的历史做一致性判断、`completed` 缺席作为证据、`downloaded` 增长与 `left == 0` 并存作为矛盾。这些都"算得出来"，但**没有证据显示任何主流 tracker 真的这么做**（四个实现里一个都没有）。
- **二手**：PT 站后台的反作弊细节。全部闭源，本笔记不采信。

## 8. 对本仓库设计的影响

前提事实（已核实）：本仓库的"完整度"就是"是否还在内存 LRU 缓存里"（`internal/piecestore/store.go:509-521`），缓存淘汰后 `UpdateCompletion()` 会让分片重新变回未完成（`internal/session/prefetch.go:923`、`:988`），所以 `bytesLeft()` 会**回升**到接近全量，`left` 长期等于（或接近）总量。做种声明实验改写的就是这个值（当前实现：`internal/experiments/reporter.go:205-216`、`:246-262`，`internal/experiments/seeding.go`）。

1. **不要连带改写 `downloaded`。** BEP 3 把三个字段定义成三个独立量（`downloaded` = 累计已下载，`left` = 还需下载，并明确二者不可互相推算）。只动 `left` 时，announce 流里的矛盾是"孤立的、可归因的"；一旦把 `downloaded` 也改成自洽（比如保持 `downloaded + left = 总量`），实验就从"tracker 能不能发现虚假做种"变成"tracker 能不能发现一个完整的假客户端"，两个问题混在一个变量里。当前实现保留了 `downloaded` 真实值（`internal/experiments/reporter.go:233-239` 记录 `RealDownloaded` 与 `reportedLeft`），这一点应当守住。
2. **不要连带伪造 `event=completed`。** 原因有两层：(a) `completed` 在多数实现里是**单调累加的计数量**而非状态（XBT `tracker.cpp:754-755`、bittorrent-tracker `swarm.js:119-121`），伪造会永久污染该种子的 `completed` 统计，且不可撤回；(b) 它把"多久被发现"变成两个变量（`left` 与 `completed` 同时异常），失去对照意义。BEP 3 的语义也不允许：`completed` 只在"下载完成"时发，而本路径从未完成。
3. **`baseline ↔ claim` 的运行时热切换是最强的可检测特征，实验设计要决定是否允许。** `mode` 是 `hotapply:"true"`（`internal/config/config.go:184`）。切两次之后，同一 peer 的 `left` 序列是 `N → 0 → N → 0`，比单次跃迁显眼得多。若目标是"测量发现时间"，建议一次 claim 从 `started` 持续到 `stopped` 不来回切；若目标是"测量最小可检测信号"，则热切换本身就是一个对照臂。无论哪种，**必须在 announce 日志里记下每次 `left` 改写发生的时间点**（当前 `AnnounceRecord` 有 `Left`/`ReportedLeft`/`SeedingMode`/`SeedingClaimed`，`internal/experiments/recorder.go:75-95`，够用）。
4. **UDP-only 种子天然没有实验臂。** 改写点只对 HTTP(S) 生效（§6）。当前 `AnnounceRecord.Tracker` 只记 `request.URL.Host`（`internal/experiments/recorder.go:82`），所以"这条种子根本没被改写"在日志里表现为**没有记录**而不是"记录了但没改写"。建议在 claim 生效的种子上显式区分"本次运行从未见到该 info_hash 的 HTTP announce"，否则会把它误读成"tracker 没反应"。
5. **无 metadata 的种子会被误判成最极端的异常。** 本仓库的改写条件是 `mode == SeedingModeClaim && claimed && realLeft > 0`（`internal/experiments/reporter.go:261`）。而 HTTP announce 在无 metadata 时 `left = 9223372036854775807`（§5.3），满足 `> 0`，于是会被改写成 `0`——产生"还没拿到 metadata 就自称 seeder"的公告。这既不是实验想测的语义，也会在 tracker 侧留下与做种声明无关的、强度高得多的异常。要么在 claim 条件里加"有 metadata"判据（不能只看 `realLeft > 0`），要么至少在日志里把这种情况单列。
6. **claim 会改变 tracker 返回的 peer 集合，进而污染并行的上传实验。** 宣称 seeder 后，chihaya 只回 leecher（`storage/memory/peer_store.go:455-470`）、XBT 不再回其他 seeder 且绕过 `can_leech`/`wait_time`/`peers_limit`（`tracker.cpp:696-714`、`:772`）。`[experiments.upload]` 观测的是真实上传字节的增长模式，peer 集合一变它就跟着变。两个实验同时开在同一批种子上时，"上传量异常"这个信号会被污染。
7. **`left = 0` 与"不完整但不想下载"不是同一件事，规范里有专门表达。** BEP 21 要求 partial seed 保持真实 `left > 0` 并在**每轮** announce 带 `event=paused`。本仓库既不下载也不发 `paused`；claim 打开后把自己声明为完整 seeder。**这个差异本身**是"这不是一个真实的 partial seed"的判据之一，也是实验想暴露的东西之一——记录时应当写明：真实对照不是"合法客户端"，而是"合法客户端的其它形态"。

## 9. 未解问题

1. **是否有主流 tracker 真的做 `left` 的历史一致性校验？** 四个开源实现都没有（§3）。PT 站后台普遍闭源，无法核实 §7.1 摘要提到的"跨 swarm 相关"是否被产品化。这直接决定实验的"发现时间"是分钟级还是永不。
2. **`left = 0` 是否会被计入 scrape 的 `complete`，以及这家 tracker 的 ratio 是按 announce 日志还是按 scrape 统计？** 前者由代码决定（chihaya/opentracker/XBT/bittorrent-tracker 都计入），后者是运营选择，只能实测。
3. **论文正文未取到。** §7.1 的技术细节只有摘要级别；若需要"swarm 内一致性"的具体判据（是否用了 `left`），要另找 PDF 或馆际渠道。
4. **`event=paused` 在四个实现里完全没有解析代码**（opentracker 的 `keywords_announce_event` 只有 `completed`/`stopped`；chihaya 的 `bittorrent.NewEvent` 是否接受 `paused` 未逐行核实）。BEP 21 是 Draft，落地程度未知——这决定"仿照真实 partial seed"是否可行，也决定 §4.3 第 5 条痕迹的强度。
5. **UDP-only tracker 上无法测量**（§6、§8.4）。若目标 tracker 同时支持 HTTP 与 UDP，本仓库只影响 HTTP 通道，scrape/seeders 计数可能出现同一 peer 在两个通道上的分类不一致，这个混合状态对"发现时间"的影响未评估。
6. **未核实**：本仓库的 `Reporter.Director` 是否在所有 HTTP tracker 请求上都被调用一次（重定向、多 tracker、`stopped` 事件是否同样经过 hook）。这决定日志的完整性，尚未读 `session.WithAnnounceRequestDirector` 的装点代码逐行确认。
