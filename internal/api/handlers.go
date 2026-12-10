package api

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/yakumioto/torrentfs-go/internal/filesystem"
	"github.com/yakumioto/torrentfs-go/internal/handoff"
	"github.com/yakumioto/torrentfs-go/internal/session"
)

type torrentResponse struct {
	ID       string `json:"id"`
	InfoHash string `json:"info_hash"`
	Name     string `json:"name"`
	Category string `json:"category"`
	State    string `json:"state"`
	// Activity is the connection state the session's allocator assigned to the
	// torrent: idle, probe, uploading, reading, or metadata. It says whether the
	// torrent is being used right now, which State cannot: State is a lifecycle
	// stage, not a completion or a usage class.
	Activity        string    `json:"activity"`
	TotalBytes      int64     `json:"total_bytes"`
	DownloadedBytes int64     `json:"downloaded_bytes"`
	UploadedBytes   int64     `json:"uploaded_bytes"`
	CachedBytes     int64     `json:"cached_bytes"`
	CreatedAt       time.Time `json:"created_at"`
	Favorite        bool      `json:"favorite"`
	// SeedingClaim is the experimental claim that the torrent is seeding. It
	// reports what the operator marked, not what the tracker was told: the
	// [experiments.seeding] mode decides that.
	SeedingClaim bool   `json:"seeding_claim"`
	Error        string `json:"error,omitempty"`
}

type categoryResponse struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

func newCategoryResponse(category session.CategoryView) categoryResponse {
	return categoryResponse{Name: category.Name, CreatedAt: category.CreatedAt}
}

// maxOlderThanDays bounds the prune window. time.Duration is int64
// nanoseconds, so multiplying a day count above this overflows before the
// session ever sees it; a wrapped value would prune using a far smaller cutoff
// than the client asked for.
const maxOlderThanDays = 106751

type pruneFailureResponse struct {
	TorrentID string `json:"torrent_id"`
	Error     string `json:"error"`
}

type pruneResponse struct {
	Operations        []operationResponse `json:"operations"`
	ExcludedFavorites int                 `json:"excluded_favorites"`
	// Failures is omitted when every candidate started deleting, so a clean run
	// and a run that could not start some deletions never have the same shape.
	Failures []pruneFailureResponse `json:"failures,omitempty"`
}

type operationResponse struct {
	OperationID string `json:"operation_id"`
	TorrentID   string `json:"torrent_id"`
	State       string `json:"state"`
	Error       string `json:"error,omitempty"`
	// ErrorCode is a stable machine-readable reason for a failed operation.
	ErrorCode string `json:"error_code,omitempty"`
	// Warning reports a non-fatal loss on a successful operation, such as a
	// stopped announce the tracker never received.
	Warning string `json:"warning,omitempty"`
}

func newOperationResponse(op session.Operation) operationResponse {
	return operationResponse{
		OperationID: op.ID,
		TorrentID:   op.TorrentID,
		State:       string(op.State),
		Error:       op.Error,
		ErrorCode:   op.ErrorCode,
		Warning:     op.Warning,
	}
}

type runtimeStatsResponse struct {
	StartedAt time.Time               `json:"started_at"`
	Version   string                  `json:"version"`
	Cache     runtimeCacheResponse    `json:"cache"`
	Transfer  runtimeTransferResponse `json:"transfer"`
	Prefetch  runtimePrefetchResponse `json:"prefetch"`
	// Staging reports the buffers of pieces that are downloading. They sit
	// outside the cache's capacity accounting, so this group is where the
	// memory a download holds before its piece is verified becomes visible.
	Staging runtimeStagingResponse `json:"staging"`
}

type runtimeStagingResponse struct {
	Pieces       int    `json:"pieces"`
	Bytes        int64  `json:"bytes"`
	LimitBytes   int64  `json:"limit_bytes"`
	Dropped      uint64 `json:"dropped"`
	DroppedBytes int64  `json:"dropped_bytes"`
}

type runtimeCacheResponse struct {
	UsedBytes                int64  `json:"used_bytes"`
	CapacityBytes            int64  `json:"capacity_bytes"`
	Hits                     uint64 `json:"hits"`
	Misses                   uint64 `json:"misses"`
	Evictions                uint64 `json:"evictions"`
	EvictedBytes             int64  `json:"evicted_bytes"`
	PutRejections            uint64 `json:"put_rejections"`
	PinReservationRejections uint64 `json:"pin_reservation_rejections"`
}

