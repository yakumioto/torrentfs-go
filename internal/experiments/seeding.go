package experiments

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yakumioto/torrentfs-go/internal/config"
)

// SeedingMode selects what the announce reports about a torrent the operator
// claimed as seeding.
type SeedingMode string

const (
	// SeedingModeBaseline reports the client's real remaining bytes. It is the
	// control arm: the claim is recorded but never reaches the wire, so a run
	// separates "the tracker ignored the claim" from "the claim was never sent".
	SeedingModeBaseline SeedingMode = "baseline"
	// SeedingModeClaim reports "left = 0" for a claimed torrent. Only the claim
	// travels: "downloaded" and the "completed" event keep their real values, so
	// the announce stays self-contradictory in a way a tracker could notice.
	SeedingModeClaim SeedingMode = "claim"
)

// SeedingRuntimeSettings is the part of the seeding claim experiment that can
// change while the service runs, through the management API.
type SeedingRuntimeSettings struct {
	// Mode selects what a claimed torrent reports. One of the SeedingMode
	// constants.
	Mode SeedingMode `json:"mode"`
}

// NormalizeSeedingRuntimeSettings validates runtime settings, so a mode a
// caller invented cannot reach the announce path.
func NormalizeSeedingRuntimeSettings(settings SeedingRuntimeSettings) (SeedingRuntimeSettings, error) {
	switch settings.Mode {
	case SeedingModeBaseline, SeedingModeClaim:
		return settings, nil
	default:
		return SeedingRuntimeSettings{}, errors.New("mode must be baseline or claim")
	}
}

// DefaultSeedingSettings returns the control arm of the always-on experiment:
// the claim is persisted and logged, and the announce keeps its real values.
func DefaultSeedingSettings() SeedingRuntimeSettings {
	return SeedingRuntimeSettings{Mode: SeedingModeBaseline}
}

// SeedingSettingsFrom turns the [experiments.seeding] configuration into its
// runtime settings.
//
// The experiment is always on, so an unconfigured experiment is the baseline
// arm: there is no value that turns the claim flag off, only a mode that decides
// whether a claim a user already made reaches the tracker.
func SeedingSettingsFrom(cfg config.SeedingExperiment) (SeedingRuntimeSettings, error) {
	mode := SeedingMode(strings.ToLower(strings.TrimSpace(cfg.Mode)))
	if mode == "" {
		mode = SeedingModeBaseline
	}
	settings, err := NormalizeSeedingRuntimeSettings(SeedingRuntimeSettings{Mode: mode})
	if err != nil {
		return SeedingRuntimeSettings{}, fmt.Errorf("experiments.seeding.mode: unknown mode %q (want baseline or claim)", cfg.Mode)
	}
	return settings, nil
}

// SeedingClaimSource reports whether the operator claimed one torrent as
// seeding. The reporter asks it on every announce, keyed by hex info hash, so a
// session answers from the claim it restored at startup without the reporter
// knowing where claims live.
type SeedingClaimSource interface {
	ClaimedSeeding(infoHashHex string) bool
}

// SeedingState is one torrent's seeding claim at its last announce: what the
// operator claimed, the remaining bytes the client really had, and what the
// announce actually reported.
type SeedingState struct {
	Claimed        bool
	RealLeft       int64
	ReportedLeft   int64
	LastAnnounceAt time.Time
}
