package api_test

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/yakumioto/torrentfs-go/internal/api"
	"github.com/yakumioto/torrentfs-go/internal/config"
	"github.com/yakumioto/torrentfs-go/internal/session"
)

type fakeBackend struct {
	mu sync.Mutex

	addSrc  session.Source
	addView *session.TorrentView
	addErr  error

	views      []session.TorrentView
	detailView session.TorrentView
	viewErr    error

	statusView session.TorrentStatusView
	statusErr  error

	deleteOp  *session.Operation
	deleteErr error

	subtitleID             string
	subtitleVideoPath      string
	subtitleFileName       string
	subtitleBody           []byte
	subtitleMaxBytes       int64
	subtitleErr            error
	subtitleUploadResponse session.SubtitleUploadResponse

	deleteSubtitleID    string
	deleteSubtitlePath  string
	deleteSubtitleErr   error
	deleteSubtitleCalls int

	setFavoriteID    string
	setFavoriteValue bool
	setFavoriteView  session.TorrentView
	setFavoriteErr   error

	setSeedingClaimID    string
	setSeedingClaimValue bool
	setSeedingClaimCalls int
	setSeedingClaimView  session.TorrentView
	setSeedingClaimErr   error

	categories         []session.CategoryView
	createCategoryName string
	createCategoryView session.CategoryView
	createCategoryErr  error
	setCategoryID      string
	setCategoryValue   string
	setCategoryView    session.TorrentView
	setCategoryErr     error
	pruneOlderThan     time.Duration
	pruneResult        session.PruneResult
	pruneErr           error

	runtimeStats session.RuntimeStatsView
	ops          map[string]session.Operation

	experimentStatus session.ExperimentStatus
	seedingStatus    session.SeedingExperimentStatus
	downloadStatus   session.DownloadExperimentStatus

	pieceDownloadID      string
	pieceDownloadRanges  []session.PieceRange
	pieceDownloadTimeout time.Duration
	pieceDownloadStatus  session.PieceDownloadStatus
	pieceDownloadErr     error

	pieceDownloadStatusID  string
	pieceDownloadStatusVal session.PieceDownloadStatus
	pieceDownloadStatusErr error

	cancelPieceDownloadID  string
	cancelPieceDownloadErr error
}

func (f *fakeBackend) AddTorrentAndPersist(_ context.Context, src session.Source) (*session.TorrentView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addSrc = src
	if f.addErr != nil {
		return nil, f.addErr
	}
	return f.addView, nil
}

func (f *fakeBackend) ListTorrents() []session.TorrentView {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.views
}

func (f *fakeBackend) TorrentViewFor(string) (session.TorrentView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.detailView, f.viewErr
}

func (f *fakeBackend) TorrentStatusFor(string) (session.TorrentStatusView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statusView, f.statusErr
}

func (f *fakeBackend) DeleteTorrent(_ context.Context, _ string) (*session.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	return f.deleteOp, nil
}

func (f *fakeBackend) UploadSubtitle(_ context.Context, id, videoPath, fileName string, src io.Reader, maxBytes int64) (session.SubtitleUploadResponse, error) {
	f.mu.Lock()
	f.subtitleID = id
	f.subtitleVideoPath = videoPath
	f.subtitleFileName = fileName
	f.subtitleMaxBytes = maxBytes
	err := f.subtitleErr
	f.mu.Unlock()
	body, readErr := io.ReadAll(src)
	f.mu.Lock()
	f.subtitleBody = body
	f.mu.Unlock()
	if readErr != nil {
		return session.SubtitleUploadResponse{}, readErr
	}
	if err != nil {
		return session.SubtitleUploadResponse{}, err
	}
	return f.subtitleUploadResponse, nil
}

func (f *fakeBackend) DeleteSubtitle(_ context.Context, id, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteSubtitleID = id
	f.deleteSubtitlePath = path
	f.deleteSubtitleCalls++
	return f.deleteSubtitleErr
}

func (f *fakeBackend) SetFavorite(_ context.Context, id string, favorite bool) (session.TorrentView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setFavoriteID = id
	f.setFavoriteValue = favorite
	if f.setFavoriteErr != nil {
		return session.TorrentView{}, f.setFavoriteErr
	}
	return f.setFavoriteView, nil
}

func (f *fakeBackend) ListCategories() []session.CategoryView {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.categories
}

