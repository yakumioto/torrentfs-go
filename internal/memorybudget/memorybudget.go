// Package memorybudget derives the process-wide memory plan that keeps the
// resident piece payload, the in-flight piece buffers and the Go heap inside
// one number.
//
// The piece cache is the largest memory consumer, but the configured capacity
// was never a promise about the process. Two measured facts broke it: the
// runtime's default GOGC=100 lets the live heap double before a collection
// runs, so a resident payload of a gigabyte settled at 1.8 gigabytes of heap
// and 2.07 times its own size of resident memory; and a piece that is being
// downloaded holds a staging buffer the cache does not account for. A
// deployment configured for an 8 GiB capacity therefore reached 14 GiB of
// resident memory and was killed by the kernel out-of-memory killer.
//
// Derive keeps the operator's one knob and turns it into the three numbers the
// process needs: the resident payload the cache actually settles at, the byte
// budget for staging buffers, and the heap limit the runtime is given, which
// is what replaces the doubling with a bounded headroom.
package memorybudget

import (
	"io"
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/yakumioto/torrentfs-go/internal/cache"
)

const (
	// heapHeadroomNumerator over heapHeadroomDenominator is the headroom kept
	// above the resident payload: a fifth of it, so the heap limit is 1.2 times
	// the payload.
	//
	// Without a limit the heap settled at twice the resident payload, because
	// GOGC=100 collects only after the heap doubles. The lab measured 2.07
	// times the payload of resident memory (1 GiB payload and 1035 MiB
	// resident without read traffic, 1821 MiB under read churn) and confirmed
	// that a limit a fifth above the payload holds a 1.75 GiB payload at
	// 2523 MiB resident. The headroom cannot go much below this: a limit that
	// sits on top of the live heap leaves the collector no room to finish a
	// cycle, and it thrashes instead.
	heapHeadroomNumerator   int64 = 1
	heapHeadroomDenominator int64 = 5

	// fixedOverheadBytes is the part of the heap that does not scale with the
	// payload: the client's per-torrent bookkeeping, peer connection buffers
	// and prefetch windows. It measured about 1 GiB on a 108-torrent
	// deployment. A quarter of that is reserved here, because the rest of the
	// measurement mixes in eviction traffic that does not survive a
	// collection.
	fixedOverheadBytes int64 = 256 << 20

	// stagingFractionDenominator divides the configured capacity into the
	// staging budget: an eighth of the payload.
	stagingFractionDenominator int64 = 8

	// stagingLowBytes and stagingHighBytes clamp the staging budget. The low
	// mark keeps a small cache able to stage a piece at all; the high mark
	// keeps a large cache from parking gigabytes of half-downloaded pieces
	// that nobody reads.
	stagingLowBytes  int64 = 32 << 20
	stagingHighBytes int64 = 256 << 20
)

// Plan is the derived memory plan of one process.
type Plan struct {
	// CacheHighWaterBytes is the resident payload the piece cache settles at.
	// The cache stops admitting at its high-water mark and evicts down to its
	// low-water mark, so the live payload stays below this number.
	CacheHighWaterBytes int64
	// StagingBytes is the byte budget for the buffers of in-flight pieces.
	// Staging is reclaimed least-recently-written first, so a workload that
	// only reads never holds this much.
	StagingBytes int64
	// HeapLimitBytes is where the garbage collector is told to hold the Go
	// heap: the payload, its headroom, the staging budget and the fixed
	// overhead.
	HeapLimitBytes int64
}

// Derive returns the plan for a cache created with capacity bytes of payload.
//
// The result is a pure function of the capacity, so a configuration page can
// show the same numbers a start would install, and a test can assert them
// without a running process.
func Derive(capacity int64) Plan {
	if capacity <= 0 {
		capacity = 1
	}
	payload := cache.HighWater(capacity)
	staging := capacity / stagingFractionDenominator
	staging = min(max(staging, stagingLowBytes), stagingHighBytes)
	// A piece can be as large as the whole capacity, and a piece that is
	// downloading needs a buffer for its full length even when that exceeds
	// the budget. Keeping the budget under the capacity would make that case
	// the norm instead of the exception.
	staging = min(staging, capacity)
	headroom := payload * heapHeadroomNumerator / heapHeadroomDenominator
	return Plan{
		CacheHighWaterBytes: payload,
		StagingBytes:        staging,
		HeapLimitBytes:      payload + headroom + staging + fixedOverheadBytes,
	}
}

