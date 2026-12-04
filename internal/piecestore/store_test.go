package piecestore

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"

	"github.com/yakumioto/torrentfs-go/internal/cache"
)

func testStore(t *testing.T, capacity int64) (*Store, *cache.Cache) {
	t.Helper()
	c := cache.New(capacity)
	return New(c, nil), c
}

// openPiece opens a single-piece torrent whose only piece is pieceLength bytes,
// and returns the PieceImpl the store hands anacrolix for it.
func openPiece(t *testing.T, store *Store, hash metainfo.Hash, pieceLength int64) (cache.Key, storage.PieceImpl) {
	t.Helper()
	info := singlePieceInfo(pieceLength)
	impl, err := store.OpenTorrent(context.Background(), info, hash)
	if err != nil {
		t.Fatalf("OpenTorrent: %v", err)
	}
	piece := info.Piece(0)
	return cache.Key{Torrent: hash.HexString(), Piece: 0}, impl.PieceWithHash(piece, g.None[[]byte]())
}

// singlePieceInfo returns a one-piece, single-file v1 info. The zero-value
// Info cannot be used directly: its length helpers walk the file list.
func hashPiece(t *testing.T, piece storage.PieceImpl, want int64) {
	t.Helper()
	writer, ok := piece.(io.WriterTo)
	if !ok {
		t.Fatal("piece does not expose the hash WriteTo path")
	}
	var sink bytes.Buffer
	n, err := writer.WriteTo(&sink)
	if err != nil || n != want {
		t.Fatalf("hash WriteTo = (%d, %v), want (%d, nil)", n, err, want)
	}
}

func singlePieceInfo(pieceLength int64) *metainfo.Info {
	return &metainfo.Info{
		Name:        "t",
		PieceLength: pieceLength,
		Files:       []metainfo.FileInfo{{Length: pieceLength, Path: []string{"t"}}},
		Pieces:      make([]byte, sha1.Size),
	}
}

func TestOpenTorrentRejectsPieceLargerThanCache(t *testing.T) {
	store, _ := testStore(t, 512)
	info := singlePieceInfo(1024)
	if _, err := store.OpenTorrent(context.Background(), info, metainfo.Hash{1}); err == nil {
		t.Fatal("OpenTorrent accepted a piece larger than the cache")
	}
}

func TestOpenTorrentAcceptsPieceWithinCapacity(t *testing.T) {
	store, _ := testStore(t, 4096)
	info := singlePieceInfo(1024)
	if _, err := store.OpenTorrent(context.Background(), info, metainfo.Hash{1}); err != nil {
		t.Fatalf("OpenTorrent: %v", err)
	}
}

func TestPieceMissReportsEOF(t *testing.T) {
	const pieceLength = 16
	store, _ := testStore(t, 1<<20)
	key, piece := openPiece(t, store, metainfo.Hash{2}, pieceLength)

	if n, err := piece.ReadAt(make([]byte, 4), 0); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("read of missing piece = (%d, %v), want (0, io.EOF)", n, err)
	}
	completion := piece.Completion()
	if !completion.Ok || completion.Complete || completion.Err != nil {
		t.Fatalf("missing piece completion = %+v, want known-incomplete", completion)
	}
	_ = key
}

func TestPieceWriteReadCompleteLifecycle(t *testing.T) {
	const pieceLength = 8
	store, c := testStore(t, 1<<20)
	key, piece := openPiece(t, store, metainfo.Hash{3}, pieceLength)

	// anacrolix writes chunk by chunk; each write must report a full write.
	if n, err := piece.WriteAt([]byte("abcd"), 0); n != 4 || err != nil {
		t.Fatalf("WriteAt = (%d, %v), want (4, nil)", n, err)
	}
	if n, err := piece.WriteAt([]byte("efgh"), 4); n != 4 || err != nil {
		t.Fatalf("second WriteAt = (%d, %v), want (4, nil)", n, err)
	}
	// Staged data is readable before the hash check marks the piece complete.
	got := make([]byte, 4)
	if n, err := piece.ReadAt(got, 4); n != 4 || err != nil || string(got) != "efgh" {
		t.Fatalf("staging read = (%d, %v, %q), want (4, nil, efgh)", n, err, got)
	}
	hashPiece(t, piece, int64(pieceLength))

	if err := piece.MarkComplete(); err != nil {
		t.Fatalf("MarkComplete: %v", err)
	}
	if completion := piece.Completion(); !completion.Ok || !completion.Complete {
		t.Fatalf("completion after MarkComplete = %+v, want complete", completion)
	}
	if !c.Has(key) {
		t.Fatal("MarkComplete did not promote the piece into the LRU")
	}
	if c.SizeOf(key.Torrent) != pieceLength {
		t.Fatalf("SizeOf = %d, want %d", c.SizeOf(key.Torrent), pieceLength)
	}

	if err := piece.MarkNotComplete(); err != nil {
		t.Fatalf("MarkNotComplete: %v", err)
	}
	if completion := piece.Completion(); !completion.Ok || completion.Complete {
		t.Fatalf("completion after MarkNotComplete = %+v, want known-incomplete", completion)
	}
	if c.Has(key) {
		t.Fatal("MarkNotComplete left the piece cached")
	}
}

