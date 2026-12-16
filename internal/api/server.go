// Package api serves the torrent management HTTP API on top of a session.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yakumioto/torrentfs-go/internal/auth"
	"github.com/yakumioto/torrentfs-go/internal/config"
	"github.com/yakumioto/torrentfs-go/internal/logging"
	"github.com/yakumioto/torrentfs-go/internal/session"
	"github.com/yakumioto/torrentfs-go/web"
)

// Backend is the narrow session surface the API needs. Keeping it small lets
// tests drive the handlers with a fake instead of a real BitTorrent client.
type Backend interface {
	AddTorrentAndPersist(ctx context.Context, src session.Source) (*session.TorrentView, error)
	ListTorrents() []session.TorrentView
	TorrentViewFor(id string) (session.TorrentView, error)
	TorrentStatusFor(id string) (session.TorrentStatusView, error)
	DeleteTorrent(ctx context.Context, id string) (*session.Operation, error)
	UploadSubtitle(ctx context.Context, id, videoPath, fileName string, src io.Reader, maxBytes int64) (session.SubtitleUploadResponse, error)
	DeleteSubtitle(ctx context.Context, id, path string) error
	SetFavorite(ctx context.Context, id string, favorite bool) (session.TorrentView, error)
	SetSeedingClaim(ctx context.Context, id string, claimed bool) (session.TorrentView, error)
	DeleteUnfavoritedOlderThan(ctx context.Context, olderThan time.Duration) (session.PruneResult, error)
	Operation(id string) (session.Operation, bool)
	RuntimeStats() session.RuntimeStatsView
	ExperimentStatus() session.ExperimentStatus
	SeedingExperimentStatus() session.SeedingExperimentStatus
	DownloadExperimentStatus() session.DownloadExperimentStatus
}

// CategoryBackend is the optional category management surface. Keeping it
// separate lets existing payload-only API fakes continue to serve legacy routes.
type CategoryBackend interface {
	ListCategories() []session.CategoryView
	CreateCategory(ctx context.Context, name string) (session.CategoryView, error)
	SetTorrentCategory(ctx context.Context, id, category string) (session.TorrentView, error)
}

// Server is the torrent management HTTP service.
// Option configures an API Server.
type Option func(*serverOptions)

type serverOptions struct {
	logger       *slog.Logger
	configViewer ConfigViewer
	configSaver  ConfigSaver
	readiness    func() error
	version      string
}

// WithReadiness supplies the output-backend readiness probe behind /readyz.
// A nil probe means the HTTP surface is the only output and is ready as soon as
// it can answer, which suits tests and HTTP-only deployments.
func WithReadiness(probe func() error) Option {
	return func(options *serverOptions) { options.readiness = probe }
}

// WithVersion sets the build version echoed by /api/v1/stats and the startup
// log. It defaults to "dev" for builds that do not inject one.
func WithVersion(version string) Option {
	return func(options *serverOptions) { options.version = version }
}

// WithLogger routes API lifecycle and authentication logs to l.
func WithLogger(l *slog.Logger) Option {
	return func(options *serverOptions) {
		options.logger = l
	}
}

type Server struct {
	backend      Backend
	auth         *auth.Service
	readiness    func() error
	version      string
	maxUpload    atomic.Int64
	logger       *slog.Logger
	configViewer ConfigViewer
	configSaver  ConfigSaver
	handler      http.Handler
	http         *http.Server
	loginLimiter *loginLimiter

	mu       sync.RWMutex
	listener net.Listener

	streamEnabled  bool
	streamCtx      context.Context
	streamCancel   context.CancelFunc
	streamSlots    chan struct{}
	trustedProxies []netip.Prefix
	shutdownOnce   sync.Once
	shutdownErr    error
}

