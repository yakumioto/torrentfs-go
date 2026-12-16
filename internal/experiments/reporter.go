package experiments

import (
	"encoding/hex"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Reporter rewrites the "uploaded" parameter of HTTP(S) tracker announce
// requests according to the configured experiment mode, and records every
// announce it sees as ground truth.
//
// State is kept per info hash, so one torrent reports the same value to every
// tracker in its announce list:
//
//   - the first announce reports zero for the injection modes, matching the
//     session counter of a "started" event; baseline reports the real counter;
//   - inject adds rate*elapsed, deviated by a random factor in
//     [1-jitter, 1+jitter] and never negative, so the reported value is
//     monotonic and independent of real traffic;
//   - amplify adds multiplier*realDelta, where realDelta is the client's real
//     payload bytes sent since the previous announce; no real transfer means no
//     growth, which models a coupled cheater;
//   - the optional cap freezes the reported value once the ceiling is reached.
//
// The client's real counters are never modified; only the value written into
// the announce request changes.
//
// The same reporter owns the seeding claim experiment: for a torrent the
// operator claimed, the "left" parameter is replaced by zero when the seeding
// mode asks for it. The claim comes from a SeedingClaimSource, so the reporter
// never reads the session's torrent state directly.
type Reporter struct {
	recorder *Recorder
	// now is time.Now in production and a controllable clock in tests.
	now func() time.Time
	rng *rand.Rand

	mu                           sync.Mutex
	runtime                      RuntimeSettings
	seeding                      SeedingRuntimeSettings
	download                     DownloadRuntimeSettings
	claimSource                  SeedingClaimSource
	byHash                       map[string]*schedule
	startupReportedUploadedBytes int64
}

type schedule struct {
	lastAnnounceAt   time.Time
	lastRealUploaded int64
	reported         int64
	// Seeding claim facts recorded on the same announce.
	claimed      bool
	realLeft     int64
	reportedLeft int64
	// Download report facts recorded on the same announce.
	downloadMode       DownloadMode
	realDownloaded     int64
	reportedDownloaded int64
}

// ReportedState is one torrent's tracker-visible state at its last announce. It
// is the same-instant counterpart of the live real counter: comparing the two is
// what makes an over-report measurable. RealUploadedAtAnnounce is the real
// payload counter when that announce was sent, so the pending bytes uploaded
// since then are not yet reflected in ReportedBytes.
type ReportedState struct {
	ReportedBytes          int64
	RealUploadedAtAnnounce int64
	LastAnnounceAt         time.Time
}

// NewReporter builds a mode-aware reporter. The caller validates settings with
// SettingsFrom first. recorder may be nil.
func NewReporter(settings Settings, recorder *Recorder) *Reporter {
	return &Reporter{
		recorder: recorder,
		now:      time.Now,
		rng:      rand.New(rand.NewSource(settings.Seed)),
		runtime:  settings.RuntimeSettings,
		seeding:  DefaultSeedingSettings(),
		download: DefaultDownloadSettings(),
		byHash:   make(map[string]*schedule),
	}
}

// UpdateRuntime applies validated runtime settings to every later announce.
// The caller is expected to normalize the value first; an invalid value is
// ignored rather than partially applied.
func (r *Reporter) UpdateRuntime(settings RuntimeSettings) {
	normalized, err := NormalizeRuntimeSettings(settings)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runtime = normalized
}

// RuntimeSettings returns the runtime settings currently in force.
func (r *Reporter) RuntimeSettings() RuntimeSettings {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runtime
}

// SetSeedingRuntime applies validated seeding claim settings to every later
// announce. An invalid value is ignored rather than partially applied.
func (r *Reporter) SetSeedingRuntime(settings SeedingRuntimeSettings) {
	normalized, err := NormalizeSeedingRuntimeSettings(settings)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seeding = normalized
}

// SeedingRuntimeSettings returns the seeding claim settings currently in force.
func (r *Reporter) SeedingRuntimeSettings() SeedingRuntimeSettings {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seeding
}

// SetDownloadRuntime applies validated download report settings to every later
// announce. An invalid value is ignored rather than partially applied.
func (r *Reporter) SetDownloadRuntime(settings DownloadRuntimeSettings) {
	normalized, err := NormalizeDownloadRuntimeSettings(settings)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.download = normalized
}

// DownloadRuntimeSettings returns the download report settings currently in
// force.
func (r *Reporter) DownloadRuntimeSettings() DownloadRuntimeSettings {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.download
}

// DownloadStates returns the download report state per torrent, keyed by hex
// info hash. It includes torrents that have announced at least once in this
// process.
func (r *Reporter) DownloadStates() map[string]DownloadState {
	r.mu.Lock()
	defer r.mu.Unlock()
	states := make(map[string]DownloadState, len(r.byHash))
	for infoHash, entry := range r.byHash {
		if entry.lastAnnounceAt.IsZero() {
			continue
		}
		states[infoHashHex(infoHash)] = DownloadState{
			Mode:                         entry.downloadMode,
			ReportedDownloaded:           entry.reportedDownloaded,
			RealDownloadedAtLastAnnounce: entry.realDownloaded,
			LastAnnounceAt:               entry.lastAnnounceAt,
		}
	}
	return states
}

// SetSeedingClaimSource installs the source the reporter asks about claims. A
// nil source is valid and means no torrent is claimed.
func (r *Reporter) SetSeedingClaimSource(source SeedingClaimSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claimSource = source
}

// SeedingStates returns the seeding claim state per torrent, keyed by hex info
// hash. It includes every torrent that announced at least once in this process,
// claimed or not, so the real remaining bytes stay visible next to the claim.
func (r *Reporter) SeedingStates() map[string]SeedingState {
	r.mu.Lock()
	defer r.mu.Unlock()
	states := make(map[string]SeedingState, len(r.byHash))
	for infoHash, entry := range r.byHash {
		if entry.lastAnnounceAt.IsZero() {
			continue
		}
		states[infoHashHex(infoHash)] = SeedingState{
			Claimed:        entry.claimed,
			RealLeft:       entry.realLeft,
			ReportedLeft:   entry.reportedLeft,
			LastAnnounceAt: entry.lastAnnounceAt,
		}
	}
	return states
}

// ReportedStates returns the tracker-visible upload state per torrent, keyed by
// hex info hash. It includes torrents that have announced at least once in this
// process.
func (r *Reporter) ReportedStates() map[string]ReportedState {
	r.mu.Lock()
	defer r.mu.Unlock()
	states := make(map[string]ReportedState, len(r.byHash))
	for infoHash, schedule := range r.byHash {
		states[infoHashHex(infoHash)] = ReportedState{
			ReportedBytes:          schedule.reported,
			RealUploadedAtAnnounce: schedule.lastRealUploaded,
			LastAnnounceAt:         schedule.lastAnnounceAt,
		}
	}
	return states
}

// StartupReportedUploadedBytes returns the sum of each hash's first reported
// value and subsequent positive reported increments observed by Director. Equal
// cumulative values sent to multiple trackers count once; decreases never deduct
// bytes. The counter is in-memory, includes deleted torrents, and resets with a
// new Reporter. It measures HTTP(S) announce reports, not tracker-confirmed credit.
func (r *Reporter) StartupReportedUploadedBytes() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.startupReportedUploadedBytes
}