// runtimePrefetchResponse reports session-wide prefetch gauges. Per-piece
// indexes stay in the torrent status payload, where callers can scope them.
type runtimePrefetchResponse struct {
	BufferedBytes int64 `json:"buffered_bytes"`
	ActivePieces  int   `json:"active_pieces"`
	ActiveBytes   int64 `json:"active_bytes"`
}

type runtimeTransferResponse struct {
	DownloadedBytes int64 `json:"downloaded_bytes"`
	UploadedBytes   int64 `json:"uploaded_bytes"`
}

type pieceStatusResponse struct {
	Index       int   `json:"index"`
	Cached      bool  `json:"cached"`
	CachedBytes int64 `json:"cached_bytes"`
	Pinned      bool  `json:"pinned"`
}

type fileStatusResponse struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	PieceStart int    `json:"piece_start"`
	PieceEnd   int    `json:"piece_end"`
}

type torrentStatusResponse struct {
	Torrent       torrentResponse       `json:"torrent"`
	MetainfoReady bool                  `json:"metainfo_ready"`
	PieceLength   int64                 `json:"piece_length"`
	Pieces        []pieceStatusResponse `json:"pieces"`
	Files         []fileStatusResponse  `json:"files"`
	// SubtitleTargets and Subtitles are additive. Files keeps its payload-only
	// meaning, because every entry there carries a piece range.
	SubtitleTargets []subtitleTargetResponse `json:"subtitle_targets"`
	Subtitles       []subtitleResponse       `json:"subtitles"`
	Network         networkStatusResponse    `json:"network"`
}

// networkStatusResponse reports network visibility next to the piece data.
// Every field is additive; metainfo_ready keeps its original meaning.
type networkStatusResponse struct {
	EffectiveListenPort int                       `json:"effective_listen_port"`
	TotalPeers          int                       `json:"total_peers"`
	PendingPeers        int                       `json:"pending_peers"`
	ActivePeers         int                       `json:"active_peers"`
	ConnectedSeeders    int                       `json:"connected_seeders"`
	PieceComplete       int                       `json:"piece_complete"`
	Dht                 []dhtFamilyStatusResponse `json:"dht"`
}

type dhtFamilyStatusResponse struct {
	Family    string `json:"family"`
	LocalAddr string `json:"local_addr"`
	Nodes     int    `json:"nodes"`
	GoodNodes int    `json:"good_nodes"`
	Resolved  int    `json:"resolved"`
	Kept      int    `json:"kept"`
	Ready     bool   `json:"ready"`
	Error     string `json:"error,omitempty"`
}

func newTorrentResponse(view session.TorrentView) torrentResponse {
	return torrentResponse{
		ID:              view.ID,
		InfoHash:        view.InfoHash,
		Name:            view.Name,
		Category:        view.Category,
		State:           string(view.State),
		Activity:        view.Activity,
		TotalBytes:      view.TotalBytes,
		DownloadedBytes: view.DownloadedBytes,
		UploadedBytes:   view.UploadedBytes,
		CachedBytes:     view.CachedBytes,
		CreatedAt:       view.CreatedAt,
		Favorite:        view.Favorite,
		SeedingClaim:    view.SeedingClaim,
		Error:           view.Error,
	}
}

func newRuntimeStatsResponse(view session.RuntimeStatsView, version string) runtimeStatsResponse {
	return runtimeStatsResponse{
		StartedAt: view.StartedAt,
		Version:   version,
		Cache: runtimeCacheResponse{
			UsedBytes:                view.CacheUsedBytes,
			CapacityBytes:            view.CacheCapacityBytes,
			Hits:                     view.CacheHits,
			Misses:                   view.CacheMisses,
			Evictions:                view.CacheEvictions,
			EvictedBytes:             view.CacheEvictedBytes,
			PutRejections:            view.CachePutRejections,
			PinReservationRejections: view.CachePinReservationRejections,
		},
		Transfer: runtimeTransferResponse{
			DownloadedBytes: view.DownloadedBytes,
			UploadedBytes:   view.UploadedBytes,
		},
		Prefetch: runtimePrefetchResponse{
			BufferedBytes: view.PrefetchBufferedBytes,
			ActivePieces:  view.PrefetchActivePieces,
			ActiveBytes:   view.PrefetchActiveBytes,
		},
		Staging: runtimeStagingResponse{
			Pieces:       view.StagingPieces,
			Bytes:        view.StagingBytes,
			LimitBytes:   view.StagingLimitBytes,
			Dropped:      view.StagingDropped,
			DroppedBytes: view.StagingDroppedBytes,
		},
	}
}

