package experiments

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/yakumioto/torrentfs-go/internal/config"
)

// TestDownloadSettingsFromDefaultsToBaseline covers the control arm: an
// unconfigured download experiment reports the real counter unchanged.
func TestDownloadSettingsFromDefaultsToBaseline(t *testing.T) {
	settings, err := DownloadSettingsFrom(config.DownloadExperiment{})
	if err != nil {
		t.Fatalf("DownloadSettingsFrom: %v", err)
	}
	if settings.Mode != DownloadModeBaseline || settings.Ratio != 0 {
		t.Fatalf("settings = %+v, want the baseline arm with no ratio", settings)
	}
}

func TestDownloadSettingsFromDoesNotInferUnderreport(t *testing.T) {
	_, err := DownloadSettingsFrom(config.DownloadExperiment{Ratio: 0.5})
	if err == nil {
		t.Fatal("a ratio alone must not select underreport")
	}
	for _, want := range []string{"experiments.download.ratio", "experiments.download.mode", "underreport"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestDownloadSettingsFromRejectsInvalidValues(t *testing.T) {
	for _, test := range []struct {
		name string
		cfg  config.DownloadExperiment
	}{
		{"unknown mode", config.DownloadExperiment{Mode: "inject"}},
		{"underreport without ratio", config.DownloadExperiment{Mode: "underreport"}},
		{"negative ratio", config.DownloadExperiment{Ratio: -0.5}},
		{"ratio above one", config.DownloadExperiment{Mode: "underreport", Ratio: 1.5}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := DownloadSettingsFrom(test.cfg); err == nil {
				t.Fatalf("DownloadSettingsFrom(%+v) succeeded", test.cfg)
			}
		})
	}
}

func TestDownloadSettingsFromUnderreport(t *testing.T) {
	settings, err := DownloadSettingsFrom(config.DownloadExperiment{Mode: "underreport", Ratio: 0.5})
	if err != nil {
		t.Fatalf("DownloadSettingsFrom: %v", err)
	}
	if settings.Mode != DownloadModeUnderreport || settings.Ratio != 0.5 {
		t.Fatalf("settings = %+v, want underreport with ratio 0.5", settings)
	}
}

func TestNormalizeDownloadRuntimeSettings(t *testing.T) {
	normalized, err := NormalizeDownloadRuntimeSettings(DownloadRuntimeSettings{Mode: DownloadModeBaseline, Ratio: 0.5})
	if err != nil {
		t.Fatalf("NormalizeDownloadRuntimeSettings: %v", err)
	}
	if normalized.Ratio != 0 {
		t.Fatalf("baseline ratio = %v, want 0", normalized.Ratio)
	}
	if _, err := NormalizeDownloadRuntimeSettings(DownloadRuntimeSettings{Mode: DownloadModeUnderreport}); err == nil {
		t.Fatal("underreport with ratio 0 was accepted")
	}
}

// TestDownloadReportScalesOnlyInUnderreportMode pins the single difference
// between the two arms: underreport rewrites "downloaded" to the real counter
// times the ratio, and nothing else about the announce changes.
func TestDownloadReportScalesOnlyInUnderreportMode(t *testing.T) {
	rawInfoHash := string([]byte{0xbb})
	for _, test := range []struct {
		name      string
		mode      DownloadMode
		ratio     float64
		query     string
		wantValue string
		absent    bool
	}{
		{
			name:      "baseline leaves downloaded alone",
			mode:      DownloadModeBaseline,
			query:     "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=10&downloaded=300&left=4",
			wantValue: "300",
		},
		{
			name:      "underreport scales downloaded by the ratio",
			mode:      DownloadModeUnderreport,
			ratio:     0.5,
			query:     "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=10&downloaded=300&left=4",
			wantValue: "150",
		},
		{
			name:      "underreport leaves uploaded alone",
			mode:      DownloadModeUnderreport,
			ratio:     0.5,
			query:     "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=10&downloaded=301&left=4",
			wantValue: "151",
		},
		{
			name:   "an announce without downloaded gains no parameter",
			mode:   DownloadModeUnderreport,
			ratio:  0.5,
			query:  "info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=10&left=4",
			absent: true,
		},
		{
			name:      "escaped parameters keep their bytes",
			mode:      DownloadModeUnderreport,
			ratio:     0.25,
			query:     "peer_id=%00%01%02&info_hash=" + url.QueryEscape(rawInfoHash) + "&downloaded=2048&uploaded=7",
			wantValue: "512",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			reporter := testReporter(RuntimeSettings{Mode: ModeBaseline}, 1)
			reporter.SetDownloadRuntime(DownloadRuntimeSettings{Mode: test.mode, Ratio: test.ratio})
			request := announceRequest(test.query)
			if err := reporter.Director(request); err != nil {
				t.Fatalf("Director: %v", err)
			}
			values := announceQuery(t, request)
			if test.absent {
				if _, ok := values["downloaded"]; ok {
					t.Fatalf("downloaded = %v, want absent", values["downloaded"])
				}
				return
			}
			if got := values.Get("downloaded"); got != test.wantValue {
				t.Fatalf("downloaded = %q, want %q", got, test.wantValue)
			}
			if got := values.Get("uploaded"); got != "10" && got != "7" {
				t.Fatalf("uploaded = %q, want the real value untouched by the download experiment", got)
			}
		})
	}
}

