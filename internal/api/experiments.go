package api

import (
	"math"
	"net/http"
	"time"

	"github.com/yakumioto/torrentfs-go/internal/session"
)

// experimentSettingsBody is the wire form of the runtime-tunable experiment settings.
type experimentSettingsBody struct {
	Mode               string  `json:"mode"`
	RateBytesPerSecond int64   `json:"rate_bytes_per_second"`
	Multiplier         float64 `json:"multiplier"`
	JitterPercent      float64 `json:"jitter_percent"`
	CapBytes           int64   `json:"cap_bytes"`
}

// experimentTorrentBody is the per-torrent real versus reported upload comparison.
// RealUploadedBytes is live; RealUploadedAtLastAnnounceBytes is the same counter
// when the last announce was sent, which is the value the tracker can see.
type experimentTorrentBody struct {
	InfoHash                        string     `json:"info_hash"`
	RealUploadedBytes               int64      `json:"real_uploaded_bytes"`
	RealUploadedAtLastAnnounceBytes int64      `json:"real_uploaded_at_last_announce_bytes"`
	ReportedUploadedBytes           int64      `json:"reported_uploaded_bytes"`
	LastAnnounceAt                  *time.Time `json:"last_announce_at"`
}

// experimentTotalsBody aggregates the tracked torrents. OverreportedBytes is reported
// minus the real counter at the last announce and may be negative;
// PendingRealUploadBytes is the live counter minus that same announce-time
// counter, i.e. traffic the tracker has not seen yet.
type experimentTotalsBody struct {
	RealUploadedBytes               int64 `json:"real_uploaded_bytes"`
	RealUploadedAtLastAnnounceBytes int64 `json:"real_uploaded_at_last_announce_bytes"`
	ReportedUploadedBytes           int64 `json:"reported_uploaded_bytes"`
	OverreportedBytes               int64 `json:"overreported_bytes"`
	PendingRealUploadBytes          int64 `json:"pending_real_upload_bytes"`
}

// experimentBody is the GET /api/v1/experiments/upload response contract. The
// experiment is always on, so the response always carries settings and
// counters; there is no enabled field.
type experimentBody struct {
	// StartupReportedUploadedBytes counts announce-reported upload since startup,
	// including deleted torrents; it does not imply tracker-confirmed credit.
	StartupReportedUploadedBytes int64                   `json:"startup_reported_uploaded_bytes"`
	Settings                     experimentSettingsBody  `json:"settings"`
	Seed                         int64                   `json:"seed"`
	AnnounceLog                  string                  `json:"announce_log"`
	PeerSampleIntervalSeconds    float64                 `json:"peer_sample_interval_seconds"`
	Totals                       experimentTotalsBody    `json:"totals"`
	Torrents                     []experimentTorrentBody `json:"torrents"`
}

func newExperimentBody(status session.ExperimentStatus) experimentBody {
	settings := status.Settings
	body := experimentBody{
		Settings: experimentSettingsBody{
			Mode:               string(settings.Mode),
			RateBytesPerSecond: int64(math.Round(settings.RateBytesPerSecond)),
			Multiplier:         settings.Multiplier,
			JitterPercent:      settings.JitterFraction * 100,
			CapBytes:           settings.CapBytes,
		},
		StartupReportedUploadedBytes: status.StartupReportedUploadedBytes,
		Seed:                         status.Seed,
		AnnounceLog:                  status.AnnounceLogPath,
		PeerSampleIntervalSeconds:    status.PeerSampleInterval.Seconds(),
		Torrents:                     []experimentTorrentBody{},
	}
	for _, torrent := range status.Torrents {
		entry := experimentTorrentBody{
			InfoHash:                        torrent.InfoHash,
			RealUploadedBytes:               torrent.RealUploadedBytes,
			RealUploadedAtLastAnnounceBytes: torrent.RealUploadedAtLastAnnounceBytes,
			ReportedUploadedBytes:           torrent.ReportedUploadedBytes,
		}
		if !torrent.LastAnnounceAt.IsZero() {
			lastAnnounce := torrent.LastAnnounceAt
			entry.LastAnnounceAt = &lastAnnounce
		}
		body.Torrents = append(body.Torrents, entry)
		body.Totals.RealUploadedBytes += torrent.RealUploadedBytes
		body.Totals.RealUploadedAtLastAnnounceBytes += torrent.RealUploadedAtLastAnnounceBytes
		body.Totals.ReportedUploadedBytes += torrent.ReportedUploadedBytes
	}
	body.Totals.OverreportedBytes = body.Totals.ReportedUploadedBytes - body.Totals.RealUploadedAtLastAnnounceBytes
	body.Totals.PendingRealUploadBytes = body.Totals.RealUploadedBytes - body.Totals.RealUploadedAtLastAnnounceBytes
	return body
}