func (f *fakeBackend) CreateCategory(_ context.Context, name string) (session.CategoryView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCategoryName = name
	if f.createCategoryErr != nil {
		return session.CategoryView{}, f.createCategoryErr
	}
	return f.createCategoryView, nil
}

func (f *fakeBackend) SetTorrentCategory(_ context.Context, id, category string) (session.TorrentView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setCategoryID = id
	f.setCategoryValue = category
	if f.setCategoryErr != nil {
		return session.TorrentView{}, f.setCategoryErr
	}
	return f.setCategoryView, nil
}

func (f *fakeBackend) DeleteUnfavoritedOlderThan(_ context.Context, olderThan time.Duration) (session.PruneResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pruneOlderThan = olderThan
	if f.pruneErr != nil {
		return session.PruneResult{}, f.pruneErr
	}
	return f.pruneResult, nil
}

func (f *fakeBackend) Operation(id string) (session.Operation, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	op, ok := f.ops[id]
	return op, ok
}

func (f *fakeBackend) RuntimeStats() session.RuntimeStatsView {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runtimeStats
}

func (f *fakeBackend) ExperimentStatus() session.ExperimentStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.experimentStatus
}

func (f *fakeBackend) SeedingExperimentStatus() session.SeedingExperimentStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seedingStatus
}

func (f *fakeBackend) DownloadExperimentStatus() session.DownloadExperimentStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.downloadStatus
}

func (f *fakeBackend) SetSeedingClaim(_ context.Context, id string, claimed bool) (session.TorrentView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setSeedingClaimID = id
	f.setSeedingClaimValue = claimed
	f.setSeedingClaimCalls++
	if f.setSeedingClaimErr != nil {
		return session.TorrentView{}, f.setSeedingClaimErr
	}
	return f.setSeedingClaimView, nil
}

func (f *fakeBackend) StartPieceDownload(_ context.Context, id string, ranges []session.PieceRange, timeout time.Duration) (session.PieceDownloadStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pieceDownloadID = id
	f.pieceDownloadRanges = ranges
	f.pieceDownloadTimeout = timeout
	if f.pieceDownloadErr != nil {
		return session.PieceDownloadStatus{}, f.pieceDownloadErr
	}
	return f.pieceDownloadStatus, nil
}

func (f *fakeBackend) PieceDownloadStatus(id string) (session.PieceDownloadStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pieceDownloadStatusID = id
	if f.pieceDownloadStatusErr != nil {
		return session.PieceDownloadStatus{}, f.pieceDownloadStatusErr
	}
	return f.pieceDownloadStatusVal, nil
}

func (f *fakeBackend) CancelPieceDownload(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelPieceDownloadID = id
	return f.cancelPieceDownloadErr
}

func newTestServer(t *testing.T, backend api.Backend, tune func(*config.Config)) *api.Server {
	t.Helper()
	cfg := config.Default()
	if tune != nil {
		tune(&cfg)
	}
	srv, err := api.New(cfg, backend)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	return srv
}