func TestResidentPieceIsServedInFull(t *testing.T) {
	const pieceLength = 8
	store, c := testStore(t, 1<<20)
	key, piece := openPiece(t, store, metainfo.Hash{4}, pieceLength)
	c.Put(key, []byte("abcdefgh"))

	buf := make([]byte, pieceLength)
	n, err := piece.ReadAt(buf, 0)
	if n != pieceLength || err != nil || string(buf) != "abcdefgh" {
		t.Fatalf("resident read = (%d, %v, %q), want full data", n, err, buf)
	}

	short := make([]byte, 4)
	if n, err := piece.ReadAt(short, 0); n != 4 || err != nil || string(short) != "abcd" {
		t.Fatalf("windowed read = (%d, %v, %q), want abcd", n, err, short)
	}
	if _, err := piece.ReadAt(make([]byte, 4), pieceLength); !errors.Is(err, io.EOF) {
		t.Fatalf("read at the piece end = %v, want io.EOF", err)
	}
}

// TestReadAtPastPieceEndReturnsEOF pins the io.ReaderAt contract: a buffer that
// runs past the piece end must come back with a non-nil error, never as a short
// read that looks successful.
func TestReadAtPastPieceEndReturnsEOF(t *testing.T) {
	const pieceLength = 8
	store, c := testStore(t, 1<<20)
	key, piece := openPiece(t, store, metainfo.Hash{7}, pieceLength)
	c.Put(key, []byte("abcdefgh"))

	buf := make([]byte, pieceLength+8)
	n, err := piece.ReadAt(buf, 0)
	if n != pieceLength {
		t.Fatalf("n = %d, want %d", n, pieceLength)
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v, want io.EOF for a buffer past the piece end", err)
	}
	if string(buf[:n]) != "abcdefgh" {
		t.Fatalf("data = %q, want abcdefgh", buf[:n])
	}

	// The same rule for a window that ends before the buffer does.
	partial := make([]byte, 12)
	n, err = piece.ReadAt(partial, 4)
	if n != 4 || !errors.Is(err, io.EOF) {
		t.Fatalf("ReadAt(4, 12) = (%d, %v), want (4, io.EOF)", n, err)
	}
	if string(partial[:n]) != "efgh" {
		t.Fatalf("data = %q, want efgh", partial[:n])
	}
}

func TestReadAtPastPieceEndFromStagingReturnsEOF(t *testing.T) {
	const pieceLength = 8
	store, _ := testStore(t, 1<<20)
	_, piece := openPiece(t, store, metainfo.Hash{8}, pieceLength)
	if _, err := piece.WriteAt([]byte("abcdefgh"), 0); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
	buf := make([]byte, 12)
	n, err := piece.ReadAt(buf, 4)
	if n != 4 || !errors.Is(err, io.EOF) {
		t.Fatalf("staging ReadAt = (%d, %v), want (4, io.EOF)", n, err)
	}
	if string(buf[:n]) != "efgh" {
		t.Fatalf("staging data = %q, want efgh", buf[:n])
	}
}