func newTorrentStatusResponse(view session.TorrentStatusView) torrentStatusResponse {
	out := torrentStatusResponse{
		Torrent:         newTorrentResponse(view.Torrent),
		MetainfoReady:   view.MetainfoReady,
		PieceLength:     view.PieceLength,
		Pieces:          make([]pieceStatusResponse, len(view.Pieces)),
		Files:           make([]fileStatusResponse, len(view.Files)),
		SubtitleTargets: newSubtitleTargetResponses(view.SubtitleTargets),
		Subtitles:       newSubtitleResponses(view.Subtitles),
	}
	for i, piece := range view.Pieces {
		out.Pieces[i] = pieceStatusResponse{
			Index:       piece.Index,
			Cached:      piece.Cached,
			CachedBytes: piece.CachedBytes,
			Pinned:      piece.Pinned,
		}
	}
	for i, file := range view.Files {
		out.Files[i] = fileStatusResponse{
			Path:       file.Path,
			Size:       file.Size,
			PieceStart: file.PieceStart,
			PieceEnd:   file.PieceEnd,
		}
	}
	out.Network = newNetworkStatusResponse(view.Network)
	return out
}

func newNetworkStatusResponse(view session.NetworkStatus) networkStatusResponse {
	out := networkStatusResponse{
		EffectiveListenPort: view.EffectiveListenPort,
		TotalPeers:          view.TotalPeers,
		PendingPeers:        view.PendingPeers,
		ActivePeers:         view.ActivePeers,
		ConnectedSeeders:    view.ConnectedSeeders,
		PieceComplete:       view.PiecesComplete,
		Dht:                 make([]dhtFamilyStatusResponse, len(view.DhtFamilies)),
	}
	for i, family := range view.DhtFamilies {
		out.Dht[i] = dhtFamilyStatusResponse{
			Family:    family.Family,
			LocalAddr: family.LocalAddr,
			Nodes:     family.Nodes,
			GoodNodes: family.GoodNodes,
			Resolved:  family.Resolved,
			Kept:      family.Kept,
			Ready:     family.Ready,
			Error:     family.Error,
		}
	}
	return out
}

