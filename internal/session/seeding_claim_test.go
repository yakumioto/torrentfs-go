package session_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yakumioto/torrentfs-go/internal/experiments"
	"github.com/yakumioto/torrentfs-go/internal/session"
)

// openSeedingSession builds a loopback-only session whose seeding claim
// experiment runs in mode, the same way the command line wires it. The caller
// closes the session; the helper registers no cleanup so a test can restart on
// the same directory.
func openSeedingSession(t *testing.T, torrentsDir string, mode experiments.SeedingMode) *session.Session {
	t.Helper()
	if err := os.MkdirAll(torrentsDir, 0o755); err != nil {
		t.Fatalf("make torrents dir: %v", err)
	}
	cfg := testConfig()
	cfg.Connections.ListenHost = "127.0.0.1"
	sess, err := session.NewWithClientConfig(cfg, torrentsDir, func(cc *session.TorrentClientConfig) {
		cc.NoDHT = true
		cc.DisableUTP = true
		cc.DisableIPv6 = true
		cc.NoDefaultPortForwarding = true
	},
		session.WithExperiment(experiments.DefaultSettings()),
		session.WithSeedingExperiment(experiments.SeedingRuntimeSettings{Mode: mode}),
	)
	if err != nil {
		t.Fatalf("NewWithClientConfig: %v", err)
	}
	return sess
}

// TestSeedingClaimSurvivesRestart drives the claim through the public surface:
// the session persists it in the torrent's sidecar, the announce path sees it
// through the claim source, and a restarted session restores it from the
// registry.
func TestSeedingClaimSurvivesRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	work := t.TempDir()
	torrentsDir := filepath.Join(work, "torrents")
	content := make([]byte, 32<<10)
	for i := range content {
		content[i] = byte(i*13 + i/97)
	}
	torrentBytes, hash := buildSingleFileTorrentBytes(t, "payload.bin", content, nil)
	hashHex := hash.HexString()

	sess := openSeedingSession(t, torrentsDir, experiments.SeedingModeBaseline)
	if _, err := sess.AddTorrentAndPersist(ctx, session.Source{MetainfoPath: writeTorrent(t, work, torrentBytes)}); err != nil {
		t.Fatalf("AddTorrentAndPersist: %v", err)
	}
	if claimed := sess.ClaimedSeeding(hashHex); claimed {
		t.Fatalf("torrent starts claimed without a claim")
	}

	view, err := sess.SetSeedingClaim(ctx, hashHex, true)
	if err != nil {
		t.Fatalf("SetSeedingClaim: %v", err)
	}
	if !view.SeedingClaim {
		t.Fatalf("view.SeedingClaim = false, want the claim the caller just set")
	}
	if !sess.ClaimedSeeding(hashHex) {
		t.Fatalf("ClaimedSeeding = false, want the announce path to see the claim")
	}
	status := sess.SeedingExperimentStatus()
	if len(status.Torrents) != 1 || !status.Torrents[0].Claimed {
		t.Fatalf("SeedingExperimentStatus() = %+v, want the one claimed torrent", status)
	}
	if mode := status.Settings.Mode; mode != experiments.SeedingModeBaseline {
		t.Fatalf("mode = %q, want the configured baseline", mode)
	}

	// Clearing and setting again is idempotent: the claim mirrors the last
	// request rather than accumulating.
	if _, err := sess.SetSeedingClaim(ctx, hashHex, false); err != nil {
		t.Fatalf("clear the claim: %v", err)
	}
	if sess.ClaimedSeeding(hashHex) {
		t.Fatalf("ClaimedSeeding = true after the claim was cleared")
	}
	if _, err := sess.SetSeedingClaim(ctx, hashHex, true); err != nil {
		t.Fatalf("set the claim again: %v", err)
	}
	if _, err := sess.SetSeedingClaim(ctx, "not a hash", true); !errors.Is(err, session.ErrUnknownTorrent) && err == nil {
		t.Fatalf("SetSeedingClaim on an unknown id = %v, want an error", err)
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	restarted := openSeedingSession(t, torrentsDir, experiments.SeedingModeBaseline)
	defer func() {
		if err := restarted.Close(context.Background()); err != nil {
			t.Errorf("restart Close: %v", err)
		}
	}()
	if !restarted.ClaimedSeeding(hashHex) {
		t.Fatalf("ClaimedSeeding after restart = false, want the persisted claim")
	}
	view, err = restarted.TorrentViewFor(hashHex)
	if err != nil {
		t.Fatalf("TorrentViewFor after restart: %v", err)
	}
	if !view.SeedingClaim {
		t.Fatalf("view.SeedingClaim after restart = false, want true")
	}
}

