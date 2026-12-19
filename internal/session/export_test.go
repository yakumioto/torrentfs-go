package session

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"golang.org/x/time/rate"

	"github.com/yakumioto/torrentfs-go/internal/cache"
	"github.com/yakumioto/torrentfs-go/internal/config"
)

// AddTorrent registers an ephemeral test torrent without writing the managed
// registry. Production adds must use AddTorrentAndPersist.
func (s *Session) AddTorrent(ctx context.Context, src Source) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	st, _, err := s.addTorrentLockedResult(ctx, src)
	if err != nil {
		s.mu.Unlock()
		attrs := []any{"source", sourceKind(src), "err", err}
		if src.MetainfoPath != "" {
			attrs = append(attrs, "path", src.MetainfoPath)
		}
		s.logger.Error("torrent add failed", attrs...)
		return err
	}
	hash := st.InfoHash()
	if s.states[hash] == nil {
		state := StateAdding
		if st.Info() != nil {
			state = StateReady
		}
		s.states[hash] = &registryEntry{
			ID:        hash.HexString(),
			InfoHash:  hash.HexString(),
			Name:      st.Name(),
			State:     state,
			CreatedAt: time.Now().UTC(),
		}
	}
	s.mu.Unlock()
	return nil
}

// SeedPiecesForTest loads content into the session's in-memory piece cache as
// if the pieces had been downloaded and verified, then syncs anacrolix's
// completion view so the torrent can serve reads and uploads. Tests use it in
// place of the old on-disk payload fixture, which no longer exists. Test-only.
func (s *Session) SeedPiecesForTest(hash metainfo.Hash, content []byte) error {
	s.mu.RLock()
	st, ok := s.torrents[hash]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("session: seed: unknown torrent %s", hash)
	}
	info := st.tor.Info()
	if info == nil {
		return fmt.Errorf("session: seed: torrent %s has no info", hash)
	}
	if info.PieceLength <= 0 {
		return fmt.Errorf("session: seed: torrent %s has invalid piece length", hash)
	}

	count := info.NumPieces()
	for index := 0; index < count; index++ {
		start := int64(index) * info.PieceLength
		end := start + info.PieceLength
		if end > int64(len(content)) {
			end = int64(len(content))
		}
		if start >= end {
			break
		}
		s.pieceCache.Put(cache.Key{Torrent: hash.HexString(), Piece: index}, content[start:end])
	}
	for index := 0; index < count; index++ {
		st.tor.Piece(index).UpdateCompletion()
	}
	return nil
}

// StartMetadataFetch starts the real magnet metadata-persist worker for a
// torrent whose info is already known, so tests can drive the persistence path
// deterministically. Test-only.
func (s *Session) StartMetadataFetch(st *Torrent) {
	s.startMetadataFetch(st.InfoHash(), st)
}

// PendingMetadataFetches reports how many metadata workers are still tracked.
// Test-only.
func (s *Session) PendingMetadataFetches() int {
	s.fetchMu.Lock()
	defer s.fetchMu.Unlock()
	return len(s.metadataFetches)
}

// WithDeleteFlushTimeoutForTest bounds the stopped announce a deletion sends
// before dropping the torrent. Test-only.
func WithDeleteFlushTimeoutForTest(timeout time.Duration) Option {
	return func(options *sessionOptions) {
		options.deleteFlushTimeout = timeout
	}
}

// SetSubtitleCleanupHook installs fn as the forced-failure hook for the
// subtitle cleanup stage of a deletion and returns a function that restores the
// previous value. A nil hook clears it. Test-only.
func SetSubtitleCleanupHook(fn func(metainfo.Hash) error) func() {
	previous := subtitleCleanupHook
	subtitleCleanupHook = fn
	return func() { subtitleCleanupHook = previous }
}

// SetSubtitleIOFault forces one named subtitle upload stage to fail with the
// error the hook returns, and returns a function that clears it. Test-only.
func SetSubtitleIOFault(fn func(stage string) error) func() {
	previous := subtitleIOFault
	subtitleIOFault = fn
	return func() { subtitleIOFault = previous }
}

// SetSubtitleOpenHook installs fn to run inside one subtitle open, after its
// file descriptor is opened and before its metadata is read, and returns a
// function that clears it. Test-only.
func SetSubtitleOpenHook(fn func(hash metainfo.Hash, path string)) func() {
	previous := subtitleOpenHook
	subtitleOpenHook = fn
	return func() { subtitleOpenHook = previous }
}

// SubtitleStageParents names the store-check/staging-create window for tests.
const SubtitleStageParents = subtitleStageParents

// SubtitleStageCreate names the staging-file creation stage for tests.
const SubtitleStageCreate = subtitleStageCreate

