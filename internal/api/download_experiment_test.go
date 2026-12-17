package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yakumioto/torrentfs-go/internal/experiments"
	"github.com/yakumioto/torrentfs-go/internal/session"
)

// TestGetDownloadExperimentAlwaysReturnsData pins the response shape: the
// settings in force and the per-torrent real versus reported download
// counters. The experiment is always on, so there is no enabled field.
func TestGetDownloadExperimentAlwaysReturnsData(t *testing.T) {
	announced := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	backend := &fakeBackend{downloadStatus: session.DownloadExperimentStatus{
		Settings: experiments.DownloadRuntimeSettings{Mode: experiments.DownloadModeUnderreport, Ratio: 0.5},
		Torrents: []session.DownloadExperimentTorrentStatus{
			{
				InfoHash:                          strings.Repeat("a", 40),
				RealDownloadedBytes:               4096,
				RealDownloadedAtLastAnnounceBytes: 4000,
				ReportedDownloadedBytes:           2000,
				LastAnnounceAt:                    announced,
			},
			{InfoHash: strings.Repeat("b", 40)},
		},
	}}
	srv := newTestServer(t, backend, nil)
	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/experiments/download", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Enabled  *bool `json:"enabled"`
		Settings struct {
			Mode  string  `json:"mode"`
			Ratio float64 `json:"ratio"`
		} `json:"settings"`
		Torrents []struct {
			InfoHash                          string     `json:"info_hash"`
			RealDownloadedBytes               int64      `json:"real_downloaded_bytes"`
			RealDownloadedAtLastAnnounceBytes int64      `json:"real_downloaded_at_last_announce_bytes"`
			ReportedDownloadedBytes           int64      `json:"reported_downloaded_bytes"`
			LastAnnounceAt                    *time.Time `json:"last_announce_at"`
		} `json:"torrents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if got.Enabled != nil {
		t.Fatalf("response still reports an enabled field: %v", *got.Enabled)
	}
	if got.Settings.Mode != "underreport" || got.Settings.Ratio != 0.5 {
		t.Fatalf("settings = %+v, want underreport with ratio 0.5", got.Settings)
	}
	if len(got.Torrents) != 2 {
		t.Fatalf("got %d torrents, want 2", len(got.Torrents))
	}
	first := got.Torrents[0]
	if first.RealDownloadedBytes != 4096 || first.RealDownloadedAtLastAnnounceBytes != 4000 || first.ReportedDownloadedBytes != 2000 {
		t.Fatalf("first torrent = %+v, want real 4096, at last announce 4000, reported 2000", first)
	}
	if first.LastAnnounceAt == nil || !first.LastAnnounceAt.Equal(announced) {
		t.Fatalf("last_announce_at = %v, want %v", first.LastAnnounceAt, announced)
	}
	if got.Torrents[1].LastAnnounceAt != nil {
		t.Fatalf("second torrent last_announce_at = %v, want null", got.Torrents[1].LastAnnounceAt)
	}
}

func TestGetDownloadExperimentReturnsEmptyTorrentsArray(t *testing.T) {
	backend := &fakeBackend{downloadStatus: session.DownloadExperimentStatus{
		Settings: experiments.DefaultDownloadSettings(),
		Torrents: []session.DownloadExperimentTorrentStatus{},
	}}
	srv := newTestServer(t, backend, nil)
	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/experiments/download", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if string(got["torrents"]) != "[]" {
		t.Fatalf("torrents = %s, want an empty array", got["torrents"])
	}
	if settings := string(got["settings"]); settings != `{"mode":"baseline","ratio":0}` {
		t.Fatalf("settings = %s, want the baseline arm", settings)
	}
}

func TestDownloadExperimentHasNoWriteRoute(t *testing.T) {
	srv := newTestServer(t, &fakeBackend{}, nil)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := do(t, srv, httptest.NewRequest(method, "/api/v1/experiments/download", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d, want 405; the experiment settings are written through the configuration only", method, rec.Code)
		}
	}
}
