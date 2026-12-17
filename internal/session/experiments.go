package session

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/yakumioto/torrentfs-go/internal/config"
	"github.com/yakumioto/torrentfs-go/internal/experiments"
)

// The experiment is always on: it has no enable/disable state and persists no
// settings of its own. The [experiments.upload] configuration owns the values,
// the configuration page hot-applies the runtime ones, and the startup
// migration imports a retired .metadata/lab_settings.json sidecar.

var (
	// ErrInvalidExperimentSettings reports a value that violates the experiment
	// contract. The wrapped cause names the offending field.
	ErrInvalidExperimentSettings = errors.New("session: invalid experiment settings")
)

// ExperimentSettings is the runtime-tunable part of the experiment, exposed by the
// management API and applied by the configuration page.
type ExperimentSettings = experiments.RuntimeSettings

// experimentState is the session-owned experiment. It is always present.
type experimentState struct {
	// settings holds the values that are fixed for this process.
	settings experiments.Settings
	reporter *experiments.Reporter
	recorder *experiments.Recorder
}

// WithExperiment sets the experiment settings the session starts with. The
// experiment itself is always on; without the option the session starts in the
// baseline arm.
func WithExperiment(settings experiments.Settings) Option {
	return func(options *sessionOptions) {
		settings := settings
		options.experimentSettings = &settings
	}
}

// WithSeedingExperiment sets the seeding claim experiment settings the session
// starts with. The experiment itself is always on; without the option the
// session starts in the baseline arm, which records claims without acting on
// them.
func WithSeedingExperiment(settings experiments.SeedingRuntimeSettings) Option {
	return func(options *sessionOptions) {
		settings := settings
		options.seedingSettings = &settings
	}
}

// WithDownloadExperiment sets the download report experiment settings the
// session starts with. The experiment itself is always on; without the option
// the session starts in the baseline arm.
func WithDownloadExperiment(settings experiments.DownloadRuntimeSettings) Option {
	return func(options *sessionOptions) {
		settings := settings
		options.downloadSettings = &settings
	}
}

// startExperimentSampler records peer activity and real payload counters into the
// announce log. It joins the session's background lifecycle, so Close cancels
// it and waits before the recorder is closed. A session whose configuration
// names no announce log has no recorder and starts no sampler.
func (s *Session) startExperimentSampler(state *experimentState) {
	if state == nil || state.recorder == nil {
		return
	}
	sampler := experiments.NewPeerSampler(state.recorder, state.settings.PeerSampleInterval, func() []experiments.PeerSnapshot {
		activities := s.TorrentPeerActivities()
		snapshots := make([]experiments.PeerSnapshot, 0, len(activities))
		for _, activity := range activities {
			snapshots = append(snapshots, experiments.PeerSnapshot{
				InfoHash:         activity.InfoHash,
				UploadedBytes:    activity.UploadedBytes,
				DownloadedBytes:  activity.DownloadedBytes,
				TotalPeers:       activity.TotalPeers,
				PendingPeers:     activity.PendingPeers,
				ActivePeers:      activity.ActivePeers,
				ConnectedSeeders: activity.ConnectedSeeders,
			})
		}
		return snapshots
	})
	s.bgMu.Lock()
	s.bgWg.Add(1)
	s.bgMu.Unlock()
	go func() {
		defer s.bgWg.Done()
		sampler.Run(s.bgCtx)
	}()
}

// ExperimentTorrentStatus is one torrent's live real counter, the value the same
// counter had when the last announce was sent, and the tracker-reported value.
// Only torrents that have announced at least once in this process appear.
type ExperimentTorrentStatus struct {
	InfoHash          string
	RealUploadedBytes int64
	// RealUploadedAtLastAnnounceBytes is the real payload counter at the time the
	// last announce was sent. Over-reporting must be measured against this value,
	// not the live counter: bytes uploaded after the announce are not visible to
	// the tracker until the next one.
	RealUploadedAtLastAnnounceBytes int64
	ReportedUploadedBytes           int64
	LastAnnounceAt                  time.Time
}