// SubtitleStageWrite names the payload copy stage for tests.
const SubtitleStageWrite = subtitleStageWrite

// SubtitleStageSync names the fsync/chmod stage for tests.
const SubtitleStageSync = subtitleStageSync

// SubtitleStageRename names the publish rename stage for tests.
const SubtitleStageRename = subtitleStageRename

// SubtitleStageCommit names the post-rename durability stage for tests.
const SubtitleStageCommit = subtitleStageCommit

// SubtitleRootForTest reports the durable root that owns managed subtitles.
// Test-only.
func (s *Session) SubtitleRootForTest() string { return s.subtitleRoot }

// SetMetadataFetchHook installs fn as the post-resolution metadata fetch hook
// and returns a function that restores the previous value. A nil hook clears
// it. Test-only.
func SetMetadataFetchHook(fn func(metainfo.Hash)) func() {
	previous := metadataFetchHook
	metadataFetchHook = fn
	return func() { metadataFetchHook = previous }
}

// DeliverMetadataForTest hands a registered torrent the metainfo a peer would
// have delivered, so the metadata persistence path can be driven without a
// network. Test-only.
func DeliverMetadataForTest(st *Torrent, torrentBytes []byte) error {
	mi, err := metainfo.Load(bytes.NewReader(torrentBytes))
	if err != nil {
		return err
	}
	return UnderlyingTorrentForTest(st).SetInfoBytes(mi.InfoBytes)
}

// WriteMetadataForTest exercises the metadata persistence path with a caller
// supplied context. Test-only.
func (s *Session) WriteMetadataForTest(ctx context.Context, hash metainfo.Hash, data []byte) error {
	return s.writeMetadataBytes(ctx, hash, data)
}

// NewWithClientConfig exposes the test-only client configuration seam so
// integration tests can disable discovery traffic (DHT, UTP) and keep every
// connection on the loopback interface. It is not part of the public API.
//
// The loopback tracker answers with a one-second interval. The library's
// default one-minute minimum would make those tests wait a minute for every
// follow-up announce, so this test-only seam lowers the floor before handing
// the config to the caller's customization.
var NewWithClientConfig = func(cfg config.Config, torrentsDir string, customize func(*torrent.ClientConfig), opts ...Option) (sess *Session, retErr error) {
	return newWithClientConfig(cfg, torrentsDir, func(cc *torrent.ClientConfig) {
		cc.MinAnnounceInterval = time.Second
		if customize != nil {
			customize(cc)
		}
	}, opts...)
}

// TorrentClientConfig is the concrete client configuration type tests adjust
// through NewWithClientConfig.
type TorrentClientConfig = torrent.ClientConfig

// PeerIDForTest returns the 20-byte peer ID the client announces with.
// Test-only.
func (s *Session) PeerIDForTest() string {
	id := s.cl.PeerID()
	return string(id[:])
}

// DhtServerFamiliesForTest reports the address family of every DHT server the
// client runs. Test-only.
func (s *Session) DhtServerFamiliesForTest() []string {
	servers := s.cl.DhtServers()
	families := make([]string, 0, len(servers))
	for _, server := range servers {
		families = append(families, dhtNetworkForAddr(server.Addr()))
	}
	slices.Sort(families)
	return families
}

func unwrapRAFile(reader io.ReaderAt) *raFile {
	switch value := reader.(type) {
	case *raFile:
		return value
	case *openedFile:
		return value.file
	default:
		return nil
	}
}

// PieceStateRunsForTest exposes the underlying torrent priority/completion
// snapshot to session integration tests. It is not part of the public API.
func PieceStateRunsForTest(st *Torrent) torrent.PieceStateRuns {
	return st.tor.PieceStateRuns()
}

// ReadProbeEvent is one loader read event reported to a test-installed probe.
type ReadProbeEvent = readProbeEvent

// SetReadProbe installs ch as the loader read probe and returns a function that
// restores the previous probe. Events are sent non-blocking to ch, so a test
// must give it enough capacity for every event it expects. A nil channel clears
// the probe. This is a test-only seam; production never installs one.
func SetReadProbe(ch chan ReadProbeEvent) (restore func()) {
	var next *chan readProbeEvent
	if ch != nil {
		next = &ch
	}
	previous := readProbe.Swap(next)
	return func() { readProbe.Store(previous) }
}

// MarkReadingForTest makes the torrent look like a file is being read, so
// tests that drive the anacrolix torrent directly instead of through a mounted
// file still get the reading connection allowance. The returned function ends
// the activity. Test-only.
func MarkReadingForTest(st *Torrent) (restore func()) {
	st.readersOpen.Add(1)
	st.noteReadActivity()
	return func() {
		st.readersOpen.Add(-1)
		st.noteReadActivity()
	}
}