// Director is the hook installed through
// session.WithAnnounceRequestDirector. It rewrites only the "uploaded" and
// "left" query parameters and leaves every other parameter, including its
// original encoding, untouched, because private trackers may require an exact
// passkey query. Baseline modes leave the request unchanged but still record
// ground truth.
func (r *Reporter) Director(request *http.Request) error {
	if r == nil || request == nil || request.URL == nil {
		return nil
	}
	rawQuery := request.URL.RawQuery
	if _, _, ok := lastQueryParam(rawQuery, "uploaded"); !ok {
		// Not an announce request, or a client variant without the parameter:
		// leave it alone rather than guessing.
		return nil
	}
	infoHash, ok := rawQueryValue(rawQuery, "info_hash")
	if !ok {
		return nil
	}
	realUploaded := parseIntParam(rawQuery, "uploaded")
	realDownloaded := parseIntParam(rawQuery, "downloaded")
	realLeft := parseIntParam(rawQuery, "left")
	event := stringParam(rawQuery, "event")

	reported, realDelta, reportedDelta, mode := r.report(infoHash, realUploaded)
	reportedDownloaded, downloadMode := r.downloadReport(infoHash, realDownloaded)
	claimed, seedingMode, reportedLeft := r.seedingReport(infoHash, realLeft)
	if reportedLeft != realLeft {
		if valueStart, valueEnd, ok := lastQueryParam(rawQuery, "left"); ok {
			rawQuery = rawQuery[:valueStart] + strconv.FormatInt(reportedLeft, 10) + rawQuery[valueEnd:]
		} else {
			// The claim has nothing to replace, so the announce keeps whatever
			// the client sent and the record reflects it.
			reportedLeft = realLeft
		}
	}
	if mode != ModeBaseline {
		// The offsets are resolved again after the left rewrite, which may have
		// moved every parameter behind it.
		if valueStart, valueEnd, ok := lastQueryParam(rawQuery, "uploaded"); ok {
			rawQuery = rawQuery[:valueStart] + strconv.FormatInt(reported, 10) + rawQuery[valueEnd:]
		}
	}
	if downloadMode != DownloadModeBaseline {
		if valueStart, valueEnd, ok := lastQueryParam(rawQuery, "downloaded"); ok {
			rawQuery = rawQuery[:valueStart] + strconv.FormatInt(reportedDownloaded, 10) + rawQuery[valueEnd:]
		}
	}
	request.URL.RawQuery = rawQuery
	r.recorder.WriteAnnounce(AnnounceRecord{
		Time:               r.now(),
		InfoHash:           infoHashHex(infoHash),
		Tracker:            request.URL.Host,
		Event:              event,
		Mode:               mode,
		SeedingMode:        seedingMode,
		SeedingClaimed:     claimed,
		DownloadMode:       downloadMode,
		RealUploaded:       realUploaded,
		RealDownloaded:     realDownloaded,
		ReportedDownloaded: reportedDownloaded,
		Left:               realLeft,
		ReportedLeft:       reportedLeft,
		RealDelta:          realDelta,
		ReportedUploaded:   reported,
		ReportedDelta:      reportedDelta,
	})
	return nil
}