// New builds a server for cfg. A listener is created only by Serve.
func New(cfg config.Config, backend Backend, opts ...Option) (*Server, error) {
	options := serverOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	logger := options.logger
	if logger == nil {
		logger = logging.Discard()
	}
	version := options.version
	if version == "" {
		version = "dev"
	}
	s := &Server{
		backend:       backend,
		logger:        logger,
		configViewer:  options.configViewer,
		configSaver:   options.configSaver,
		readiness:     options.readiness,
		version:       version,
		streamEnabled: cfg.STRM.BaseURL != "",
	}
	s.maxUpload.Store(cfg.HTTP.MaxUploadBytes.Int64())
	trustedProxies, err := parseTrustedProxies(cfg.HTTP.TrustedProxies)
	if err != nil {
		return nil, fmt.Errorf("api: invalid trusted proxy: %w", err)
	}
	s.trustedProxies = trustedProxies
	if cfg.HTTP.Auth.Enabled {
		hash, err := cfg.PasswordHash()
		if err != nil {
			err = fmt.Errorf("api: initialize authentication: %w", err)
			s.logger.Error("http auth initialization failed", "stage", "authentication", "err", err)
			return nil, err
		}
		service, err := auth.New(cfg.HTTP.Auth, hash)
		if err != nil {
			err = fmt.Errorf("api: initialize authentication: %w", err)
			s.logger.Error("http auth initialization failed", "stage", "authentication", "err", err)
			return nil, err
		}
		s.auth = service
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("POST /api/v1/torrents", s.handleAdd)
	mux.HandleFunc("GET /api/v1/torrents", s.handleList)
	mux.HandleFunc("GET /api/v1/categories", s.handleListCategories)
	mux.HandleFunc("POST /api/v1/categories", s.handleCreateCategory)
	mux.HandleFunc("GET /api/v1/stats", s.handleStats)
	mux.HandleFunc("GET /api/v1/config", s.handleGetConfig)
	mux.HandleFunc("PUT /api/v1/config", s.handleSaveConfig)
	mux.HandleFunc("GET /api/v1/experiments/upload", s.handleGetExperiment)
	mux.HandleFunc("GET /api/v1/experiments/seeding", s.handleGetSeedingExperiment)
	mux.HandleFunc("GET /api/v1/experiments/download", s.handleGetDownloadExperiment)
	mux.HandleFunc("GET /api/v1/torrents/{id}/status", s.handleStatus)
	mux.HandleFunc("PUT /api/v1/torrents/{id}/piece-download", s.handleStartPieceDownload)
	mux.HandleFunc("GET /api/v1/torrents/{id}/piece-download", s.handleGetPieceDownload)
	mux.HandleFunc("DELETE /api/v1/torrents/{id}/piece-download", s.handleCancelPieceDownload)
	mux.HandleFunc("GET /api/v1/torrents/{id}", s.handleDetail)
	mux.HandleFunc("DELETE /api/v1/torrents/{id}", s.handleDelete)
	mux.HandleFunc("PUT /api/v1/torrents/{id}/subtitles", s.handleUploadSubtitle)
	mux.HandleFunc("DELETE /api/v1/torrents/{id}/subtitles", s.handleDeleteSubtitle)
	mux.HandleFunc("POST /api/v1/torrents/{id}/handoff", s.handleHandoffTorrent)
	mux.HandleFunc("GET /api/v1/handoff", s.handleGetHandoffTarget)
	mux.HandleFunc("POST /api/v1/handoff/test", s.handleTestHandoffTarget)
	mux.HandleFunc("PUT /api/v1/torrents/{id}/favorite", s.handleSetFavorite)
	mux.HandleFunc("PUT /api/v1/torrents/{id}/seeding-claim", s.handleSetSeedingClaim)
	mux.HandleFunc("PUT /api/v1/torrents/{id}/category", s.handleSetTorrentCategory)
	mux.HandleFunc("POST /api/v1/torrents/prune", s.handlePrune)
	mux.HandleFunc("GET /api/v1/operations/{id}", s.handleOperation)
	s.loginLimiter = newLoginLimiter(time.Now)
	s.streamCtx, s.streamCancel = context.WithCancel(context.Background())
	s.streamSlots = make(chan struct{}, maxConcurrentStreams)
	s.handler = s.dispatchRoutes(s.authenticate(mux), http.HandlerFunc(s.handleStream), web.Handler())
	s.http = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		// ReadTimeout bounds the whole request including the body, so it has to
		// cover the largest upload: 10 MiB over a 0.3 Mbit/s link still fits in
		// five minutes, while a slow-drip client cannot hold a connection open
		// indefinitely. WriteTimeout stays unset on purpose: it would cut off
		// long /stream responses that are still making progress.
		ReadTimeout: 5 * time.Minute,
		IdleTimeout: 120 * time.Second,
	}
	return s, nil
}