// ExperimentStatus is the management API's view of the experiment.
type ExperimentStatus struct {
	// StartupReportedUploadedBytes counts each hash's first announce-reported
	// value plus later positive increments, including deleted torrents. It is
	// memory-only, resets on backend restart, and is not tracker-confirmed credit.
	StartupReportedUploadedBytes int64
	Settings                     experiments.RuntimeSettings
	Seed                         int64
	AnnounceLogPath              string
	PeerSampleInterval           time.Duration
	Torrents                     []ExperimentTorrentStatus
}

// ExperimentStatus returns the experiment configuration and the per-torrent real and
// reported upload counters. The experiment is always on, so a session always
// reports its settings.
func (s *Session) ExperimentStatus() ExperimentStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state := s.experiment
	if state == nil {
		return ExperimentStatus{Torrents: []ExperimentTorrentStatus{}}
	}
	states := state.reporter.ReportedStates()
	torrents := make([]ExperimentTorrentStatus, 0, len(s.torrents))
	for hash, handle := range s.torrents {
		reported, ok := states[hash.HexString()]
		if !ok {
			continue
		}
		var realBytes int64
		if handle != nil {
			stats := handle.tor.Stats()
			realBytes = stats.ConnStats.BytesWrittenData.Int64()
		}
		torrents = append(torrents, ExperimentTorrentStatus{
			InfoHash:                        hash.HexString(),
			RealUploadedBytes:               realBytes,
			RealUploadedAtLastAnnounceBytes: reported.RealUploadedAtAnnounce,
			ReportedUploadedBytes:           reported.ReportedBytes,
			LastAnnounceAt:                  reported.LastAnnounceAt,
		})
	}
	sort.Slice(torrents, func(i, j int) bool { return torrents[i].InfoHash < torrents[j].InfoHash })
	return ExperimentStatus{
		StartupReportedUploadedBytes: state.reporter.StartupReportedUploadedBytes(),
		Settings:                     state.reporter.RuntimeSettings(),
		Seed:                         state.settings.Seed,
		AnnounceLogPath:              state.settings.AnnounceLogPath,
		PeerSampleInterval:           state.settings.PeerSampleInterval,
		Torrents:                     torrents,
	}
}