// TestReadAtConcurrentWithWriteAt drives readers and a writer over one piece at
// the same time. ReadAt copies the staging window under the store lock, so this
// pairing is synchronized; when stagingBytes handed the buffer out instead, the
// copy raced the writer on the same backing array and the race detector
// reported it here.
func TestReadAtConcurrentWithWriteAt(t *testing.T) {
	const pieceLength = 64
	store, _ := testStore(t, 1<<20)
	_, piece := openPiece(t, store, metainfo.Hash{9}, pieceLength)

	chunk := bytes.Repeat([]byte("w"), 16)
	fill := func() {
		for off := int64(0); off < pieceLength; off += int64(len(chunk)) {
			if _, err := piece.WriteAt(chunk, off); err != nil {
				t.Errorf("WriteAt: %v", err)
				return
			}
		}
	}
	// Give the piece a staging buffer first. The test is about the read copy
	// racing the writer, not about the state before the first write: with no
	// buffer at all a read correctly reports the piece as missing.
	fill()

	done := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			fill()
		}
		close(done)
	}()

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, pieceLength)
			for {
				select {
				case <-done:
					return
				default:
				}
				if n, err := piece.ReadAt(buf, 0); n != pieceLength || err != nil {
					t.Errorf("ReadAt = (%d, %v), want (%d, nil)", n, err, pieceLength)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestStagingReadRejectsUnreceivedWindows pins the contract that keeps a
// streaming read honest: a window that includes bytes a peer has not delivered
// yet reports the piece as missing. Returning the zero fill instead let
// anacrolix's reader copy unwritten bytes into the file.
func TestMarkCompleteCannotPromoteAStaleStagingGeneration(t *testing.T) {
	const pieceLength = 8
	store, c := testStore(t, 1<<20)
	hash := metainfo.Hash{12}
	key, first := openPiece(t, store, hash, pieceLength)
	_, second := openPiece(t, store, hash, pieceLength)

	if _, err := first.WriteAt([]byte("verified"), 0); err != nil {
		t.Fatalf("first WriteAt: %v", err)
	}
	hashPiece(t, first, int64(pieceLength))
	if err := first.MarkComplete(); err != nil {
		t.Fatalf("first MarkComplete: %v", err)
	}
	if _, ok := c.Get(key); !ok {
		t.Fatal("first generation was not promoted")
	}

	// A new PieceImpl starts a new download generation and invalidates the old
	// resident value before its replacement arrives.
	if _, err := second.WriteAt([]byte("corrupt!"), 0); err != nil {
		t.Fatalf("second WriteAt: %v", err)
	}
	hashPiece(t, second, int64(pieceLength))
	completeDone := make(chan error, 1)
	go func() { completeDone <- first.MarkComplete() }()
	if err := <-completeDone; err == nil {
		t.Fatal("stale PieceImpl promoted a newer staging generation")
	}
	if c.Has(key) {
		t.Fatal("stale completion restored the old resident value")
	}
	if err := second.MarkComplete(); err != nil {
		t.Fatalf("second MarkComplete: %v", err)
	}
	got, ok := c.Get(key)
	if !ok || string(got) != "corrupt!" {
		t.Fatalf("resident generation = (%q, %t), want corrupt!", got, ok)
	}
}

func TestFreshPieceImplsKeepObservedEpoch(t *testing.T) {
	const pieceLength = 8
	store, c := testStore(t, 1<<20)
	hash := metainfo.Hash{14}
	info := singlePieceInfo(pieceLength)
	impl, err := store.OpenTorrent(context.Background(), info, hash)
	if err != nil {
		t.Fatalf("OpenTorrent: %v", err)
	}
	newPiece := func() storage.PieceImpl {
		return impl.PieceWithHash(info.Piece(0), g.None[[]byte]())
	}

	// A arrives in chunks; the mark is deliberately delayed until after the
	// stale reader and replacement sequence below.
	writerA := newPiece()
	if _, err := writerA.WriteAt([]byte("veri"), 0); err != nil {
		t.Fatalf("writer A prefix: %v", err)
	}
	stale := newPiece() // observes epoch A before the hash completion
	if _, err := writerA.WriteAt([]byte("fied"), 4); err != nil {
		t.Fatalf("writer A suffix: %v", err)
	}
	hashA := newPiece()
	hashPiece(t, hashA, int64(pieceLength)) // the only verified token for A

	// The stale reader removes A. A new corrupt generation arrives, and an
	// ordinary streaming read observes B. That read must not manufacture a hash
	// token for B.
	if err := stale.MarkNotComplete(); err != nil {
		t.Fatalf("stale MarkNotComplete: %v", err)
	}
	writerB := newPiece()
	if _, err := writerB.WriteAt([]byte("corrupt!"), 0); err != nil {
		t.Fatalf("writer B: %v", err)
	}
	ordinaryB := newPiece()
	readB := make([]byte, pieceLength)
	if n, err := ordinaryB.ReadAt(readB, 0); n != pieceLength || err != nil || string(readB) != "corrupt!" {
		t.Fatalf("ordinary B read = (%d, %v, %q)", n, err, readB)
	}
	// This is the same fresh storage object creation point used by
	// pieceHashed immediately before it calls MarkComplete.
	freshCompleteA := newPiece()
	if err := freshCompleteA.MarkComplete(); err == nil {
		t.Fatal("fresh MarkComplete for A promoted ordinary-read B")
	}
	if c.Has(cache.Key{Torrent: hash.HexString(), Piece: 0}) {
		t.Fatal("unverified B generation entered the cache")
	}

	// B can only become resident after its own actual hash WriteTo issues a new
	// token.
	freshHashB := newPiece()
	hashPiece(t, freshHashB, int64(pieceLength))
	if err := newPiece().MarkComplete(); err != nil {
		t.Fatalf("fresh MarkComplete B: %v", err)
	}
	got, ok := c.Get(cache.Key{Torrent: hash.HexString(), Piece: 0})
	if !ok || string(got) != "corrupt!" {
		t.Fatalf("verified B resident = (%q, %t), want corrupt!", got, ok)
	}
}

func TestResidentReadCannotAuthorizeDifferentStagingGeneration(t *testing.T) {
	const pieceLength = 8
	store, c := testStore(t, 1<<20)
	hash := metainfo.Hash{13}
	key, piece := openPiece(t, store, hash, pieceLength)
	if _, err := piece.WriteAt([]byte("verified"), 0); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
	hashPiece(t, piece, int64(pieceLength))
	if err := piece.MarkComplete(); err != nil {
		t.Fatalf("MarkComplete: %v", err)
	}

	// A normal resident read happens before a replacement staging generation
	// starts. It must not authorize that replacement's MarkComplete.
	resident := make([]byte, pieceLength)
	if n, err := piece.ReadAt(resident, 0); n != pieceLength || err != nil || string(resident) != "verified" {
		t.Fatalf("resident read = (%d, %v, %q)", n, err, resident)
	}
	if _, err := piece.WriteAt([]byte("corrupt!"), 0); err != nil {
		t.Fatalf("replacement WriteAt: %v", err)
	}
	if err := piece.MarkComplete(); err == nil {
		t.Fatal("replacement was completed without a hash read of its generation")
	}
	if c.Has(key) {
		t.Fatal("replacement failure restored a resident value")
	}
}

func TestStagingReadRejectsUnreceivedWindows(t *testing.T) {
	const pieceLength = 8
	store, _ := testStore(t, 1<<20)
	_, piece := openPiece(t, store, metainfo.Hash{10}, pieceLength)

	// Only the second half has arrived.
	if _, err := piece.WriteAt([]byte("efgh"), 4); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}

	for _, tc := range []struct {
		name string
		off  int64
		size int64
	}{
		{name: "window covering the gap", off: 0, size: pieceLength},
		{name: "window ending in the gap", off: 0, size: 6},
		{name: "window straddling the boundary", off: 2, size: 4},
	} {
		buf := bytes.Repeat([]byte{'?'}, int(tc.size))
		n, err := piece.ReadAt(buf, tc.off)
		if n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("%s: ReadAt(%d, %d) = (%d, %v, %q), want (0, io.EOF)",
				tc.name, tc.off, tc.size, n, err, buf[:n])
		}
	}

	// A window fully inside the received range is still served before the hash
	// check promotes the piece.
	buf := make([]byte, 4)
	n, err := piece.ReadAt(buf, 4)
	if n != 4 || err != nil || string(buf[:n]) != "efgh" {
		t.Fatalf("received window = (%d, %v, %q), want (4, nil, efgh)", n, err, buf[:n])
	}
}