func do(t *testing.T, srv *api.Server, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestAddMagnetJSON(t *testing.T) {
	view := session.TorrentView{
		ID:              "abc",
		InfoHash:        "abc",
		Name:            "magnet task",
		State:           session.StateAdding,
		DownloadedBytes: 2048,
		UploadedBytes:   1024,
		CreatedAt:       time.Now().UTC(),
	}
	backend := &fakeBackend{addView: &view}
	srv := newTestServer(t, backend, nil)

	body := `{"magnet_uri":"magnet:?xt=urn:btih:` + strings.Repeat("a", 40) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := do(t, srv, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", rec.Code, rec.Body.String())
	}
	if backend.addSrc.MagnetURI == "" || backend.addSrc.Metainfo != nil {
		t.Fatalf("backend source = %+v, want a magnet source", backend.addSrc)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got["id"] != "abc" || got["info_hash"] != "abc" || got["state"] != "adding" {
		t.Fatalf("response = %v, want id/info_hash abc and state adding", got)
	}
	if got["downloaded_bytes"] != float64(2048) || got["uploaded_bytes"] != float64(1024) {
		t.Fatalf("transfer counters = %v/%v, want 2048/1024", got["downloaded_bytes"], got["uploaded_bytes"])
	}
}

func TestAddTorrentMultipart(t *testing.T) {
	view := session.TorrentView{ID: "abc", InfoHash: "abc", State: session.StateReady}
	backend := &fakeBackend{addView: &view}
	srv := newTestServer(t, backend, nil)

	payload := []byte("pretend torrent bytes")
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", "sample.torrent")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(payload); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents", &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := do(t, srv, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(backend.addSrc.Metainfo, payload) {
		t.Fatalf("backend metainfo = %q, want %q", backend.addSrc.Metainfo, payload)
	}
}

func TestAddRejectsBadRequests(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		want        int
	}{
		{"invalid json", "application/json", "{", http.StatusBadRequest},
		{"missing magnet", "application/json", `{}`, http.StatusBadRequest},
		{"unsupported type", "text/plain", "hello", http.StatusUnsupportedMediaType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t, &fakeBackend{}, nil)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", tt.contentType)
			if rec := do(t, srv, req); rec.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

func TestAddConflictWhileDeleting(t *testing.T) {
	backend := &fakeBackend{addErr: session.ErrDeleting}
	srv := newTestServer(t, backend, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents", strings.NewReader(`{"magnet_uri":"magnet:?xt=urn:btih:x"}`))
	req.Header.Set("Content-Type", "application/json")
	if rec := do(t, srv, req); rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
}

func TestAddRejectsOversizedUpload(t *testing.T) {
	backend := &fakeBackend{}
	srv := newTestServer(t, backend, func(cfg *config.Config) {
		cfg.HTTP.MaxUploadBytes = 8
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents", strings.NewReader(`{"magnet_uri":"`+strings.Repeat("a", 64)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	if rec := do(t, srv, req); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413; body %s", rec.Code, rec.Body.String())
	}
}

func TestRuntimeStatsReturnsSessionSnapshot(t *testing.T) {
	startedAt := time.Date(2026, 9, 23, 9, 0, 0, 0, time.UTC)
	backend := &fakeBackend{runtimeStats: session.RuntimeStatsView{
		StartedAt:          startedAt,
		CacheUsedBytes:     123,
		CacheCapacityBytes: 456,
		DownloadedBytes:    789,
		UploadedBytes:      321,
	}}
	srv := newTestServer(t, backend, nil)

	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got struct {
		StartedAt time.Time `json:"started_at"`
		Cache     struct {
			UsedBytes     int64 `json:"used_bytes"`
			CapacityBytes int64 `json:"capacity_bytes"`
		} `json:"cache"`
		Transfer struct {
			DownloadedBytes int64 `json:"downloaded_bytes"`
			UploadedBytes   int64 `json:"uploaded_bytes"`
		} `json:"transfer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode stats: %v", err)
	}
	if !got.StartedAt.Equal(startedAt) || got.Cache.UsedBytes != 123 || got.Cache.CapacityBytes != 456 ||
		got.Transfer.DownloadedBytes != 789 || got.Transfer.UploadedBytes != 321 {
		t.Fatalf("stats = %+v, want session snapshot", got)
	}
}

func TestListTorrentsReturnsFields(t *testing.T) {
	backend := &fakeBackend{views: []session.TorrentView{{
		ID:              "abc",
		InfoHash:        "abc",
		Name:            "task",
		Category:        "movies",
		State:           session.StateReady,
		TotalBytes:      100,
		DownloadedBytes: 2048,
		UploadedBytes:   1024,
		CachedBytes:     100,
		CreatedAt:       time.Now().UTC(),
		Error:           "",
	}}}
	srv := newTestServer(t, backend, nil)
	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/torrents", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("list length = %d, want 1", len(got))
	}
	for _, key := range []string{"id", "info_hash", "name", "category", "state", "total_bytes", "downloaded_bytes", "uploaded_bytes", "cached_bytes", "created_at", "favorite"} {
		if _, ok := got[0][key]; !ok {
			t.Fatalf("list entry missing %q: %v", key, got[0])
		}
	}
	if got[0]["downloaded_bytes"] != float64(2048) || got[0]["uploaded_bytes"] != float64(1024) {
		t.Fatalf("list transfer counters = %v/%v, want 2048/1024", got[0]["downloaded_bytes"], got[0]["uploaded_bytes"])
	}
	// The removed completion fields must not reappear: they reported anacrolix's
	// lagging completion view, which a memory-only cache cannot honour.
	for _, key := range []string{"completed_bytes", "progress"} {
		if _, ok := got[0][key]; ok {
			t.Fatalf("list entry still exposes removed field %q: %v", key, got[0])
		}
	}
}

func TestTorrentDetailAndStatus(t *testing.T) {
	view := session.TorrentView{
		ID:              strings.Repeat("a", 40),
		InfoHash:        strings.Repeat("a", 40),
		Name:            "payload",
		State:           session.StateReady,
		TotalBytes:      100,
		DownloadedBytes: 4096,
		UploadedBytes:   512,
		CachedBytes:     42,
		CreatedAt:       time.Now().UTC(),
	}
	backend := &fakeBackend{
		detailView: view,
		statusView: session.TorrentStatusView{
			Torrent:       view,
			MetainfoReady: true,
			PieceLength:   64,
			Pieces: []session.PieceStatus{{
				Index:       0,
				Cached:      true,
				CachedBytes: 64,
				Pinned:      true,
			}},
			Files: []session.FileStatus{{Path: "payload", Size: 100, PieceStart: 0, PieceEnd: 2}},
		},
	}
	srv := newTestServer(t, backend, nil)

	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/torrents/"+view.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var detail map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detail["id"] != view.ID || detail["state"] != string(session.StateReady) {
		t.Fatalf("detail = %v, want torrent response", detail)
	}
	if detail["cached_bytes"] != float64(42) {
		t.Fatalf("detail cached_bytes = %v, want 42", detail["cached_bytes"])
	}
	if detail["downloaded_bytes"] != float64(4096) || detail["uploaded_bytes"] != float64(512) {
		t.Fatalf("detail transfer counters = %v/%v, want 4096/512", detail["downloaded_bytes"], detail["uploaded_bytes"])
	}

	rec = do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/torrents/"+view.ID+"/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Torrent struct {
			DownloadedBytes int64 `json:"downloaded_bytes"`
			UploadedBytes   int64 `json:"uploaded_bytes"`
		} `json:"torrent"`
		MetainfoReady bool  `json:"metainfo_ready"`
		PieceLength   int64 `json:"piece_length"`
		Pieces        []struct {
			Index       int   `json:"index"`
			Cached      bool  `json:"cached"`
			CachedBytes int64 `json:"cached_bytes"`
			Pinned      bool  `json:"pinned"`
		} `json:"pieces"`
		Files []struct {
			Path       string `json:"path"`
			PieceStart int    `json:"piece_start"`
			PieceEnd   int    `json:"piece_end"`
		} `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if got.Torrent.DownloadedBytes != 4096 || got.Torrent.UploadedBytes != 512 {
		t.Fatalf("status transfer counters = %d/%d, want 4096/512", got.Torrent.DownloadedBytes, got.Torrent.UploadedBytes)
	}
	if !got.MetainfoReady || got.PieceLength != 64 || len(got.Pieces) != 1 ||
		got.Pieces[0].Index != 0 || !got.Pieces[0].Cached || got.Pieces[0].CachedBytes != 64 || !got.Pieces[0].Pinned {
		t.Fatalf("status pieces = %+v, want one cached pinned piece", got.Pieces)
	}
	if len(got.Files) != 1 || got.Files[0].Path != "payload" || got.Files[0].PieceStart != 0 || got.Files[0].PieceEnd != 2 {
		t.Fatalf("status files = %+v, want one piece range", got.Files)
	}
}

func TestTorrentStatusPendingAndUnknown(t *testing.T) {
	id := strings.Repeat("b", 40)
	view := session.TorrentView{ID: id, InfoHash: id, State: session.StateAdding}
	backend := &fakeBackend{statusView: session.TorrentStatusView{
		Torrent: view,
		Pieces:  []session.PieceStatus{},
		Files:   []session.FileStatus{},
	}}
	srv := newTestServer(t, backend, nil)
	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/torrents/"+id+"/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("pending status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var pending map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pending); err != nil {
		t.Fatalf("decode pending status: %v", err)
	}
	if pending["metainfo_ready"] != false {
		t.Fatalf("pending metainfo_ready = %v, want false", pending["metainfo_ready"])
	}
	if pieces, ok := pending["pieces"].([]any); !ok || len(pieces) != 0 {
		t.Fatalf("pending pieces = %v, want []", pending["pieces"])
	}

	backend.statusErr = session.ErrUnknownTorrent
	rec = do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/torrents/missing/status", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
}

func TestDeleteReturnsAcceptedOperation(t *testing.T) {
	backend := &fakeBackend{deleteOp: &session.Operation{
		ID:        "op-1",
		TorrentID: "abc",
		State:     session.StateDeleting,
	}}
	srv := newTestServer(t, backend, nil)
	rec := do(t, srv, httptest.NewRequest(http.MethodDelete, "/api/v1/torrents/abc", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body %s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["operation_id"] != "op-1" || got["state"] != "deleting" {
		t.Fatalf("response = %v, want operation_id op-1 and state deleting", got)
	}
}

func TestDeleteUnknownTorrent(t *testing.T) {
	backend := &fakeBackend{deleteErr: session.ErrUnknownTorrent}
	srv := newTestServer(t, backend, nil)
	rec := do(t, srv, httptest.NewRequest(http.MethodDelete, "/api/v1/torrents/does-not-exist", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestOperationLookup(t *testing.T) {
	backend := &fakeBackend{ops: map[string]session.Operation{
		"op-1": {ID: "op-1", TorrentID: "abc", State: session.StateDeleted, Warning: "stopped announce: tracker unavailable"},
	}}
	srv := newTestServer(t, backend, nil)

	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/operations/op-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["operation_id"] != "op-1" || got["state"] != "deleted" {
		t.Fatalf("operation = %v, want op-1/deleted", got)
	}
	if got["warning"] != "stopped announce: tracker unavailable" {
		t.Fatalf("operation warning = %v, want the non-fatal flush warning", got["warning"])
	}

	rec = do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/operations/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing operation status = %d, want 404", rec.Code)
	}
}

func TestServerAgainstRealSession(t *testing.T) {
	work := t.TempDir()
	torrentsDir := filepath.Join(work, "torrents")
	if err := os.MkdirAll(torrentsDir, 0o755); err != nil {
		t.Fatalf("make torrents dir: %v", err)
	}
	cfg := config.Default()

	sess, err := session.New(cfg, torrentsDir)
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	defer func() {
		if err := sess.Close(context.Background()); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	srv, err := api.New(cfg, sess)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}

	torrentBytes := buildTestTorrent(t, "payload.bin", []byte("api end to end payload"))
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", "payload.torrent")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(torrentBytes); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents", &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := do(t, srv, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add status = %d, want 201; body %s", rec.Code, rec.Body.String())
	}
	var added struct {
		ID       string `json:"id"`
		InfoHash string `json:"info_hash"`
		Name     string `json:"name"`
		State    string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &added); err != nil {
		t.Fatalf("decode add: %v", err)
	}
	if added.Name != "payload.bin" || added.InfoHash == "" {
		t.Fatalf("add response = %+v, want name and info hash", added)
	}

	rec = do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/torrents", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200", rec.Code)
	}
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list) != 1 || list[0]["id"] != added.ID {
		t.Fatalf("list = %v, want the added torrent", list)
	}

	rec = do(t, srv, httptest.NewRequest(http.MethodDelete, "/api/v1/torrents/"+added.ID, nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("delete status = %d, want 202; body %s", rec.Code, rec.Body.String())
	}
	var op struct {
		OperationID string `json:"operation_id"`
		State       string `json:"state"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &op); err != nil {
		t.Fatalf("decode delete: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for op.State == string(session.StateDeleting) {
		if time.Now().After(deadline) {
			t.Fatal("delete operation never finished")
		}
		time.Sleep(10 * time.Millisecond)
		rec = do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/operations/"+op.OperationID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("operation status = %d, want 200", rec.Code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &op); err != nil {
			t.Fatalf("decode operation: %v", err)
		}
	}
	if op.State != string(session.StateDeleted) {
		t.Fatalf("operation state = %s, want deleted", op.State)
	}

	rec = do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/torrents", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("final list status = %d, want 200", err)
	}
	list = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode final list: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("final list = %v, want empty", list)
	}
}