// Apply tells the runtime where to hold the Go heap and returns the limit that
// was in force, so a caller can restore it.
//
// The limit is a soft ceiling: the runtime keeps the heap below it by
// collecting more often rather than by refusing an allocation, so a plan that
// is too tight costs collector cycles instead of failing a read.
func (p Plan) Apply() int64 {
	return debug.SetMemoryLimit(p.HeapLimitBytes)
}

// Overrun reports how many bytes the plan exceeds available by, or zero when it
// fits. available is the memory this process may use, as Available reports it.
func (p Plan) Overrun(available int64) int64 {
	if available <= 0 || p.HeapLimitBytes <= available {
		return 0
	}
	return p.HeapLimitBytes - available
}

// SuggestCapacity returns the largest cache capacity whose plan fits available
// bytes, or zero when not even the smallest capacity fits. A warning that names
// a capacity is actionable; one that only says the configuration is too large
// is not.
func SuggestCapacity(available int64) int64 {
	if available <= 0 {
		return 0
	}
	const largestCapacity int64 = 1 << 50
	if Derive(largestCapacity).HeapLimitBytes <= available {
		return largestCapacity
	}
	low, high := int64(0), largestCapacity
	for low < high {
		middle := low + (high-low+1)/2
		if Derive(middle).HeapLimitBytes <= available {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return low
}

// LogValue renders the plan as one structured log field, so a start records
// the numbers it installed instead of leaving them implicit.
func (p Plan) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int64("cache_high_water_bytes", p.CacheHighWaterBytes),
		slog.Int64("staging_bytes", p.StagingBytes),
		slog.Int64("heap_limit_bytes", p.HeapLimitBytes),
	)
}

// Available reports the memory this process may use: the smaller of the cgroup
// memory limit, when the process runs in a limited cgroup, and the memory the
// kernel reports available for new allocations. ok is false when neither can
// be read, which happens on a host without /proc and without cgroup limits.
func Available() (int64, bool) {
	cgroupLimit, cgroupOK := readCgroupLimit()
	hostAvailable, hostOK := readHostAvailable()
	return pickAvailable(cgroupLimit, cgroupOK, hostAvailable, hostOK)
}

// pickAvailable returns the tighter of the two bounds that could be read.
func pickAvailable(cgroupLimit int64, cgroupOK bool, hostAvailable int64, hostOK bool) (int64, bool) {
	switch {
	case cgroupOK && hostOK:
		return min(cgroupLimit, hostAvailable), true
	case cgroupOK:
		return cgroupLimit, true
	case hostOK:
		return hostAvailable, true
	default:
		return 0, false
	}
}

// readCgroupLimit reads the memory limit of the cgroup the process runs in.
// Version 2 states it as a single file; version 1 states it as a page-aligned
// byte count whose largest values mean "no limit".
func readCgroupLimit() (int64, bool) {
	for _, path := range []string{
		"/sys/fs/cgroup/memory.max",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes",
	} {
		content, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if limit, ok := parseCgroupLimit(string(content)); ok {
			return limit, true
		}
	}
	return 0, false
}

// parseCgroupLimit parses the content of a cgroup memory limit file. An
// unlimited cgroup reports "max" on version 2 and an enormous byte count on
// version 1; both mean the host total is the only bound that applies.
func parseCgroupLimit(content string) (int64, bool) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || trimmed == "max" {
		return 0, false
	}
	limit, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || limit <= 0 {
		return 0, false
	}
	// Version 1 expresses "no limit" as the largest page-aligned value it can
	// hold, which is within a factor of two of the maximum int64. Anything
	// that large is not a bound anybody chose.
	if limit >= math.MaxInt64/2 {
		return 0, false
	}
	return limit, true
}

// readHostAvailable reads the memory the kernel reports available on the host.
// MemAvailable is the estimate new allocations can use without swapping; the
// free count alone ignores reclaimable page cache and understates a Linux
// host by most of its memory.
func readHostAvailable() (int64, bool) {
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(file)
	if err != nil {
		return 0, false
	}
	return parseMeminfoAvailable(string(content))
}

// parseMeminfoAvailable reads MemAvailable out of the content of
// /proc/meminfo. The value is stated in kibibytes.
func parseMeminfoAvailable(content string) (int64, bool) {
	for _, line := range strings.Split(content, "\n") {
		value, found := strings.CutPrefix(strings.TrimSpace(line), "MemAvailable:")
		if !found {
			continue
		}
		fields := strings.Fields(value)
		if len(fields) == 0 {
			return 0, false
		}
		kibibytes, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || kibibytes <= 0 || kibibytes > math.MaxInt64/(1<<10) {
			return 0, false
		}
		return kibibytes << 10, true
	}
	return 0, false
}