// SetExperimentSettings validates and applies runtime experiment settings and returns
// the normalized value. It changes only the running reporter: the configuration
// file is the sole persistence, written by the configuration save path.
//
// The caller must already have validated the mode/rate combination through
// NormalizeRuntimeSettings; this method validates again so a caller cannot
// bypass it.
func (s *Session) SetExperimentSettings(ctx context.Context, settings experiments.RuntimeSettings) (experiments.RuntimeSettings, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return experiments.RuntimeSettings{}, err
	}
	normalized, err := experiments.NormalizeRuntimeSettings(settings)
	if err != nil {
		return experiments.RuntimeSettings{}, fmt.Errorf("%w: %v", ErrInvalidExperimentSettings, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureActiveLocked(); err != nil {
		return experiments.RuntimeSettings{}, err
	}
	state := s.experiment
	if state == nil {
		return experiments.RuntimeSettings{}, ErrInvalidExperimentSettings
	}
	if err := ctx.Err(); err != nil {
		return experiments.RuntimeSettings{}, err
	}
	state.reporter.UpdateRuntime(normalized)
	return normalized, nil
}

// SeedingExperimentTorrentStatus is one torrent's seeding claim and the
// remaining bytes its last announce reported. Torrents that have not announced
// yet carry a zero LastAnnounceAt.
type SeedingExperimentTorrentStatus struct {
	InfoHash string
	// Claimed reports the operator's claim, which is persisted with the torrent.
	Claimed bool
	// RealLeft is the remaining bytes the client computed for the last announce;
	// zero before the first one.
	RealLeft int64
	// ReportedLeft is what that announce actually sent. It is zero while the
	// claim is sent, and equal to RealLeft otherwise.
	ReportedLeft   int64
	LastAnnounceAt time.Time
}

// SeedingExperimentStatus is the management API's view of the seeding claim
// experiment.
type SeedingExperimentStatus struct {
	Settings experiments.SeedingRuntimeSettings
	Torrents []SeedingExperimentTorrentStatus
}

// SeedingExperimentStatus returns the seeding claim mode and the per-torrent
// claim, real remaining bytes, and reported remaining bytes.
//
// Every registered torrent is reported, not only the claimed ones and not only
// the ones that announced: the claim is what the operator set, and the mode
// decides what it does, so both are needed to read a run.
func (s *Session) SeedingExperimentStatus() SeedingExperimentStatus {
	s.mu.RLock()
	state := s.experiment
	hashes := make([]metainfo.Hash, 0, len(s.torrents))
	for hash := range s.torrents {
		hashes = append(hashes, hash)
	}
	s.mu.RUnlock()
	if state == nil {
		return SeedingExperimentStatus{
			Settings: experiments.DefaultSeedingSettings(),
			Torrents: []SeedingExperimentTorrentStatus{},
		}
	}
	states := state.reporter.SeedingStates()
	torrents := make([]SeedingExperimentTorrentStatus, 0, len(hashes))
	for _, hash := range hashes {
		hexHash := hash.HexString()
		entry := SeedingExperimentTorrentStatus{InfoHash: hexHash, Claimed: s.ClaimedSeeding(hexHash)}
		if announced, ok := states[hexHash]; ok {
			entry.RealLeft = announced.RealLeft
			entry.ReportedLeft = announced.ReportedLeft
			entry.LastAnnounceAt = announced.LastAnnounceAt
		}
		torrents = append(torrents, entry)
	}
	sort.Slice(torrents, func(i, j int) bool { return torrents[i].InfoHash < torrents[j].InfoHash })
	return SeedingExperimentStatus{
		Settings: state.reporter.SeedingRuntimeSettings(),
		Torrents: torrents,
	}
}

// DownloadExperimentTorrentStatus is one torrent's live real downloaded
// counter, the value the same counter had when the last announce was sent, and
// the tracker-reported downloaded counter. Only torrents that have announced
// at least once in this process appear.
type DownloadExperimentTorrentStatus struct {
	InfoHash                          string
	RealDownloadedBytes               int64
	RealDownloadedAtLastAnnounceBytes int64
	ReportedDownloadedBytes           int64
	LastAnnounceAt                    time.Time
}

// DownloadExperimentStatus is the management API's view of the download report
// experiment.
type DownloadExperimentStatus struct {
	Settings experiments.DownloadRuntimeSettings
	Torrents []DownloadExperimentTorrentStatus
}

// DownloadExperimentStatus returns the download report settings and the
// per-torrent real and reported download counters. The experiment is always on,
// so a session always reports its settings.
func (s *Session) DownloadExperimentStatus() DownloadExperimentStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state := s.experiment
	if state == nil {
		return DownloadExperimentStatus{
			Settings: experiments.DefaultDownloadSettings(),
			Torrents: []DownloadExperimentTorrentStatus{},
		}
	}
	states := state.reporter.DownloadStates()
	torrents := make([]DownloadExperimentTorrentStatus, 0, len(s.torrents))
	for hash, handle := range s.torrents {
		reported, ok := states[hash.HexString()]
		if !ok {
			continue
		}
		var realBytes int64
		if handle != nil {
			stats := handle.tor.Stats()
			realBytes = stats.ConnStats.BytesReadUsefulData.Int64()
		}
		torrents = append(torrents, DownloadExperimentTorrentStatus{
			InfoHash:                          hash.HexString(),
			RealDownloadedBytes:               realBytes,
			RealDownloadedAtLastAnnounceBytes: reported.RealDownloadedAtLastAnnounce,
			ReportedDownloadedBytes:           reported.ReportedDownloaded,
			LastAnnounceAt:                    reported.LastAnnounceAt,
		})
	}
	sort.Slice(torrents, func(i, j int) bool { return torrents[i].InfoHash < torrents[j].InfoHash })
	return DownloadExperimentStatus{
		Settings: state.reporter.DownloadRuntimeSettings(),
		Torrents: torrents,
	}
}