func buildTestTorrent(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	const pieceLength = 256 << 10
	sum := sha1.Sum(data)
	info := metainfo.Info{
		Name:        name,
		Length:      int64(len(data)),
		PieceLength: pieceLength,
		Pieces:      sum[:],
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatalf("encode info: %v", err)
	}
	mi := metainfo.MetaInfo{InfoBytes: bencode.Bytes(infoBytes)}
	out, err := bencode.Marshal(mi)
	if err != nil {
		t.Fatalf("encode metainfo: %v", err)
	}
	return out
}

func TestSetFavoriteEndpoint(t *testing.T) {
	id := strings.Repeat("b", 40)
	backend := &fakeBackend{setFavoriteView: session.TorrentView{
		ID:       id,
		InfoHash: id,
		Name:     "payload",
		State:    session.StateReady,
		Favorite: true,
	}}
	srv := newTestServer(t, backend, nil)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/torrents/"+id+"/favorite", strings.NewReader(`{"favorite":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := do(t, srv, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if backend.setFavoriteID != id || !backend.setFavoriteValue {
		t.Fatalf("backend call = (%q, %v), want (%q, true)", backend.setFavoriteID, backend.setFavoriteValue, id)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["favorite"] != true {
		t.Fatalf("response favorite = %v, want true", got["favorite"])
	}
}

