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

// TestSetSeedingClaimEndpoint covers the write path: the claim reaches the
// session and comes back on the torrent representation.
func TestSetSeedingClaimEndpoint(t *testing.T) {
	id := strings.Repeat("c", 40)
	backend := &fakeBackend{setSeedingClaimView: session.TorrentView{
		ID:           id,
		InfoHash:     id,
		Name:         "payload",
		State:        session.StateReady,
		Activity:     "idle",
		SeedingClaim: true,
	}}
	srv := newTestServer(t, backend, nil)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/torrents/"+id+"/seeding-claim", strings.NewReader(`{"claimed":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := do(t, srv, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if backend.setSeedingClaimID != id || !backend.setSeedingClaimValue {
		t.Fatalf("backend call = (%q, %v), want (%q, true)", backend.setSeedingClaimID, backend.setSeedingClaimValue, id)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["seeding_claim"] != true {
		t.Fatalf("response seeding_claim = %v, want true", got["seeding_claim"])
	}
	if got["activity"] != "idle" {
		t.Fatalf("response activity = %v, want idle", got["activity"])
	}
}

func TestSetSeedingClaimRequiresTheClaim(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
	}{
		{"missing claimed", `{}`},
		{"null claimed", `{"claimed":null}`},
		{"invalid json", `{`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t, &fakeBackend{}, nil)
			req := httptest.NewRequest(http.MethodPut, "/api/v1/torrents/"+strings.Repeat("c", 40)+"/seeding-claim", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			if rec := do(t, srv, req); rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestSetSeedingClaimMapsSessionErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want int
	}{
		{"unknown torrent", session.ErrUnknownTorrent, http.StatusNotFound},
		{"deleting torrent", session.ErrDeleting, http.StatusConflict},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &fakeBackend{setSeedingClaimErr: tt.err}
			srv := newTestServer(t, backend, nil)
			req := httptest.NewRequest(http.MethodPut, "/api/v1/torrents/"+strings.Repeat("c", 40)+"/seeding-claim", strings.NewReader(`{"claimed":false}`))
			req.Header.Set("Content-Type", "application/json")
			if rec := do(t, srv, req); rec.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

// TestGetSeedingExperimentAlwaysReturnsData pins the response shape: the mode
// in force and the per-torrent real and reported remaining bytes.
func TestGetSeedingExperimentAlwaysReturnsData(t *testing.T) {
	announced := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	backend := &fakeBackend{seedingStatus: session.SeedingExperimentStatus{
		Settings: experiments.SeedingRuntimeSettings{Mode: experiments.SeedingModeClaim},
		Torrents: []session.SeedingExperimentTorrentStatus{
			{
				InfoHash:       strings.Repeat("a", 40),
				Claimed:        true,
				RealLeft:       4096,
				ReportedLeft:   0,
				LastAnnounceAt: announced,
			},
			{InfoHash: strings.Repeat("b", 40)},
		},
	}}
	srv := newTestServer(t, backend, nil)
	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/experiments/seeding", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Mode     string `json:"mode"`
		Torrents []struct {
			InfoHash          string     `json:"info_hash"`
			Claimed           bool       `json:"claimed"`
			RealLeftBytes     int64      `json:"real_left_bytes"`
			ReportedLeftBytes int64      `json:"reported_left_bytes"`
			LastAnnounceAt    *time.Time `json:"last_announce_at"`
		} `json:"torrents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if got.Mode != "claim" {
		t.Fatalf("mode = %q, want claim", got.Mode)
	}
	if len(got.Torrents) != 2 {
		t.Fatalf("torrents = %v, want two entries", got.Torrents)
	}
	first := got.Torrents[0]
	if !first.Claimed || first.RealLeftBytes != 4096 || first.ReportedLeftBytes != 0 {
		t.Fatalf("first torrent = %+v, want claimed with 4096 real and 0 reported bytes", first)
	}
	if first.LastAnnounceAt == nil || !first.LastAnnounceAt.Equal(announced) {
		t.Fatalf("first last_announce_at = %v, want %v", first.LastAnnounceAt, announced)
	}
	// A torrent that never announced has no time, not the zero timestamp.
	if got.Torrents[1].LastAnnounceAt != nil {
		t.Fatalf("second last_announce_at = %v, want null", got.Torrents[1].LastAnnounceAt)
	}
}

func TestGetSeedingExperimentStartsEmpty(t *testing.T) {
	// The session always names a mode; an unconfigured experiment is baseline.
	backend := &fakeBackend{seedingStatus: session.SeedingExperimentStatus{
		Settings: experiments.SeedingRuntimeSettings{Mode: experiments.SeedingModeBaseline},
	}}
	srv := newTestServer(t, backend, nil)
	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/experiments/seeding", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if got["mode"] != string(experiments.SeedingModeBaseline) {
		t.Fatalf("mode = %v, want baseline", got["mode"])
	}
	torrents, ok := got["torrents"].([]any)
	if !ok || len(torrents) != 0 {
		t.Fatalf("torrents = %v, want an empty array", got["torrents"])
	}
}