// TestSeedingClaimReportsZeroLeftToTracker is the end-to-end shape of the
// experiment: a torrent whose payload was never downloaded announces a real
// remaining length, and in claim mode the tracker is told zero for a claimed
// torrent. Baseline mode, the control arm, leaves the same announce alone.
func TestSeedingClaimReportsZeroLeftToTracker(t *testing.T) {
	for _, test := range []struct {
		name     string
		mode     experiments.SeedingMode
		claimed  bool
		wantLeft int64
	}{
		{name: "claim reports a claimed torrent as a seeder", mode: experiments.SeedingModeClaim, claimed: true, wantLeft: 0},
		{name: "claim leaves an unclaimed torrent alone", mode: experiments.SeedingModeClaim, claimed: false},
		{name: "baseline records the claim without sending it", mode: experiments.SeedingModeBaseline, claimed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()

			work := t.TempDir()
			tracker := newLoopbackTracker(t)
			content := make([]byte, 16<<10)
			for i := range content {
				content[i] = byte(i*29 + i/181)
			}
			torrentBytes, hash := buildSingleFileTorrentBytes(t, "payload.bin", content, [][]string{{tracker.url}})
			hashHex := hash.HexString()

			sess := openSeedingSession(t, filepath.Join(work, "torrents"), test.mode)
			defer func() {
				if err := sess.Close(context.Background()); err != nil {
					t.Errorf("Close: %v", err)
				}
			}()
			if _, err := sess.AddTorrentAndPersist(ctx, session.Source{MetainfoPath: writeTorrent(t, work, torrentBytes)}); err != nil {
				t.Fatalf("AddTorrentAndPersist: %v", err)
			}
			if err := waitFor(ctx, func() bool { return tracker.announceCount(hashHex) >= 2 }); err != nil {
				t.Fatalf("tracker did not see two announces: %v", err)
			}
			if test.claimed {
				if _, err := sess.SetSeedingClaim(ctx, hashHex, true); err != nil {
					t.Fatalf("SetSeedingClaim: %v", err)
				}
			}

			// Announce once more after the claim, so the recorded value is the
			// one the claim decided and not a leftover announce.
			before := tracker.announceCount(hashHex)
			if err := waitFor(ctx, func() bool { return tracker.announceCount(hashHex) > before }); err != nil {
				t.Fatalf("tracker did not see the announce after the claim: %v", err)
			}
			announces := tracker.announceSnapshot(hashHex)
			last := announces[len(announces)-1]
			payloadLength := int64(len(content))
			want := test.wantLeft
			if !test.claimed || test.mode == experiments.SeedingModeBaseline {
				want = payloadLength
			}
			if last.Left != want {
				t.Fatalf("tracker was told left = %d, want %d", last.Left, want)
			}
			if last.Downloaded != 0 {
				t.Fatalf("downloaded = %d, want the untouched real counter", last.Downloaded)
			}

			// The management view keeps the real value next to the reported one.
			status := sess.SeedingExperimentStatus()
			if len(status.Torrents) != 1 {
				t.Fatalf("got %d tracked torrents, want 1", len(status.Torrents))
			}
			torrentStatus := status.Torrents[0]
			if torrentStatus.Claimed != test.claimed {
				t.Fatalf("Claimed = %v, want %v", torrentStatus.Claimed, test.claimed)
			}
			if test.claimed && want == 0 {
				if torrentStatus.RealLeft != payloadLength {
					t.Fatalf("RealLeft = %d, want the real %d", torrentStatus.RealLeft, payloadLength)
				}
				if torrentStatus.ReportedLeft != 0 {
					t.Fatalf("ReportedLeft = %d, want the reported 0", torrentStatus.ReportedLeft)
				}
			}
		})
	}
}

// TestSeedingClaimRejectsDeletingTorrent keeps a claim off a torrent whose
// deletion is in flight, like every other management write.
func TestSeedingClaimRejectsDeletingTorrent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	work := t.TempDir()
	torrentsDir := filepath.Join(work, "torrents")
	torrentBytes, hash := buildSingleFileTorrentBytes(t, "payload.bin", []byte("payload"), nil)
	sess := openSeedingSession(t, torrentsDir, experiments.SeedingModeClaim)
	defer func() {
		if err := sess.Close(context.Background()); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	if _, err := sess.AddTorrentAndPersist(ctx, session.Source{MetainfoPath: writeTorrent(t, work, torrentBytes)}); err != nil {
		t.Fatalf("AddTorrentAndPersist: %v", err)
	}
	hashHex := hash.HexString()

	op, err := sess.DeleteTorrent(ctx, hashHex)
	if err != nil {
		t.Fatalf("DeleteTorrent: %v", err)
	}
	if op.ID == "" {
		t.Fatalf("DeleteTorrent returned no operation")
	}
	if _, err := sess.SetSeedingClaim(ctx, hashHex, true); err == nil {
		t.Fatalf("SetSeedingClaim on a deleting torrent = nil error, want a refusal")
	}
	if sess.ClaimedSeeding(hashHex) {
		t.Fatalf("ClaimedSeeding = true after a refused claim")
	}
}