func TestSetFavoriteRejectsMissingField(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"missing favorite", `{}`},
		{"invalid json", `{`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t, &fakeBackend{}, nil)
			req := httptest.NewRequest(http.MethodPut, "/api/v1/torrents/"+strings.Repeat("b", 40)+"/favorite", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			if rec := do(t, srv, req); rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestSetFavoriteMapsUnknownTorrentTo404(t *testing.T) {
	backend := &fakeBackend{setFavoriteErr: session.ErrUnknownTorrent}
	srv := newTestServer(t, backend, nil)

	req := httptest.NewRequest(http.MethodPut, "/api/v1/torrents/"+strings.Repeat("b", 40)+"/favorite", strings.NewReader(`{"favorite":false}`))
	req.Header.Set("Content-Type", "application/json")
	if rec := do(t, srv, req); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
}

func TestCategoryEndpoints(t *testing.T) {
	id := strings.Repeat("a", 40)
	createdAt := time.Date(2026, 9, 28, 8, 0, 0, 0, time.UTC)
	backend := &fakeBackend{
		categories:         []session.CategoryView{{Name: "movies", CreatedAt: createdAt}},
		createCategoryView: session.CategoryView{Name: "series", CreatedAt: createdAt},
		setCategoryView:    session.TorrentView{ID: id, InfoHash: id, Name: "Movie1.mp4", Category: "movies", State: session.StateReady},
	}
	srv := newTestServer(t, backend, nil)

	rec := do(t, srv, httptest.NewRequest(http.MethodGet, "/api/v1/categories", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list categories status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var listed []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode categories: %v", err)
	}
	if len(listed) != 1 || listed[0]["name"] != "movies" {
		t.Fatalf("categories = %v, want movies", listed)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/categories", strings.NewReader(`{"name":"series"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = do(t, srv, req)
	if rec.Code != http.StatusCreated || backend.createCategoryName != "series" {
		t.Fatalf("create category status/name = %d/%q, want 201/series; body %s", rec.Code, backend.createCategoryName, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPut, "/api/v1/torrents/"+id+"/category", strings.NewReader(`{"category":"movies"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = do(t, srv, req)
	if rec.Code != http.StatusOK || backend.setCategoryID != id || backend.setCategoryValue != "movies" {
		t.Fatalf("set category status/call = %d/%q/%q, want 200/%s/movies; body %s", rec.Code, backend.setCategoryID, backend.setCategoryValue, id, rec.Body.String())
	}
	var updated map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated torrent: %v", err)
	}
	if updated["category"] != "movies" {
		t.Fatalf("updated category = %v, want movies", updated["category"])
	}
}

func TestCategoryEndpointRejectsMissingFieldsAndMapsErrors(t *testing.T) {
	id := strings.Repeat("b", 40)
	tests := []struct {
		name string
		path string
		body string
		want int
		err  error
	}{
		{name: "create missing", path: "/api/v1/categories", body: `{}`, want: http.StatusBadRequest},
		{name: "assign missing", path: "/api/v1/torrents/" + id + "/category", body: `{}`, want: http.StatusBadRequest},
		{name: "invalid category", path: "/api/v1/categories", body: `{"name":"a/b"}`, want: http.StatusBadRequest, err: session.ErrInvalidCategory},
		{name: "unknown category", path: "/api/v1/torrents/" + id + "/category", body: `{"category":"missing"}`, want: http.StatusNotFound, err: session.ErrUnknownCategory},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &fakeBackend{}
			if tt.err != nil {
				if errors.Is(tt.err, session.ErrInvalidCategory) {
					backend.createCategoryErr = tt.err
				} else {
					backend.setCategoryErr = tt.err
				}
			}
			srv := newTestServer(t, backend, nil)
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			if strings.Contains(tt.path, "/torrents/") {
				req.Method = http.MethodPut
			}
			req.Header.Set("Content-Type", "application/json")
			if rec := do(t, srv, req); rec.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

func TestPruneEndpoint(t *testing.T) {
	backend := &fakeBackend{pruneResult: session.PruneResult{
		Operations: []session.Operation{{
			ID:        "op-1",
			TorrentID: strings.Repeat("c", 40),
			State:     session.StateDeleting,
		}},
		ExcludedFavorites: 2,
	}}
	srv := newTestServer(t, backend, nil)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents/prune", strings.NewReader(`{"older_than_days":30}`))
	req.Header.Set("Content-Type", "application/json")
	rec := do(t, srv, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if backend.pruneOlderThan != 30*24*time.Hour {
		t.Fatalf("backend age = %s, want 720h", backend.pruneOlderThan)
	}
	var got struct {
		Operations        []map[string]any `json:"operations"`
		ExcludedFavorites int              `json:"excluded_favorites"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Operations) != 1 || got.Operations[0]["operation_id"] != "op-1" {
		t.Fatalf("operations = %v, want one op-1", got.Operations)
	}
	if got.ExcludedFavorites != 2 {
		t.Fatalf("excluded_favorites = %d, want 2", got.ExcludedFavorites)
	}
	// A clean run must not carry a failures key, so it can never be read as a
	// run that failed to start some deletions.
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := raw["failures"]; ok {
		t.Fatalf("clean prune run exposed a failures key: %v", raw)
	}
}

func TestPruneEndpointReportsFailures(t *testing.T) {
	backend := &fakeBackend{pruneResult: session.PruneResult{
		Operations: []session.Operation{{
			ID:        "op-1",
			TorrentID: strings.Repeat("c", 40),
			State:     session.StateDeleting,
		}},
		ExcludedFavorites: 1,
		Failures: []session.PruneFailure{{
			TorrentID: strings.Repeat("d", 40),
			Error:     "session: write state: read-only file system",
		}},
	}}
	srv := newTestServer(t, backend, nil)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents/prune", strings.NewReader(`{"older_than_days":30}`))
	req.Header.Set("Content-Type", "application/json")
	rec := do(t, srv, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Operations        []map[string]any `json:"operations"`
		ExcludedFavorites int              `json:"excluded_favorites"`
		Failures          []map[string]any `json:"failures"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Operations) != 1 {
		t.Fatalf("operations = %v, want the one deletion that did start", got.Operations)
	}
	if len(got.Failures) != 1 {
		t.Fatalf("failures = %v, want one entry", got.Failures)
	}
	if got.Failures[0]["torrent_id"] != strings.Repeat("d", 40) {
		t.Fatalf("failure torrent_id = %v, want %s", got.Failures[0]["torrent_id"], strings.Repeat("d", 40))
	}
	if got.Failures[0]["error"] == "" || got.Failures[0]["error"] == nil {
		t.Fatalf("failure carries no error: %v", got.Failures[0])
	}
	if got.ExcludedFavorites != 1 {
		t.Fatalf("excluded_favorites = %d, want 1", got.ExcludedFavorites)
	}
}

// The cap itself must still be accepted, and must reach the session as a
// positive duration rather than a wrapped one.
func TestPruneAcceptsTheDayCap(t *testing.T) {
	backend := &fakeBackend{}
	srv := newTestServer(t, backend, nil)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents/prune", strings.NewReader(`{"older_than_days":106751}`))
	req.Header.Set("Content-Type", "application/json")
	if rec := do(t, srv, req); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if want := time.Duration(106751) * 24 * time.Hour; backend.pruneOlderThan != want {
		t.Fatalf("backend age = %s, want %s", backend.pruneOlderThan, want)
	}
	if backend.pruneOlderThan <= 0 {
		t.Fatalf("backend age = %s, want a positive duration", backend.pruneOlderThan)
	}
}

func TestPruneRejectsInvalidDays(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"missing", `{}`},
		{"zero", `{"older_than_days":0}`},
		{"negative", `{"older_than_days":-1}`},
		{"fractional", `{"older_than_days":1.5}`},
		{"invalid json", `{`},
		// One day past the cap: multiplying this into a time.Duration would
		// wrap to a negative value and prune far more than requested.
		{"over the day cap", `{"older_than_days":106752}`},
		{"far over the day cap", `{"older_than_days":213504}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t, &fakeBackend{}, nil)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents/prune", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			if rec := do(t, srv, req); rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
		})
	}
}
