package experiments

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"
)

// claimSet is a SeedingClaimSource the test drives directly.
type claimSet map[string]bool

func (c claimSet) ClaimedSeeding(infoHashHex string) bool { return c[infoHashHex] }

// announceRequest builds the announce hook input from a raw query so a test can
// control parameter order, which the in-place rewrite must not disturb.
func announceRequest(rawQuery string) *http.Request {
	return &http.Request{URL: &url.URL{Path: "/announce", RawQuery: rawQuery}}
}

func announceQuery(t *testing.T, request *http.Request) url.Values {
	t.Helper()
	values, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		t.Fatalf("parse rewritten query %q: %v", request.URL.RawQuery, err)
	}
	return values
}

// claimedHex is the hex info hash the claim source answers true for.
const claimedHex = "aa"

func seedingReporter(t *testing.T, mode SeedingMode, claims SeedingClaimSource) *Reporter {
	t.Helper()
	reporter := testReporter(RuntimeSettings{Mode: ModeBaseline}, 1)
	reporter.SetSeedingRuntime(SeedingRuntimeSettings{Mode: mode})
	reporter.SetSeedingClaimSource(claims)
	return reporter
}

// TestSeedingClaimRewritesLeftInClaimModeOnly pins the single difference
// between the two arms: claim mode reports a claimed torrent as complete, and
// nothing else about the announce changes.
func TestSeedingClaimRewritesLeftInClaimModeOnly(t *testing.T) {
	// The hex info hash of the raw binary info hash that Director hashes.
	rawInfoHash := string([]byte{0xaa})
	for _, test := range []struct {
		name     string
		mode     SeedingMode
		claimed  bool
		query    string
		wantLeft string
		wantUp   string
		absent   bool
	}{
		{
			name:     "baseline leaves a claimed torrent alone",
			mode:     SeedingModeBaseline,
			claimed:  true,
			query:    "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=100&left=1024&event=started",
			wantLeft: "1024",
			wantUp:   "100",
		},
		{
			name:     "claim reports a claimed torrent as complete",
			mode:     SeedingModeClaim,
			claimed:  true,
			query:    "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=100&left=1024&event=started",
			wantLeft: "0",
			wantUp:   "100",
		},
		{
			name:     "claim leaves an unclaimed torrent alone",
			mode:     SeedingModeClaim,
			claimed:  false,
			query:    "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=100&left=1024",
			wantLeft: "1024",
			wantUp:   "100",
		},
		{
			name:     "claim leaves an already complete torrent alone",
			mode:     SeedingModeClaim,
			claimed:  true,
			query:    "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=100&left=0",
			wantLeft: "0",
			wantUp:   "100",
		},
		{
			name:    "an announce without left gains no parameter",
			mode:    SeedingModeClaim,
			claimed: true,
			query:   "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=100",
			wantUp:  "100",
			absent:  true,
		},
		{
			// A tracker may be reached with a peer id whose bytes need escaping;
			// the rewrite must land on the bytes of "left", not on an index a
			// percent escape shifted.
			name:     "escaped parameters keep their bytes",
			mode:     SeedingModeClaim,
			claimed:  true,
			query:    "peer_id=%00%01%02&info_hash=" + url.QueryEscape(rawInfoHash) + "&left=2048&uploaded=7",
			wantLeft: "0",
			wantUp:   "7",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			claims := claimSet{}
			if test.claimed {
				claims[claimedHex] = true
			}
			reporter := seedingReporter(t, test.mode, claims)
			request := announceRequest(test.query)
			if err := reporter.Director(request); err != nil {
				t.Fatalf("Director: %v", err)
			}
			values := announceQuery(t, request)
			if test.absent {
				if _, ok := values["left"]; ok {
					t.Fatalf("left = %v, want no left parameter", values["left"])
				}
			} else if got := values.Get("left"); got != test.wantLeft {
				t.Fatalf("left = %q, want %q", got, test.wantLeft)
			}
			// The rewrite is the only change: the real counters survive it.
			if got := values.Get("uploaded"); got != test.wantUp {
				t.Fatalf("uploaded = %q, want the real %q", got, test.wantUp)
			}
		})
	}
}