// downloadReport decides what one announce reports for "downloaded". The
// reported value is the real cumulative counter scaled by the configured
// ratio: the mapping is stateless and therefore monotonic within a process and
// consistent across restarts, because the real counter is cumulative too. The
// real value is recorded in every mode.
func (r *Reporter) downloadReport(infoHash string, realDownloaded int64) (reported int64, mode DownloadMode) {
	r.mu.Lock()
	defer r.mu.Unlock()
	mode = r.download.Mode
	reported = realDownloaded
	if mode == DownloadModeUnderreport {
		reported = int64(math.Round(float64(realDownloaded) * r.download.Ratio))
	}
	entry := r.scheduleLocked(infoHash)
	entry.downloadMode = mode
	entry.realDownloaded = realDownloaded
	entry.reportedDownloaded = reported
	return reported, mode
}

// seedingReport decides what one announce reports about the seeding claim. It
// returns the claim in force, the mode that read it, and the remaining bytes the
// announce actually reports. A claimed torrent is rewritten only in claim mode,
// and only when the client really had bytes left: a torrent that already reports
// zero keeps its own value, so the rewrite never invents a claim the announce
// did not already make.
func (r *Reporter) seedingReport(infoHash string, realLeft int64) (claimed bool, mode SeedingMode, reportedLeft int64) {
	r.mu.Lock()
	mode = r.seeding.Mode
	source := r.claimSource
	r.mu.Unlock()

	// The source is asked without the reporter lock. A session answers it from
	// its own state, and holding both locks would order them in both directions.
	claimed = source != nil && source.ClaimedSeeding(infoHashHex(infoHash))
	reportedLeft = realLeft
	if mode == SeedingModeClaim && claimed && realLeft > 0 {
		reportedLeft = 0
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	entry := r.scheduleLocked(infoHash)
	entry.claimed = claimed
	entry.realLeft = realLeft
	entry.reportedLeft = reportedLeft
	return claimed, mode, reportedLeft
}

// scheduleLocked returns the per-hash entry, creating it when the torrent has
// not been seen yet. The zero LastAnnounceAt marks an entry that has no announce
// behind it yet.
func (r *Reporter) scheduleLocked(infoHash string) *schedule {
	entry := r.byHash[infoHash]
	if entry == nil {
		entry = &schedule{}
		r.byHash[infoHash] = entry
	}
	return entry
}

// report advances one torrent's schedule and returns the reported cumulative
// upload, the real and reported deltas, and the mode that produced the value.
func (r *Reporter) report(infoHash string, realUploaded int64) (reported, realDelta, reportedDelta int64, mode Mode) {
	r.mu.Lock()
	defer r.mu.Unlock()

	mode = r.runtime.Mode
	now := r.now()
	current := r.scheduleLocked(infoHash)
	if current.lastAnnounceAt.IsZero() {
		// First announce in this process: every mode starts from the same place,
		// which is what the seeding claim records too.
		current.lastAnnounceAt = now
		current.lastRealUploaded = realUploaded
		if mode == ModeBaseline {
			current.reported = realUploaded
		}
		if current.reported > 0 {
			r.startupReportedUploadedBytes += current.reported
		}
		return current.reported, 0, 0, mode
	}

	realDelta = realUploaded - current.lastRealUploaded
	current.lastRealUploaded = realUploaded
	elapsed := now.Sub(current.lastAnnounceAt).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}
	current.lastAnnounceAt = now

	previous := current.reported
	switch mode {
	case ModeBaseline:
		// The request is passed through unchanged; the stored reported value
		// tracks the real counter so the management API can still show it.
		current.reported = realUploaded
	case ModeInject:
		current.reported += r.jittered(r.runtime.RateBytesPerSecond * elapsed)
	case ModeAmplify:
		if realDelta > 0 {
			current.reported += r.jittered(float64(realDelta) * r.runtime.Multiplier)
		}
	}
	if mode != ModeBaseline {
		if capBytes := r.runtime.CapBytes; capBytes > 0 && current.reported > capBytes {
			current.reported = capBytes
		}
	}
	reportedDelta = current.reported - previous
	if reportedDelta > 0 {
		r.startupReportedUploadedBytes += reportedDelta
	}
	return current.reported, realDelta, reportedDelta, mode
}