// SetDownloadExperimentSettings validates and applies the download report
// settings and returns the normalized value. It changes only the running
// reporter: the configuration file is the sole persistence.
//
// A mode or ratio switch is recorded in the announce log, so a run that
// changed mid-flight stays readable line by line.
func (s *Session) SetDownloadExperimentSettings(ctx context.Context, settings experiments.DownloadRuntimeSettings) (experiments.DownloadRuntimeSettings, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return experiments.DownloadRuntimeSettings{}, err
	}
	normalized, err := experiments.NormalizeDownloadRuntimeSettings(settings)
	if err != nil {
		return experiments.DownloadRuntimeSettings{}, fmt.Errorf("%w: %v", ErrInvalidExperimentSettings, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureActiveLocked(); err != nil {
		return experiments.DownloadRuntimeSettings{}, err
	}
	state := s.experiment
	if state == nil {
		return experiments.DownloadRuntimeSettings{}, ErrInvalidExperimentSettings
	}
	if err := ctx.Err(); err != nil {
		return experiments.DownloadRuntimeSettings{}, err
	}
	previous := state.reporter.DownloadRuntimeSettings()
	state.reporter.SetDownloadRuntime(normalized)
	if previous != normalized {
		state.recorder.WriteDownloadSettings(normalized)
	}
	return normalized, nil
}

// SetSeedingExperimentSettings validates and applies the seeding claim mode and
// returns the normalized value. It changes only the running reporter: the
// configuration file is the sole persistence.
//
// A mode switch is recorded in the announce log, so a run that changed modes
// mid-flight stays readable line by line.
func (s *Session) SetSeedingExperimentSettings(ctx context.Context, settings experiments.SeedingRuntimeSettings) (experiments.SeedingRuntimeSettings, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return experiments.SeedingRuntimeSettings{}, err
	}
	normalized, err := experiments.NormalizeSeedingRuntimeSettings(settings)
	if err != nil {
		return experiments.SeedingRuntimeSettings{}, fmt.Errorf("%w: %v", ErrInvalidExperimentSettings, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureActiveLocked(); err != nil {
		return experiments.SeedingRuntimeSettings{}, err
	}
	state := s.experiment
	if state == nil {
		return experiments.SeedingRuntimeSettings{}, ErrInvalidExperimentSettings
	}
	if err := ctx.Err(); err != nil {
		return experiments.SeedingRuntimeSettings{}, err
	}
	previous := state.reporter.SeedingRuntimeSettings()
	state.reporter.SetSeedingRuntime(normalized)
	if previous.Mode != normalized.Mode {
		state.recorder.WriteSeedingSettings(normalized)
	}
	return normalized, nil
}

// experimentHotApplyKeys are the [experiments] keys the running reporter can
// replace without a restart. The seed, the announce log, and the peer sample
// interval stay fixed for the lifetime of the process, so they are
// restart-required.
var experimentHotApplyKeys = []string{
	"experiments.upload.mode",
	"experiments.upload.rate",
	"experiments.upload.multiplier",
	"experiments.upload.jitter",
	"experiments.upload.cap",
	"experiments.seeding.mode",
	"experiments.download.mode",
	"experiments.download.ratio",
}

// ExperimentApplier applies the hot-applied [experiments.upload] keys to the
// session's always-on reporter.
type ExperimentApplier struct {
	session *Session
}

// NewExperimentApplier builds the configuration applier of an experiment
// session.
func NewExperimentApplier(s *Session) *ExperimentApplier {
	return &ExperimentApplier{session: s}
}

// Keys returns the configuration keys the applier can replace.
func (a *ExperimentApplier) Keys() []string {
	return append([]string{}, experimentHotApplyKeys...)
}

// Apply applies the runtime part of the experiment configuration to the
// reporter.
func (a *ExperimentApplier) Apply(cfg config.Config) error {
	settings, err := experiments.SettingsFrom(cfg.Experiments.Upload)
	if err != nil {
		return err
	}
	if _, err = a.session.SetExperimentSettings(context.Background(), settings.RuntimeSettings); err != nil {
		return err
	}
	seeding, err := experiments.SeedingSettingsFrom(cfg.Experiments.Seeding)
	if err != nil {
		return err
	}
	if _, err = a.session.SetSeedingExperimentSettings(context.Background(), seeding); err != nil {
		return err
	}
	download, err := experiments.DownloadSettingsFrom(cfg.Experiments.Download)
	if err != nil {
		return err
	}
	_, err = a.session.SetDownloadExperimentSettings(context.Background(), download)
	return err
}