// TestStagingCoverageMergesChunks checks that out-of-order chunk arrival builds
// a coverage map a read can trust, including adjacent and overlapping writes.
func TestStagingCoverageMergesChunks(t *testing.T) {
	const pieceLength = 16
	store, _ := testStore(t, 1<<20)
	_, piece := openPiece(t, store, metainfo.Hash{11}, pieceLength)

	writes := []struct {
		off  int64
		data string
	}{
		{off: 8, data: "ijklmnop"}, // the tail arrives first
		{off: 0, data: "abcdefgh"}, // then the head, adjacent to the tail
	}
	for _, w := range writes {
		if _, err := piece.WriteAt([]byte(w.data), w.off); err != nil {
			t.Fatalf("WriteAt(%d): %v", w.off, err)
		}
	}

	buf := make([]byte, pieceLength)
	n, err := piece.ReadAt(buf, 0)
	if n != pieceLength || err != nil || string(buf[:n]) != "abcdefghijklmnop" {
		t.Fatalf("merged coverage read = (%d, %v, %q), want the whole piece", n, err, buf[:n])
	}
}

func TestWriteAtOutsidePieceIsRejected(t *testing.T) {
	store, _ := testStore(t, 1<<20)
	_, piece := openPiece(t, store, metainfo.Hash{5}, 8)
	if _, err := piece.WriteAt([]byte("toolong!!"), 0); err == nil {
		t.Fatal("WriteAt accepted a write past the piece length")
	}
}