func (s *Server) handleGetExperiment(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, newExperimentBody(s.backend.ExperimentStatus()))
}

// seedingExperimentTorrentBody is one torrent's seeding claim next to what its
// last announce reported. RealLeftBytes is what the client computed;
// ReportedLeftBytes is what the tracker saw.
type seedingExperimentTorrentBody struct {
	InfoHash          string     `json:"info_hash"`
	Claimed           bool       `json:"claimed"`
	RealLeftBytes     int64      `json:"real_left_bytes"`
	ReportedLeftBytes int64      `json:"reported_left_bytes"`
	LastAnnounceAt    *time.Time `json:"last_announce_at"`
}

// seedingExperimentBody is the GET /api/v1/experiments/seeding response
// contract. The experiment is always on, so the response carries the mode in
// force and every registered torrent; there is no enabled field.
type seedingExperimentBody struct {
	Mode     string                         `json:"mode"`
	Torrents []seedingExperimentTorrentBody `json:"torrents"`
}

func newSeedingExperimentBody(status session.SeedingExperimentStatus) seedingExperimentBody {
	body := seedingExperimentBody{
		Mode:     string(status.Settings.Mode),
		Torrents: []seedingExperimentTorrentBody{},
	}
	for _, torrent := range status.Torrents {
		entry := seedingExperimentTorrentBody{
			InfoHash:          torrent.InfoHash,
			Claimed:           torrent.Claimed,
			RealLeftBytes:     torrent.RealLeft,
			ReportedLeftBytes: torrent.ReportedLeft,
		}
		if !torrent.LastAnnounceAt.IsZero() {
			lastAnnounce := torrent.LastAnnounceAt
			entry.LastAnnounceAt = &lastAnnounce
		}
		body.Torrents = append(body.Torrents, entry)
	}
	return body
}

func (s *Server) handleGetSeedingExperiment(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, newSeedingExperimentBody(s.backend.SeedingExperimentStatus()))
}

// downloadExperimentSettingsBody is the wire form of the download report
// settings in force.
type downloadExperimentSettingsBody struct {
	Mode  string  `json:"mode"`
	Ratio float64 `json:"ratio"`
}

// downloadExperimentTorrentBody is one torrent's real versus reported
// download comparison, the same shape as the upload experiment's:
// RealDownloadedBytes is live, and RealDownloadedAtLastAnnounceBytes is the
// same counter when the last announce was sent.
type downloadExperimentTorrentBody struct {
	InfoHash                          string     `json:"info_hash"`
	RealDownloadedBytes               int64      `json:"real_downloaded_bytes"`
	RealDownloadedAtLastAnnounceBytes int64      `json:"real_downloaded_at_last_announce_bytes"`
	ReportedDownloadedBytes           int64      `json:"reported_downloaded_bytes"`
	LastAnnounceAt                    *time.Time `json:"last_announce_at"`
}

// downloadExperimentBody is the GET /api/v1/experiments/download response
// contract. The experiment is always on, so the response always carries
// settings and counters; there is no enabled field.
type downloadExperimentBody struct {
	Settings downloadExperimentSettingsBody  `json:"settings"`
	Torrents []downloadExperimentTorrentBody `json:"torrents"`
}

func newDownloadExperimentBody(status session.DownloadExperimentStatus) downloadExperimentBody {
	body := downloadExperimentBody{
		Settings: downloadExperimentSettingsBody{
			Mode:  string(status.Settings.Mode),
			Ratio: status.Settings.Ratio,
		},
		Torrents: []downloadExperimentTorrentBody{},
	}
	for _, torrent := range status.Torrents {
		entry := downloadExperimentTorrentBody{
			InfoHash:                          torrent.InfoHash,
			RealDownloadedBytes:               torrent.RealDownloadedBytes,
			RealDownloadedAtLastAnnounceBytes: torrent.RealDownloadedAtLastAnnounceBytes,
			ReportedDownloadedBytes:           torrent.ReportedDownloadedBytes,
		}
		if !torrent.LastAnnounceAt.IsZero() {
			lastAnnounce := torrent.LastAnnounceAt
			entry.LastAnnounceAt = &lastAnnounce
		}
		body.Torrents = append(body.Torrents, entry)
	}
	return body
}

func (s *Server) handleGetDownloadExperiment(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, newDownloadExperimentBody(s.backend.DownloadExperimentStatus()))
}