// TestDownloadStatesRecordRealAndReported covers the ground-truth record: the
// baseline arm also records what was reported, so both arms are comparable.
func TestDownloadStatesRecordRealAndReported(t *testing.T) {
	rawInfoHash := string([]byte{0xcc})
	for _, test := range []struct {
		name         string
		mode         DownloadMode
		ratio        float64
		wantReported int64
	}{
		{"baseline", DownloadModeBaseline, 0, 1000},
		{"underreport", DownloadModeUnderreport, 0.3, 300},
	} {
		t.Run(test.name, func(t *testing.T) {
			reporter := testReporter(RuntimeSettings{Mode: ModeBaseline}, 1)
			reporter.SetDownloadRuntime(DownloadRuntimeSettings{Mode: test.mode, Ratio: test.ratio})
			request := announceRequest("info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=10&downloaded=1000&left=4")
			if err := reporter.Director(request); err != nil {
				t.Fatalf("Director: %v", err)
			}
			states := reporter.DownloadStates()
			state, ok := states["cc"]
			if !ok {
				t.Fatalf("DownloadStates = %v, want cc", states)
			}
			if state.Mode != test.mode || state.RealDownloadedAtLastAnnounce != 1000 || state.ReportedDownloaded != test.wantReported {
				t.Fatalf("state = %+v, want mode %s real 1000 reported %d", state, test.mode, test.wantReported)
			}
			if state.LastAnnounceAt.IsZero() {
				t.Fatal("LastAnnounceAt is zero")
			}
		})
	}
}

// TestDownloadReportIsMonotonicAcrossAnnounces pins the stateless mapping: a
// rising real counter never produces a falling reported value in either arm.
func TestDownloadReportIsMonotonicAcrossAnnounces(t *testing.T) {
	rawInfoHash := string([]byte{0xdd})
	for _, test := range []struct {
		name  string
		mode  DownloadMode
		ratio float64
	}{
		{"baseline", DownloadModeBaseline, 0},
		{"underreport", DownloadModeUnderreport, 0.6},
	} {
		t.Run(test.name, func(t *testing.T) {
			reporter := testReporter(RuntimeSettings{Mode: ModeBaseline}, 1)
			reporter.SetDownloadRuntime(DownloadRuntimeSettings{Mode: test.mode, Ratio: test.ratio})
			previous := int64(-1)
			for _, real := range []int64{0, 100, 101, 2500, 2501, 100000} {
				request := announceRequest("info_hash=" + url.QueryEscape(rawInfoHash) + "&uploaded=10&downloaded=" + strconv.FormatInt(real, 10) + "&left=4")
				if err := reporter.Director(request); err != nil {
					t.Fatalf("Director: %v", err)
				}
				reported := announceQuery(t, request).Get("downloaded")
				value := parseIntParam("downloaded="+reported, "downloaded")
				if value < previous {
					t.Fatalf("reported downloaded fell from %d to %d for real %d", previous, value, real)
				}
				previous = value
			}
		})
	}
}
