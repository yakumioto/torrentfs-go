package experiments

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/yakumioto/torrentfs-go/internal/config"
)

// DownloadMode selects how the "downloaded" counter reported to trackers
// relates to the client's real payload download.
type DownloadMode string

const (
	// DownloadModeBaseline reports the client's real counters. It is the
	// control arm: nothing is rewritten, but the download mode and the
	// reported value are still recorded.
	DownloadModeBaseline DownloadMode = "baseline"
	// DownloadModeUnderreport reports the real downloaded counter scaled by
	// Ratio, so the tracker sees less traffic than the client actually
	// received. This is the deliberate anomaly under test.
	DownloadModeUnderreport DownloadMode = "underreport"
)

// DownloadRuntimeSettings is the part of the download report experiment that
// can change while the service runs, through the management API.
type DownloadRuntimeSettings struct {
	// Mode selects the reporting model. One of the DownloadMode constants.
	Mode DownloadMode `json:"mode"`
	// Ratio is the reported-to-real factor in underreport mode, in the range
	// (0, 1].
	Ratio float64 `json:"ratio"`
}

// NormalizeDownloadRuntimeSettings validates runtime settings and clears the
// ratio in baseline mode, so a mode switch never carries a stale value into a
// mode that does not use it.
func NormalizeDownloadRuntimeSettings(settings DownloadRuntimeSettings) (DownloadRuntimeSettings, error) {
	switch settings.Mode {
	case DownloadModeBaseline, DownloadModeUnderreport:
	default:
		return DownloadRuntimeSettings{}, errors.New("mode must be baseline or underreport")
	}
	if math.IsNaN(settings.Ratio) || math.IsInf(settings.Ratio, 0) ||
		settings.Ratio < 0 || settings.Ratio > 1 {
		return DownloadRuntimeSettings{}, errors.New("ratio must be between 0 and 1")
	}
	normalized := DownloadRuntimeSettings{Mode: settings.Mode}
	if settings.Mode == DownloadModeUnderreport {
		if settings.Ratio <= 0 {
			return DownloadRuntimeSettings{}, errors.New("underreport mode requires ratio greater than zero")
		}
		normalized.Ratio = settings.Ratio
	}
	return normalized, nil
}

// DefaultDownloadSettings returns the control arm of the always-on experiment:
// the download counter is reported unchanged and still recorded.
func DefaultDownloadSettings() DownloadRuntimeSettings {
	return DownloadRuntimeSettings{Mode: DownloadModeBaseline}
}

// DownloadSettingsFrom turns the [experiments.download] configuration into its
// runtime settings.
//
// The experiment is always on, so an unconfigured experiment is the baseline
// arm. A ratio is never silently ignored: in baseline mode it is an error that
// names the mode to add, so a configuration meant to underreport cannot sit in
// the control arm by mistake.
func DownloadSettingsFrom(cfg config.DownloadExperiment) (DownloadRuntimeSettings, error) {
	if err := cfg.ValidateShape(); err != nil {
		return DownloadRuntimeSettings{}, err
	}
	mode := DownloadMode(strings.ToLower(strings.TrimSpace(cfg.Mode)))
	if mode == "" {
		mode = DownloadModeBaseline
	}
	switch mode {
	case DownloadModeBaseline, DownloadModeUnderreport:
	default:
		return DownloadRuntimeSettings{}, fmt.Errorf("experiments.download.mode: unknown mode %q (want baseline or underreport)", cfg.Mode)
	}
	if mode == DownloadModeBaseline && cfg.Ratio != 0 {
		return DownloadRuntimeSettings{}, fmt.Errorf("experiments.download.ratio is set but experiments.download.mode is %q; set experiments.download.mode = %q to use the ratio", DownloadModeBaseline, DownloadModeUnderreport)
	}
	if mode == DownloadModeUnderreport && cfg.Ratio <= 0 {
		return DownloadRuntimeSettings{}, fmt.Errorf("experiments.download.ratio must be positive in mode %q", DownloadModeUnderreport)
	}
	return NormalizeDownloadRuntimeSettings(DownloadRuntimeSettings{
		Mode:  mode,
		Ratio: float64(cfg.Ratio),
	})
}

// DownloadState is one torrent's download report at its last announce: what
// the announce actually sent and the real downloaded counter at that moment.
type DownloadState struct {
	Mode                         DownloadMode
	ReportedDownloaded           int64
	RealDownloadedAtLastAnnounce int64
	LastAnnounceAt               time.Time
}