func TestCloseDropsStaging(t *testing.T) {
	store, _ := testStore(t, 1<<20)
	_, piece := openPiece(t, store, metainfo.Hash{6}, 4)
	if _, err := piece.WriteAt([]byte("data"), 0); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := piece.WriteAt([]byte("data"), 0); err == nil {
		t.Fatal("WriteAt after Close succeeded")
	}
}

// TestStorePerTorrentCloseDropsStaging proves a dropped torrent leaves no
// staging bookkeeping behind, while another torrent's staging is untouched and
// verified resident data survives in the cache.
// TestCloseTorrentDrainsConcurrentPromotion ensures cache invalidation cannot
// race a verified promotion from the torrent lifetime being torn down.
func TestCloseTorrentDrainsConcurrentPromotion(t *testing.T) {
	const pieceLength = 8
	store, c := testStore(t, 1<<20)
	hash := metainfo.Hash{15}
	_, piece := openPiece(t, store, hash, pieceLength)
	if _, err := piece.WriteAt([]byte("verified"), 0); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}
	hashPiece(t, piece, pieceLength)

	completeDone := make(chan error, 1)
	go func() { completeDone <- piece.MarkComplete() }()
	closedDone := make(chan struct{})
	go func() {
		store.CloseTorrent(hash.HexString())
		c.InvalidateTorrent(hash.HexString())
		close(closedDone)
	}()
	select {
	case <-closedDone:
	case <-time.After(time.Second):
		t.Fatal("CloseTorrent did not drain the concurrent promotion")
	}
	if err := <-completeDone; err != nil && !errors.Is(err, errTorrentClosed) {
		t.Fatalf("concurrent MarkComplete: %v", err)
	}
	if c.Has(cache.Key{Torrent: hash.HexString(), Piece: 0}) {
		t.Fatal("late promotion repopulated the invalidated torrent cache")
	}
	if err := piece.MarkComplete(); !errors.Is(err, errTorrentClosed) {
		t.Fatalf("MarkComplete after CloseTorrent = %v, want errTorrentClosed", err)
	}
}