// Handler returns the wrapped handler, for use with httptest.
func (s *Server) Handler() http.Handler { return s.handler }

// Addr reports the address Serve bound.
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// Serve listens on cfg.HTTP.ListenAddr and serves until ctx is cancelled or
// Shutdown is called.
func (s *Server) Serve(ctx context.Context, listenAddr string) error {
	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		s.logger.Error("http api listen failed", "addr", listenAddr, "err", err)
		return fmt.Errorf("api: listen %s: %w", listenAddr, err)
	}
	s.mu.Lock()
	s.listener = listener
	s.mu.Unlock()
	s.logger.Info("http api listening", "addr", listener.Addr().String())

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = s.Shutdown(context.Background())
		case <-done:
		}
	}()

	err = s.http.Serve(listener)
	close(done)
	if errors.Is(err, http.ErrServerClosed) {
		s.logger.Info("http api stopped", "addr", listener.Addr().String())
		return nil
	}
	s.logger.Error("http api stopped", "addr", listener.Addr().String(), "err", err)
	return err
}

// Shutdown cancels streaming reads before draining requests. A bounded drain
// followed by Close also releases a response blocked writing to a slow client;
// cancelling a reader alone cannot interrupt that network write.
func (s *Server) Shutdown(ctx context.Context) error {
	s.shutdownOnce.Do(func() {
		s.logger.Info("http api shutting down")
		s.streamCancel()
		shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		s.shutdownErr = s.http.Shutdown(shutdownCtx)
		if s.shutdownErr != nil {
			s.shutdownErr = errors.Join(s.shutdownErr, s.http.Close())
		}
		if s.auth != nil {
			s.auth.Close()
		}
		if s.shutdownErr == nil {
			s.logger.Info("http api shut down")
		}
	})
	return s.shutdownErr
}

// dispatchRoutes routes the health checks before any fallback, so a liveness or
// readiness check can never be answered by the single-page app. They bypass the
// auth middleware on purpose: an orchestrator has no credentials, which matches
// the signed-URL precedent already used by /stream.
func (s *Server) dispatchRoutes(apiHandler, streamHandler, staticHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			s.serveHealth(w, r, s.handleHealthz)
			return
		case "/readyz":
			s.serveHealth(w, r, s.handleReadyz)
			return
		}
		if r.URL.Path == "/stream" || strings.HasPrefix(r.URL.Path, "/stream/") {
			streamHandler.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			apiHandler.ServeHTTP(w, r)
			return
		}
		staticHandler.ServeHTTP(w, r)
	})
}

// serveHealth answers a health check with GET or HEAD only, so a POST gets the
// same 405 the API routes would return instead of a silent 200.
func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request, handler http.HandlerFunc) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	handler(w, r)
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.auth == nil {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == loginPath {
			next.ServeHTTP(w, r)
			return
		}
		token, ok := authorizationToken(r)
		if !ok {
			s.logAuthRejected(r, errors.New("missing or malformed bearer token"))
			writeUnauthorized(w)
			return
		}
		renew := r.Method != http.MethodPost || r.URL.Path != logoutPath
		principal, _, err := s.auth.Authenticate(token, renew)
		if err != nil {
			s.logAuthRejected(r, err)
			writeUnauthorized(w)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), principalContextKey{}, principal))
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logAuthRejected(r *http.Request, err error) {
	s.logger.Warn("http auth rejected",
		"remote", r.RemoteAddr,
		"method", r.Method,
		"path", r.URL.Path,
		"err", err,
	)
}

func authorizationToken(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	return token, ok && strings.EqualFold(scheme, "Bearer") && token != ""
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "unauthorized")
}

type principalContextKey struct{}

// PrincipalFromContext returns the authenticated principal attached by the API middleware.
func PrincipalFromContext(ctx context.Context) (auth.Principal, bool) {
	principal, ok := ctx.Value(principalContextKey{}).(auth.Principal)
	return principal, ok
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func decodeJSON(r io.Reader, value any) error {
	return json.NewDecoder(r).Decode(value)
}