// TestSeedingClaimAndSyntheticUploadShareOneAnnounce proves the two experiments
// rewrite the same query without interfering: the synthetic upload keeps
// growing while left collapses to zero, in either parameter order.
func TestSeedingClaimAndSyntheticUploadShareOneAnnounce(t *testing.T) {
	for _, order := range []string{"left-first", "uploaded-first"} {
		t.Run(order, func(t *testing.T) {
			reporter := testReporter(RuntimeSettings{
				Mode:               ModeInject,
				RateBytesPerSecond: 1_000,
				JitterFraction:     0,
			}, 1)
			reporter.SetSeedingRuntime(SeedingRuntimeSettings{Mode: SeedingModeClaim})
			reporter.SetSeedingClaimSource(claimSet{claimedHex: true})

			clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			reporter.now = func() time.Time { return clock }
			hash := url.QueryEscape(string([]byte{0xaa}))

			for i := 0; i < 5; i++ {
				clock = clock.Add(time.Second) // 1000 nominal synthetic bytes.
				query := "info_hash=" + hash
				if order == "left-first" {
					query += "&left=4096&uploaded=0"
				} else {
					query += "&uploaded=0&left=4096"
				}
				request := announceRequest(query)
				if err := reporter.Director(request); err != nil {
					t.Fatalf("Director: %v", err)
				}
				values := announceQuery(t, request)
				if got := values.Get("left"); got != "0" {
					t.Fatalf("announce %d left = %q, want 0", i, got)
				}
				// The client keeps reporting its real zero; the hook replaces it
				// with the synthetic counter, which grows one second at a time.
				if got, want := values.Get("uploaded"), strconv.FormatInt(int64(i)*1_000, 10); got != want {
					t.Fatalf("announce %d uploaded = %q, want the synthetic %s", i, got, want)
				}
			}
		})
	}
}

// TestSeedingStatesReportWhatTheAnnounceTold pins the ground truth the
// management view exposes: the real remaining bytes next to the reported ones.
func TestSeedingStatesReportWhatTheAnnounceTold(t *testing.T) {
	reporter := seedingReporter(t, SeedingModeClaim, claimSet{claimedHex: true})
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	reporter.now = func() time.Time { return clock }

	hash := url.QueryEscape(string([]byte{0xaa}))
	request := announceRequest("info_hash=" + hash + "&uploaded=0&left=1024&event=started")
	if err := reporter.Director(request); err != nil {
		t.Fatalf("Director: %v", err)
	}
	states := reporter.SeedingStates()
	state, ok := states[claimedHex]
	if !ok {
		t.Fatalf("SeedingStates() = %v, want the announced torrent", states)
	}
	if !state.Claimed || state.RealLeft != 1024 || state.ReportedLeft != 0 {
		t.Fatalf("state = %+v, want claimed with 1024 real and 0 reported bytes", state)
	}
	if !state.LastAnnounceAt.Equal(clock) {
		t.Fatalf("LastAnnounceAt = %v, want %v", state.LastAnnounceAt, clock)
	}
	if len(states) != 1 {
		t.Fatalf("SeedingStates() = %v, want exactly the announced torrent", states)
	}

	// Enabling the experiment never fails a session that announces without any
	// claim source: an announce is simply left alone.
	blind := testReporter(RuntimeSettings{Mode: ModeBaseline}, 1)
	blind.SetSeedingRuntime(SeedingRuntimeSettings{Mode: SeedingModeClaim})
	request = announceRequest("info_hash=" + hash + "&uploaded=0&left=1024")
	if err := blind.Director(request); err != nil {
		t.Fatalf("Director without a claim source: %v", err)
	}
	if got := announceQuery(t, request).Get("left"); got != "1024" {
		t.Fatalf("left = %q, want the real 1024 without a claim source", got)
	}
}

// TestSeedingRuntimeSettingsRejectUnknownMode keeps a hand-edited mode from
// silently reporting as a seeder or from failing at the first announce.
func TestSeedingRuntimeSettingsRejectUnknownMode(t *testing.T) {
	reporter := testReporter(RuntimeSettings{Mode: ModeBaseline}, 1)
	reporter.SetSeedingRuntime(SeedingRuntimeSettings{Mode: SeedingModeClaim})
	if got := reporter.SeedingRuntimeSettings().Mode; got != SeedingModeClaim {
		t.Fatalf("mode = %q, want claim", got)
	}
	reporter.SetSeedingRuntime(SeedingRuntimeSettings{Mode: "seeder"})
	if got := reporter.SeedingRuntimeSettings().Mode; got != SeedingModeClaim {
		t.Fatalf("mode after an invalid update = %q, want the previous claim", got)
	}
	if _, err := NormalizeSeedingRuntimeSettings(SeedingRuntimeSettings{Mode: "seeder"}); err == nil {
		t.Fatalf("NormalizeSeedingRuntimeSettings accepted an unknown mode")
	}
}