// TestMarkNotCompleteCannotDeleteReopenedLifetime pauses an old callback while
// it owns Store.mu, then proves close/reopen cannot publish a new cache value
// until that callback has finished its removal.
func TestMarkNotCompleteCannotDeleteReopenedLifetime(t *testing.T) {
	const pieceLength = 8
	store, c := testStore(t, 1<<20)
	defer func() { _ = store.Close() }()
	hash := metainfo.Hash{16}
	info := singlePieceInfo(pieceLength)
	oldTorrent, err := store.OpenTorrent(context.Background(), info, hash)
	if err != nil {
		t.Fatalf("OpenTorrent(old): %v", err)
	}
	oldPiece := oldTorrent.PieceWithHash(info.Piece(0), g.None[[]byte]()).(*piece)
	if _, err := oldPiece.WriteAt([]byte("oldvalue"), 0); err != nil {
		t.Fatalf("old WriteAt: %v", err)
	}
	hashPiece(t, oldPiece, pieceLength)
	if err := oldPiece.MarkComplete(); err != nil {
		t.Fatalf("old MarkComplete: %v", err)
	}
	key := cache.Key{Torrent: hash.HexString(), Piece: 0}

	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHook := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHook()
	markDone := make(chan error, 1)
	go func() {
		markDone <- oldPiece.markNotComplete(func() {
			close(entered)
			<-release
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("old MarkNotComplete did not reach the removal barrier")
	}

	closeStarted := make(chan struct{})
	closeDone := make(chan struct{})
	go func() {
		close(closeStarted)
		store.CloseTorrent(hash.HexString())
		c.InvalidateTorrent(hash.HexString())
		close(closeDone)
	}()
	<-closeStarted
	select {
	case <-closeDone:
		t.Fatal("CloseTorrent crossed an in-flight MarkNotComplete removal")
	case <-time.After(100 * time.Millisecond):
	}
	releaseHook()
	if err := <-markDone; err != nil {
		t.Fatalf("old MarkNotComplete: %v", err)
	}
	select {
	case <-closeDone:
	case <-time.After(time.Second):
		t.Fatal("CloseTorrent did not finish after MarkNotComplete")
	}

	newTorrent, err := store.OpenTorrent(context.Background(), info, hash)
	if err != nil {
		t.Fatalf("OpenTorrent(new): %v", err)
	}
	newPiece := newTorrent.PieceWithHash(info.Piece(0), g.None[[]byte]()).(*piece)
	if _, err := newPiece.WriteAt([]byte("newvalue"), 0); err != nil {
		t.Fatalf("new WriteAt: %v", err)
	}
	hashPiece(t, newPiece, pieceLength)
	if err := newPiece.MarkComplete(); err != nil {
		t.Fatalf("new MarkComplete: %v", err)
	}
	got, ok := c.Get(key)
	if !ok || string(got) != "newvalue" {
		t.Fatalf("new lifetime cache entry = (%q, %t), want newvalue", got, ok)
	}
}

func TestStorePerTorrentCloseDropsStaging(t *testing.T) {
	const pieceLength = 16
	store, c := testStore(t, 1<<20)

	firstInfo := singlePieceInfo(pieceLength)
	firstHash := metainfo.Hash{9}
	first, err := store.OpenTorrent(context.Background(), firstInfo, firstHash)
	if err != nil {
		t.Fatalf("OpenTorrent(first): %v", err)
	}
	firstPiece := first.PieceWithHash(firstInfo.Piece(0), g.None[[]byte]())

	secondInfo := singlePieceInfo(pieceLength)
	secondHash := metainfo.Hash{10}
	second, err := store.OpenTorrent(context.Background(), secondInfo, secondHash)
	if err != nil {
		t.Fatalf("OpenTorrent(second): %v", err)
	}
	if n, err := second.PieceWithHash(secondInfo.Piece(0), g.None[[]byte]()).WriteAt(make([]byte, pieceLength), 0); n != pieceLength || err != nil {
		t.Fatalf("WriteAt(second) = (%d, %v), want (%d, nil)", n, err, pieceLength)
	}
	if n, err := firstPiece.WriteAt(make([]byte, pieceLength), 0); n != pieceLength || err != nil {
		t.Fatalf("WriteAt(first) = (%d, %v), want (%d, nil)", n, err, pieceLength)
	}

	if stats := store.StagingStats(); stats.Pieces != 2 || stats.Bytes != 2*pieceLength {
		t.Fatalf("StagingStats = (%d pieces, %d bytes), want (2, %d)", stats.Pieces, stats.Bytes, 2*pieceLength)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("close first torrent: %v", err)
	}
	if stats := store.StagingStats(); stats.Pieces != 1 || stats.Bytes != pieceLength {
		t.Fatalf("StagingStats after closing one torrent = (%d pieces, %d bytes), want (1, %d)", stats.Pieces, stats.Bytes, pieceLength)
	}
	// Closing one torrent must not disturb another torrent's cache residency.
	c.Put(cache.Key{Torrent: firstHash.HexString(), Piece: 0}, make([]byte, pieceLength))
	if err := first.Close(); err != nil {
		t.Fatalf("second close of an already closed torrent: %v", err)
	}
	if !c.Has(cache.Key{Torrent: firstHash.HexString(), Piece: 0}) {
		t.Fatal("closing a torrent dropped verified resident data")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("store close: %v", err)
	}
	if stats := store.StagingStats(); stats.Pieces != 0 || stats.Bytes != 0 {
		t.Fatalf("StagingStats after store close = (%d, %d), want (0, 0)", stats.Pieces, stats.Bytes)
	}
}

// multiPieceInfo returns a single-file v1 info of pieces pieces of pieceLength
// bytes each, so a test can fill the staging set piece by piece.
func multiPieceInfo(pieceLength int64, pieces int) *metainfo.Info {
	return &metainfo.Info{
		Name:        "t",
		PieceLength: pieceLength,
		Files:       []metainfo.FileInfo{{Length: pieceLength * int64(pieces), Path: []string{"t"}}},
		Pieces:      make([]byte, pieces*sha1.Size),
	}
}

// TestStagingBudgetReclaimsTheBufferNobodyIsFeeding is the regression for the
// leak that cost the deployment its memory: a staged piece is dropped only when
// it completes, fails, or its torrent closes, so a download that stops being
// fed kept its buffer for the rest of the torrent's lifetime. A budget has to
// reclaim the buffer that has gone longest without a write, which is the one a
// stalled download owns, and leave the pieces a peer is feeding alone.
func TestStagingBudgetReclaimsTheBufferNobodyIsFeeding(t *testing.T) {
	const (
		pieceLength = 16
		staged      = 4
	)
	store := New(cache.New(1<<20), nil, WithStagingLimit(staged*pieceLength))
	info := multiPieceInfo(pieceLength, 8)
	impl, err := store.OpenTorrent(context.Background(), info, metainfo.Hash{7})
	if err != nil {
		t.Fatalf("OpenTorrent: %v", err)
	}
	pieceAt := func(index int) storage.PieceImpl {
		return impl.PieceWithHash(info.Piece(index), g.None[[]byte]())
	}
	write := func(index int, value byte) {
		t.Helper()
		if n, err := pieceAt(index).WriteAt(bytes.Repeat([]byte{value}, pieceLength), 0); n != pieceLength || err != nil {
			t.Fatalf("WriteAt(%d) = (%d, %v), want (%d, nil)", index, n, err, pieceLength)
		}
	}
	for index := 0; index < staged; index++ {
		write(index, byte('a'+index))
	}
	if stats := store.StagingStats(); stats.Pieces != staged || stats.Bytes != staged*pieceLength {
		t.Fatalf("staging = %+v, want %d buffers of %d bytes and nothing reclaimed", stats, staged, pieceLength)
	}

	// Refresh piece 0 so piece 1 becomes the stalest buffer, then stage one
	// more piece: the budget has to reclaim exactly that one.
	write(0, 'z')
	write(staged, 'e')

	stats := store.StagingStats()
	if stats.Pieces != staged || stats.Bytes != staged*pieceLength {
		t.Fatalf("staging after a reclaim = %+v, want %d buffers of %d bytes", stats, staged, pieceLength)
	}
	if stats.LimitBytes != staged*pieceLength {
		t.Fatalf("limit = %d, want %d", stats.LimitBytes, staged*pieceLength)
	}
	if stats.Dropped != 1 || stats.DroppedBytes != pieceLength {
		t.Fatalf("reclaimed = (%d, %d bytes), want (1, %d)", stats.Dropped, stats.DroppedBytes, pieceLength)
	}

	if _, err := pieceAt(1).ReadAt(make([]byte, pieceLength), 0); !errors.Is(err, io.EOF) {
		t.Fatalf("read of the reclaimed piece = %v, want io.EOF so anacrolix downloads it again", err)
	}
	for _, index := range []int{0, 2, 3, staged} {
		buf := make([]byte, pieceLength)
		if n, err := pieceAt(index).ReadAt(buf, 0); n != pieceLength || err != nil {
			t.Fatalf("read of the kept piece %d = (%d, %v), want (%d, nil)", index, n, err, pieceLength)
		}
		if buf[0] != byte('a'+index) && !(index == 0 && buf[0] == 'z') {
			t.Fatalf("read of piece %d returned %q, want its own content", index, buf[:1])
		}
	}
}

// TestStagingBudgetStagesAPieceLargerThanItself keeps a tight budget honest: a
// piece cannot be refused, because the read that needs it would stall. The
// budget bounds the memory parked on downloads nobody feeds, not correctness.
func TestStagingBudgetStagesAPieceLargerThanItself(t *testing.T) {
	const pieceLength = 64
	store := New(cache.New(1<<20), nil, WithStagingLimit(16))
	_, piece := openPiece(t, store, metainfo.Hash{3}, pieceLength)
	if n, err := piece.WriteAt(make([]byte, pieceLength), 0); n != pieceLength || err != nil {
		t.Fatalf("WriteAt = (%d, %v), want (%d, nil)", n, err, pieceLength)
	}
	stats := store.StagingStats()
	if stats.Pieces != 1 || stats.Bytes != pieceLength || stats.Dropped != 0 {
		t.Fatalf("staging = %+v, want the oversized piece staged without a reclaim", stats)
	}
}

// TestStagingAccountingFollowsPromotion checks the budget is reclaimed by the
// ordinary exits too, so it does not slowly shrink as pieces complete.
func TestStagingAccountingFollowsPromotion(t *testing.T) {
	const pieceLength = 32
	store := New(cache.New(1<<20), nil, WithStagingLimit(1<<10))

	key, piece := openPiece(t, store, metainfo.Hash{4}, pieceLength)
	if n, err := piece.WriteAt(make([]byte, pieceLength), 0); n != pieceLength || err != nil {
		t.Fatalf("WriteAt = (%d, %v), want (%d, nil)", n, err, pieceLength)
	}
	if stats := store.StagingStats(); stats.Bytes != pieceLength {
		t.Fatalf("staging = %+v, want %d bytes staged", stats, pieceLength)
	}
	hashPiece(t, piece, pieceLength)
	if err := piece.MarkComplete(); err != nil {
		t.Fatalf("MarkComplete: %v", err)
	}
	stats := store.StagingStats()
	if stats.Pieces != 0 || stats.Bytes != 0 {
		t.Fatalf("staging after promotion = %+v, want the buffer released", stats)
	}
	if !store.cache.Has(key) {
		t.Fatal("promotion did not leave the piece resident")
	}

	_, failed := openPiece(t, store, metainfo.Hash{5}, pieceLength)
	if n, err := failed.WriteAt(make([]byte, pieceLength), 0); n != pieceLength || err != nil {
		t.Fatalf("WriteAt = (%d, %v), want (%d, nil)", n, err, pieceLength)
	}
	if err := failed.MarkNotComplete(); err != nil {
		t.Fatalf("MarkNotComplete: %v", err)
	}
	if stats := store.StagingStats(); stats.Pieces != 0 || stats.Bytes != 0 {
		t.Fatalf("staging after a failed piece = %+v, want the buffer released", stats)
	}
}

// TestStagingIsUnboundedWithoutABudget keeps the constructor's default: a store
// built without a budget stages every piece, which is what the tests and any
// caller that does not care about the memory model rely on.
func TestStagingIsUnboundedWithoutABudget(t *testing.T) {
	const (
		pieceLength = 16
		pieces      = 8
	)
	store, _ := testStore(t, 1<<20)
	info := multiPieceInfo(pieceLength, pieces)
	impl, err := store.OpenTorrent(context.Background(), info, metainfo.Hash{6})
	if err != nil {
		t.Fatalf("OpenTorrent: %v", err)
	}
	for index := 0; index < pieces; index++ {
		piece := impl.PieceWithHash(info.Piece(index), g.None[[]byte]())
		if n, err := piece.WriteAt(make([]byte, pieceLength), 0); n != pieceLength || err != nil {
			t.Fatalf("WriteAt(%d) = (%d, %v), want (%d, nil)", index, n, err, pieceLength)
		}
	}
	stats := store.StagingStats()
	if stats.Pieces != pieces || stats.Bytes != pieces*pieceLength || stats.LimitBytes != 0 {
		t.Fatalf("staging = %+v, want %d unbounded buffers", stats, pieces)
	}
}