// MarkUploadActivityForTest records an observed upload at now, so a test can
// drive the uploading allowance without a real peer connection. Test-only.
func MarkUploadActivityForTest(st *Torrent, now time.Time) {
	st.lastUploadAt.Store(now.UnixNano())
}

// ConnectionAllowanceForTest reports the peer connection allowance the
// allocator last applied to the torrent. Test-only.
func ConnectionAllowanceForTest(st *Torrent) int {
	return int(st.connAllowance.Load())
}

// ConnectionStateForTest reports the connection state the allocator last
// applied to the torrent: idle, probe, uploading, reading or metadata.
// Test-only.
func ConnectionStateForTest(st *Torrent) string {
	return connectionState(st.connState.Load()).String()
}

// MetadataStageConnectionsForTest reports the compiled-in metadata-stage
// allowance so a test does not copy the constant. Test-only.
func MetadataStageConnectionsForTest() int {
	return metadataConns
}

// PieceDownloadFetchSlotReleasedForTest reports whether a torrent's piece
// download fetch loop has already released its concurrency slot. A task
// reaching a terminal state and its fetch loop finishing are two separate
// moments: the loop records the read activity and then releases the slot. Test-only.
func PieceDownloadFetchSlotReleasedForTest(st *Torrent) bool {
	return st.pieceDownloadActive.Load() == 0
}

// AllocateConnectionsForTest runs one connection allocation pass. Test-only.
func AllocateConnectionsForTest(s *Session) {
	s.allocateConnections()
}

// WithConnectionAllocatorPassLockForTest runs fn while no allocation pass can
// run. A test changes the fake clock through it, so every pass sees either the
// whole change or none of it and a stale plan cannot land after a newer one.
// Test-only.
func WithConnectionAllocatorPassLockForTest(s *Session, fn func()) {
	s.connAlloc.passMu.Lock()
	defer s.connAlloc.passMu.Unlock()
	fn()
}

// SetConnectionAllocatorClockForTest replaces the allocator clock so a test can
// walk the read grace, probe rotation and metadata windows without sleeping.
// Test-only.
func SetConnectionAllocatorClockForTest(s *Session, now func() time.Time) (restore func()) {
	s.connAlloc.mu.Lock()
	previous := s.connAlloc.now
	s.connAlloc.now = now
	s.connAlloc.mu.Unlock()
	return func() {
		s.connAlloc.mu.Lock()
		s.connAlloc.now = previous
		s.connAlloc.mu.Unlock()
	}
}

// OpenTorrentFileForTest opens a file through the same reader path the
// filesystem uses, so a test can drive read activity without a mount. The
// returned Closer is the same handle. Test-only.
func OpenTorrentFileForTest(st *Torrent, displayPath string) (io.ReaderAt, io.Closer, error) {
	f, err := st.readerFor(displayPath)
	if err != nil {
		return nil, nil, err
	}
	return f, f, nil
}

// FirstFilePathForTest returns the display path of the torrent's first file.
// Test-only.
func FirstFilePathForTest(st *Torrent) string {
	payload := st.payloadSnapshot()
	if payload == nil || len(payload.files) == 0 {
		return ""
	}
	return payload.files[0].Path
}

// UnderlyingTorrentForTest exposes the anacrolix torrent behind a session
// handle so discovery tests can drive it directly, for example to inject peer
// addresses or request every piece. Test-only.
func UnderlyingTorrentForTest(st *Torrent) *torrent.Torrent {
	return st.tor
}

// UnderlyingClientForTest exposes the anacrolix client so discovery tests can
// read Client.WriteStatus, which reports the per-torrent DHT announce counter.
// There is no per-torrent status entry point in this version. Test-only.
//
// This seam exists to reach observation points. Whatever it is used to read
// must be concurrency-safe as read: WriteStatus holds the client's read lock
// for its whole run, so every accessor it reaches has to be synchronized too.
// The tracker segment reaches internal/mytimer.Timer.When(), which upstream
// reads without a lock. v1.61.0-bep27.2 (MIO-46) adds that timer lock; the
// current v1.61.0-bep27.3 pin retains it and adds MIO-62's closed peer-request
// shutdown cleanup.
func UnderlyingClientForTest(s *Session) *torrent.Client {
	return s.cl
}

// PrefetchSnapshot is the test-visible copy of the coordinator's state.
type PrefetchSnapshot = prefetchSnapshot

// UploadRateLimitForTest returns the limit on the session's aggregate upload
// limiter and the limiter pointer itself, so a test can prove two sessions do
// not share one. Test-only.
func (s *Session) UploadRateLimitForTest() (rate.Limit, *rate.Limiter) {
	return s.uploadRate.limiter.Limit(), s.uploadRate.limiter
}