func (s *Server) handleAdd(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "missing or invalid Content-Type")
		return
	}

	var src session.Source
	limit := s.maxUploadBytes()
	switch mediaType {
	case "application/json":
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		var body struct {
			MagnetURI string `json:"magnet_uri"`
		}
		if err := decodeJSON(r.Body, &body); err != nil {
			if isTooLarge(err) {
				writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		if strings.TrimSpace(body.MagnetURI) == "" {
			writeError(w, http.StatusBadRequest, "magnet_uri is required")
			return
		}
		src = session.Source{MagnetURI: body.MagnetURI}
	case "multipart/form-data":
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		if err := r.ParseMultipartForm(limit); err != nil {
			if isTooLarge(err) {
				writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid multipart form")
			return
		}
		data, err := readUploadedTorrent(r)
		if err != nil {
			if isTooLarge(err) {
				writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
				return
			}
			writeError(w, http.StatusBadRequest, "missing .torrent file")
			return
		}
		src = session.Source{Metainfo: data}
	default:
		writeError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json or multipart/form-data")
		return
	}

	view, err := s.backend.AddTorrentAndPersist(r.Context(), src)
	if err != nil {
		writeSessionError(w, "add", err)
		return
	}
	writeJSON(w, http.StatusCreated, newTorrentResponse(*view))
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	views := s.backend.ListTorrents()
	out := make([]torrentResponse, 0, len(views))
	for _, view := range views {
		out = append(out, newTorrentResponse(view))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleListCategories(w http.ResponseWriter, r *http.Request) {
	backend, ok := s.backend.(CategoryBackend)
	if !ok {
		writeError(w, http.StatusInternalServerError, "categories unavailable")
		return
	}
	categories := backend.ListCategories()
	out := make([]categoryResponse, 0, len(categories))
	for _, category := range categories {
		out = append(out, newCategoryResponse(category))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateCategory(w http.ResponseWriter, r *http.Request) {
	backend, ok := s.backend.(CategoryBackend)
	if !ok {
		writeError(w, http.StatusInternalServerError, "categories unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUploadBytes())
	var body struct {
		Name *string `json:"name"`
	}
	if err := decodeJSON(r.Body, &body); err != nil {
		if isTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.Name == nil {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	category, err := backend.CreateCategory(r.Context(), *body.Name)
	if err != nil {
		writeSessionError(w, "create category", err)
		return
	}
	writeJSON(w, http.StatusCreated, newCategoryResponse(category))
}

func (s *Server) handleSetTorrentCategory(w http.ResponseWriter, r *http.Request) {
	backend, ok := s.backend.(CategoryBackend)
	if !ok {
		writeError(w, http.StatusInternalServerError, "categories unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUploadBytes())
	var body struct {
		Category *string `json:"category"`
	}
	if err := decodeJSON(r.Body, &body); err != nil {
		if isTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.Category == nil {
		writeError(w, http.StatusBadRequest, "category is required")
		return
	}
	view, err := backend.SetTorrentCategory(r.Context(), r.PathValue("id"), *body.Category)
	if err != nil {
		writeSessionError(w, "set torrent category", err)
		return
	}
	writeJSON(w, http.StatusOK, newTorrentResponse(view))
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, newRuntimeStatsResponse(s.backend.RuntimeStats(), s.version))
}

// healthResponse is the body of /healthz and /readyz. Reason is only set on a
// not-ready answer.
type healthResponse struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// handleHealthz proves only that the process and its HTTP stack are alive. It
// deliberately touches no subsystem: a failed liveness check means restart, not
// re-check.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, healthResponse{Status: "ok"})
}

// handleReadyz reports whether the process can serve reads. Soft state such as
// an unconfirmed durability status stays out of the decision.
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if s.readiness == nil {
		writeJSON(w, http.StatusOK, healthResponse{Status: "ready"})
		return
	}
	if err := s.readiness(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, healthResponse{Status: "not_ready", Reason: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, healthResponse{Status: "ready"})
}

func (s *Server) handleDetail(w http.ResponseWriter, r *http.Request) {
	view, err := s.backend.TorrentViewFor(r.PathValue("id"))
	if err != nil {
		writeSessionError(w, "get torrent", err)
		return
	}
	writeJSON(w, http.StatusOK, newTorrentResponse(view))
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	view, err := s.backend.TorrentStatusFor(r.PathValue("id"))
	if err != nil {
		writeSessionError(w, "get torrent status", err)
		return
	}
	writeJSON(w, http.StatusOK, newTorrentStatusResponse(view))
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	op, err := s.backend.DeleteTorrent(r.Context(), r.PathValue("id"))
	if err != nil {
		writeSessionError(w, "delete", err)
		return
	}
	writeJSON(w, http.StatusAccepted, newOperationResponse(*op))
}

func (s *Server) handleSetFavorite(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUploadBytes())
	var body struct {
		Favorite *bool `json:"favorite"`
	}
	if err := decodeJSON(r.Body, &body); err != nil {
		if isTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.Favorite == nil {
		writeError(w, http.StatusBadRequest, "favorite is required")
		return
	}
	view, err := s.backend.SetFavorite(r.Context(), r.PathValue("id"), *body.Favorite)
	if err != nil {
		writeSessionError(w, "set favorite", err)
		return
	}
	writeJSON(w, http.StatusOK, newTorrentResponse(view))
}

// handleSetSeedingClaim sets or clears the experimental seeding claim on one
// torrent. The claim persists with the torrent and reaches the tracker only
// while the seeding claim experiment reports in claim mode.
func (s *Server) handleSetSeedingClaim(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUploadBytes())
	var body struct {
		Claimed *bool `json:"claimed"`
	}
	if err := decodeJSON(r.Body, &body); err != nil {
		if isTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.Claimed == nil {
		writeError(w, http.StatusBadRequest, "claimed is required")
		return
	}
	view, err := s.backend.SetSeedingClaim(r.Context(), r.PathValue("id"), *body.Claimed)
	if err != nil {
		writeSessionError(w, "set seeding claim", err)
		return
	}
	writeJSON(w, http.StatusOK, newTorrentResponse(view))
}

func (s *Server) handlePrune(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxUploadBytes())
	var body struct {
		OlderThanDays *int `json:"older_than_days"`
	}
	if err := decodeJSON(r.Body, &body); err != nil {
		if isTooLarge(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.OlderThanDays == nil || *body.OlderThanDays < 1 || *body.OlderThanDays > maxOlderThanDays {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("older_than_days must be an integer between 1 and %d", maxOlderThanDays))
		return
	}
	result, err := s.backend.DeleteUnfavoritedOlderThan(r.Context(), time.Duration(*body.OlderThanDays)*24*time.Hour)
	if err != nil {
		writeSessionError(w, "prune", err)
		return
	}
	out := pruneResponse{
		Operations:        make([]operationResponse, 0, len(result.Operations)),
		ExcludedFavorites: result.ExcludedFavorites,
	}
	for _, op := range result.Operations {
		out.Operations = append(out.Operations, newOperationResponse(op))
	}
	for _, failure := range result.Failures {
		out.Failures = append(out.Failures, pruneFailureResponse{
			TorrentID: failure.TorrentID,
			Error:     failure.Error,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleOperation(w http.ResponseWriter, r *http.Request) {
	op, ok := s.backend.Operation(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "unknown operation")
		return
	}
	writeJSON(w, http.StatusOK, newOperationResponse(op))
}

func readUploadedTorrent(r *http.Request) ([]byte, error) {
	file, _, err := r.FormFile("file")
	if err != nil {
		// Accept a file part under a different field name as a fallback so
		// simple clients can post the .torrent as the only part.
		if r.MultipartForm == nil {
			return nil, err
		}
		for _, headers := range r.MultipartForm.File {
			if len(headers) == 0 {
				continue
			}
			f, err := headers[0].Open()
			if err != nil {
				return nil, err
			}
			defer func() { _ = f.Close() }()
			return io.ReadAll(f)
		}
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return io.ReadAll(file)
}

func writeSessionError(w http.ResponseWriter, action string, err error) {
	switch {
	case errors.Is(err, session.ErrCategoryExists):
		writeError(w, http.StatusConflict, "category already exists")
	case errors.Is(err, session.ErrCategoryNamespaceConflict):
		writeError(w, http.StatusConflict, "category name conflicts with an existing mount entry")
	case errors.Is(err, session.ErrUnknownCategory):
		writeError(w, http.StatusNotFound, "unknown category")
	case errors.Is(err, session.ErrInvalidCategory):
		writeError(w, http.StatusBadRequest, "invalid category name")
	case errors.Is(err, session.ErrDeleting):
		writeError(w, http.StatusConflict, "torrent is being deleted")
	case errors.Is(err, session.ErrHandoffUnconfigured):
		writeCodedError(w, http.StatusConflict, "handoff_unconfigured", "handoff target is not configured")
	case errors.Is(err, session.ErrHandoffInProgress):
		writeCodedError(w, http.StatusConflict, "handoff_in_progress", "torrent handoff is in progress")
	case errors.Is(err, handoff.ErrUnreachable), errors.Is(err, handoff.ErrAuthFailed), errors.Is(err, handoff.ErrRejected):
		writeCodedError(w, http.StatusBadGateway, session.HandoffErrorCode(err), err.Error())
	case errors.Is(err, session.ErrTorrentNotReady):
		writeError(w, http.StatusConflict, "torrent is not ready")
	case errors.Is(err, session.ErrNoPieceDownload):
		writeError(w, http.StatusNotFound, "no piece download for torrent")
	case errors.Is(err, session.ErrInvalidPieceDownloadRequest):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, session.ErrSubtitleNamespaceConflict):
		// The add is refused because it would move or shadow an existing managed
		// subtitle. The code is what the client acts on; the reason stays out of
		// the message so no host-side identity leaks.
		writeCodedError(w, http.StatusConflict, session.SubtitleCodeNamespaceConflict, "adding this torrent would break an existing managed subtitle")
	case errors.Is(err, session.ErrUnknownTorrent), errors.Is(err, filesystem.ErrNotFound):
		writeError(w, http.StatusNotFound, "unknown torrent")
	case errors.Is(err, session.ErrInvalidSource), errors.Is(err, filesystem.ErrInvalidName):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, action+" failed")
	}
}

func isTooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}