// jittered applies the configured random deviation to a nominal increment and
// returns it as a non-negative number of bytes.
func (r *Reporter) jittered(nominal float64) int64 {
	if nominal <= 0 {
		return 0
	}
	increment := nominal * (1 + r.runtime.JitterFraction*(2*r.rng.Float64()-1))
	if increment < 0 {
		return 0
	}
	return int64(math.Round(increment))
}

// infoHashHex renders the decoded 20-byte info hash as hex for the log.
func infoHashHex(infoHash string) string {
	return hex.EncodeToString([]byte(infoHash))
}

// parseIntParam decodes an integer query parameter, returning zero when it is
// absent or malformed.
func parseIntParam(rawQuery, key string) int64 {
	value, ok := rawQueryValue(rawQuery, key)
	if !ok {
		return 0
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return parsed
}

// stringParam decodes a query parameter, returning an empty string when it is
// absent or malformed.
func stringParam(rawQuery, key string) string {
	value, ok := rawQueryValue(rawQuery, key)
	if !ok {
		return ""
	}
	return value
}

// lastQueryParam returns the byte range of the last value for key in a raw
// query string. Announce parameters are appended after any query already
// present in the tracker URL, so the last occurrence is the client's.
func lastQueryParam(rawQuery, key string) (valueStart, valueEnd int, ok bool) {
	for offset := 0; offset <= len(rawQuery); {
		partEnd := len(rawQuery)
		if next := strings.IndexByte(rawQuery[offset:], '&'); next >= 0 {
			partEnd = offset + next
		}
		part := rawQuery[offset:partEnd]
		if equals := strings.IndexByte(part, '='); equals >= 0 && part[:equals] == key {
			valueStart = offset + equals + 1
			valueEnd = partEnd
			ok = true
		}
		if partEnd == len(rawQuery) {
			break
		}
		offset = partEnd + 1
	}
	return valueStart, valueEnd, ok
}

// rawQueryValue decodes the last value for key, or reports that it is absent.
func rawQueryValue(rawQuery, key string) (string, bool) {
	valueStart, valueEnd, ok := lastQueryParam(rawQuery, key)
	if !ok {
		return "", false
	}
	value, err := url.QueryUnescape(rawQuery[valueStart:valueEnd])
	if err != nil {
		return "", false
	}
	return value, true
}