// SetUploadRatePolicyForTest installs policy and applies the limit in force at
// when, exactly as a boundary or a settings update does, without going through
// the configuration. It lets a test pin a policy to a fixed clock. Test-only.
func (s *Session) SetUploadRatePolicyForTest(settings UploadRateSettings, when time.Time) error {
	normalized, policy, err := validateUploadRateSettings(settings)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.uploadRateSettings = normalized
	s.uploadRate.setPolicy(policy, when)
	return nil
}

// EvictPiecesForTest drops every piece of the torrent except the ones in keep
// from the session's cache, simulating the LRU reclaiming a read window. It
// syncs anacrolix's completion view so the pieces read as missing again.
// Test-only.
func (s *Session) EvictPiecesForTest(hash metainfo.Hash, keep ...int) error {
	s.mu.RLock()
	st, ok := s.torrents[hash]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("session: evict: unknown torrent %s", hash)
	}
	info := st.tor.Info()
	if info == nil {
		return fmt.Errorf("session: evict: torrent %s has no info", hash)
	}
	kept := make(map[int]struct{}, len(keep))
	for _, index := range keep {
		kept[index] = struct{}{}
	}
	for index := 0; index < info.NumPieces(); index++ {
		if _, ok := kept[index]; ok {
			continue
		}
		s.pieceCache.Remove(cache.Key{Torrent: hash.HexString(), Piece: index})
		st.tor.Piece(index).UpdateCompletion()
	}
	return nil
}

// PrefetchDefaultBudgetBytesForTest returns the compiled-in read-ahead byte
// budget so a test can assert against the implementation's own default. Test-only.
func PrefetchDefaultBudgetBytesForTest() int64 {
	return int64(config.Default().Filesystem.Prefetch.BudgetBytes)
}

// SeedPieceForTest loads one verified piece into the session's cache and syncs
// anacrolix's completion view for it, leaving every other piece missing. A test
// uses it to make one foreground read a cache hit while the window ahead stays
// empty. Test-only.
func (s *Session) SeedPieceForTest(hash metainfo.Hash, index int, content []byte) error {
	s.mu.RLock()
	st, ok := s.torrents[hash]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("session: seed piece: unknown torrent %s", hash)
	}
	info := st.tor.Info()
	if info == nil || info.PieceLength <= 0 {
		return fmt.Errorf("session: seed piece: torrent %s has no usable info", hash)
	}
	start := int64(index) * info.PieceLength
	end := start + info.PieceLength
	if end > int64(len(content)) {
		end = int64(len(content))
	}
	if index < 0 || start >= end {
		return fmt.Errorf("session: seed piece: piece %d is outside the content", index)
	}
	s.pieceCache.Put(cache.Key{Torrent: hash.HexString(), Piece: index}, content[start:end])
	st.tor.Piece(index).UpdateCompletion()
	return nil
}

// PrefetchSnapshotForTest reports the torrent's prefetch coordinator state, or
// a zero snapshot when no coordinator was created yet. Test-only.
func PrefetchSnapshotForTest(st *Torrent) PrefetchSnapshot {
	st.mu.Lock()
	coordinator := st.coordinator
	st.mu.Unlock()
	if coordinator == nil {
		return PrefetchSnapshot{}
	}
	return coordinator.snapshot()
}

// SetPrefetchBudgetLimitForTest changes the session's global read-ahead byte
// budget and returns a restore function. Test-only.
func SetPrefetchBudgetLimitForTest(s *Session, limit int64) func() {
	return s.prefetchBudget.setLimit(limit)
}

// PrefetchBudgetUsageForTest reports the session's (limit, used) byte counts.
// Test-only.
func PrefetchBudgetUsageForTest(s *Session) (limit, used int64) {
	return s.prefetchBudget.snapshot()
}

// SameRAFile reports whether two reader handles are the same session raFile,
// and whether they share one pieceLoader. Test-only.
func SameRAFile(a, b io.ReaderAt) (sameFile, sameLoader bool) {
	first := unwrapRAFile(a)
	second := unwrapRAFile(b)
	if first == nil || second == nil {
		return false, false
	}
	return first == second, first.loader == second.loader
}

// PrefetchBudgetLimitForTest reports the byte budget a session resolved from
// configuration, so tests can pin the config-to-budget binding.
func PrefetchBudgetLimitForTest(s *Session) int64 {
	limit, _ := s.prefetchBudget.snapshot()
	return limit
}

// PrefetchWindowForTest reports the readahead window the session resolved from
// configuration, so tests can pin the config-to-coordinator binding.
func PrefetchWindowForTest(s *Session) int64 { return s.prefetchWindow }
