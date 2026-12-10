// Command torrentfs exports a read-only torrent tree through FUSE or SMB.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"

	"github.com/yakumioto/torrentfs-go/internal/api"
	"github.com/yakumioto/torrentfs-go/internal/config"
	"github.com/yakumioto/torrentfs-go/internal/configcheck"
	"github.com/yakumioto/torrentfs-go/internal/configctl"
	"github.com/yakumioto/torrentfs-go/internal/configmigrate"
	"github.com/yakumioto/torrentfs-go/internal/filesystem"
	"github.com/yakumioto/torrentfs-go/internal/logging"
	"github.com/yakumioto/torrentfs-go/internal/memorybudget"
	"github.com/yakumioto/torrentfs-go/internal/session"
	"github.com/yakumioto/torrentfs-go/internal/smb"
	"github.com/yakumioto/torrentfs-go/internal/vfs"
)

const usageText = `torrentfs exposes BitTorrent files as a read-only FUSE or native SMB virtual tree
and serves a torrent management HTTP API.

Usage:
  torrentfs [-config <file>] <torrents-dir>
  torrentfs --version
  torrentfs config check [--config <file>]
  torrentfs config print [--config <file>] [--format toml|json] [--sources]

Commands:
  config check   Validate the configuration and report every problem on
                 standard error. It needs no torrents directory.
  config print   Print the effective configuration to standard output. A
                 password is printed as <redacted>; the output is a report,
                 not a configuration file.

Configuration:
  backend = "fuse", "smb", or "none" (HTTP-only default)
  username / password are the credentials: the SMB login name and the
    password shared by SMB and the HTTP login. Both are required for the SMB
    output; only the password is required for enabled HTTP authentication.
    Prefer the TORRENTFS_USERNAME and TORRENTFS_PASSWORD environment
    variables: a password in the configuration file is readable on disk and
    earns a startup warning.
  [fuse] fuse.mountpoint / fuse.strm_mountpoint / fuse.allow_other
  [smb] smb.listen_addr / smb.strm
  [strm] strm.base_url enables the signed streaming links

Flags:
  -config <file>          TOML configuration file
  -h, --help              show this help and exit

The configuration file also has an environment variable, TORRENTFS_CONFIG.
The -config argument wins over it, and there is no implicit search path: a
deployment that wants a configuration file says where it is.

SMB serves torrentfs and optionally torrentfs-strm directly without FUSE or Samba.
Its default container port is 1445; publish host TCP 445 to container TCP 1445.
Both file outputs are read-only: there is no metadata/ or stats/ control directory.
A single-file torrent appears directly; multi-file torrents retain their directory
layout. Management (add/delete/status) happens over the HTTP API. Unregistered
root .torrent files are ignored. Canonical metainfo is stored only at
<torrents-dir>/<infohash>.torrent; the .metadata directory stores internal state
and is never exported.

<torrents-dir> must be an existing directory. HTTP can run without a file output,
and SMB can run without HTTP unless STRM links are enabled. Non-loopback HTTP
listeners require http.auth. The FUSE STRM view can be mounted alone or beside the
original view. Mountpoints must not be identical or nested, including symbolic-link aliases.

Configuration precedence is the TORRENTFS_* environment variables, then TOML,
then defaults. Every configuration key has an environment variable derived from
its path: the path in upper case, dots replaced by underscores, under the
TORRENTFS_ prefix. An unknown TORRENTFS_* variable is a startup error, so a
misspelled name is reported instead of ignored. Send SIGINT or SIGTERM for
bounded shutdown.
`

// version is injected at build time with
// -ldflags "-X main.version=$(git describe --tags --always --dirty)".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the CLI and returns the process exit code: 0 on success, 1 on
// runtime errors, 2 on usage or configuration errors.
func run(args []string, stdout, stderr io.Writer) int {
	if err := config.RemovedFlagError(args); err != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", err)
		return 2
	}
	// The configuration commands work on the configuration alone, so they
	// come before the arguments of a start: they need no torrents directory.
	if len(args) > 0 && args[0] == "config" {
		return runConfigCommand(args[1:], stdout, stderr)
	}
	flags := flag.NewFlagSet("torrentfs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = io.WriteString(stderr, usageText) }

	var (
		configPath  = flags.String("config", "", "TOML configuration file")
		showVersion = flags.Bool("version", false, "print the build version and exit")
	)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "torrentfs %s\n", version)
		return 0
	}
	if len(flags.Args()) != 1 {
		_, _ = fmt.Fprintf(stderr, "torrentfs: exactly one existing torrents directory is required (got %d positional arguments)\n", len(flags.Args()))
		flags.Usage()
		return 2
	}
	torrentsDir := flags.Args()[0]
	if err := validateTorrentDir(torrentsDir); err != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", err)
		return 2
	}

	// The command-line argument wins over the environment variable, and the
	// environment variable wins over loading no file at all. There is no
	// implicit search path.
	configFile := config.ResolveConfigPath(*configPath)
	cfg, sources, err := loadConfig(configFile)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", err)
		return 2
	}

	var mountpoint, strmMountpoint string
	if cfg.Backend == config.BackendFUSE {
		mountpoint, strmMountpoint, err = validateMountpoints(cfg.FUSE.Mountpoint, cfg.FUSE.STRMMountpoint, cfg.STRM.BaseURL)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", err)
			return 2
		}
	}
	httpEnabled := cfg.HTTP.ListenAddr != ""

	logger, logLevelVar, err := logging.New(cfg.Log, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: initialize logging: %v\n", err)
		return 2
	}
	// The retired experiment sidecar is imported before the session starts, so
	// the first announce already uses the migrated values. A merge into the
	// configuration file changes the effective configuration, which is loaded
	// again; a read-only deployment keeps the sidecar as a runtime fallback.
	experimentSidecar, experimentErr := migrateLegacyExperimentSettings(configFile, torrentsDir, logger)
	if experimentErr != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", experimentErr)
		return 2
	}
	if experimentSidecar.Migrated {
		cfg, sources, err = loadConfig(configFile)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", err)
			return 2
		}
	}
	// The retired upload-rate sidecar is folded into the configuration before
	// the session reads it. It runs after the experiment migration because that
	// migration may reload the configuration file; running it first would drop
	// the in-memory fallback a read-only deployment keeps for this run. A
	// read-only deployment keeps the sidecar value for this run and the
	// migration warns; the next start after a successful write-back archives it.
	uploadRateMigration, err := configmigrate.MigrateUploadRate(configmigrate.Options{
		ConfigPath:  configFile,
		TorrentsDir: torrentsDir,
		Config:      cfg,
		Sources:     sources,
		Logger:      logger,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", err)
		return 2
	}
	cfg, sources = uploadRateMigration.Config, uploadRateMigration.Sources
	// A read-only deployment keeps the retired experiment sidecar as its
	// runtime values. Overlay them on the same configuration the HTTP
	// controller receives (the environment keeps its precedence), so the page
	// reports the effective values and sources the session actually runs.
	sources = applyLegacyExperimentRuntime(&cfg, sources, experimentSidecar.Runtime)
	logLevel := cfg.Log.Level
	if logLevel == "" {
		logLevel = "info"
	}
	logFormat := cfg.Log.Format
	if logFormat == "" {
		logFormat = "text"
	}
	logger.Info("torrentfs starting",
		"version", version,
		"torrents_dir", torrentsDir,
		"cache_capacity_bytes", cfg.Cache.CapacityBytes,
		"backend", cfg.Backend,
		"mountpoint", mountpoint,
		"strm_mountpoint", strmMountpoint,
		"http_listen_addr", cfg.HTTP.ListenAddr,
		"listen_port", cfg.Connections.ListenPort,
		"mount_uid", os.Getuid(),
		"mount_gid", os.Getgid(),
		"mount_allow_other", cfg.FUSE.AllowOther,
		"log_level", logLevel,
		"log_format", logFormat,
	)
	warnPlaintextPassword(logger, cfg, sources)
	logEffectiveConfig(logger, cfg, sources)
	memoryPlan := installMemoryPlan(logger, cfg)

	rootCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	experimentOptions, experimentErr := experimentSessionOptions(cfg, logger)
	if experimentErr != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", experimentErr)
		return 2
	}

	sess, err := session.New(cfg, torrentsDir,
		append([]session.Option{
			session.WithLogger(logger),
			session.WithStagingLimit(memoryPlan.StagingBytes),
		}, experimentOptions...)...)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", err)
		if errors.Is(err, config.ErrInvalid) {
			return 2
		}
		return 1
	}

	sequence := shutdownSequence{logger: logger, sess: sess}
	// The configuration controller is built whether or not HTTP is enabled:
	// the poll reloads a configuration file in a headless deployment too. The
	// log level and session appliers are independent of the server, so they are
	// registered before api.New; an applier that needs a server handle is
	// registered after New returns, which keeps the construction order one way.
	configController := configctl.New(configFile, cfg, sources, configctl.WithLogger(logger))
	registerAppliers := func(appliers ...configctl.Applier) error {
		for _, applier := range appliers {
			if err := configController.RegisterApplier(applier); err != nil {
				return err
			}
		}
		return nil
	}
	if err := registerAppliers(
		logging.NewLevelApplier(logLevelVar),
		session.NewConfigApplier(sess),
		session.NewUploadRateApplier(sess),
		session.NewExperimentApplier(sess),
		session.NewHandoffApplier(sess),
	); err != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: initialize configuration controller: %v\n", err)
		sequence.run()
		return 1
	}
	outputs := &outputReadiness{}
	fuseRequired, smbRequired := readinessRequirements(cfg.Backend, mountpoint, strmMountpoint)
	outputs.fuseRequired.Store(fuseRequired)
	outputs.smbRequired.Store(smbRequired)
	var apiServer *api.Server
	if httpEnabled {
		apiServer, err = api.New(cfg, sess,
			api.WithLogger(logger),
			api.WithConfigViewer(configController),
			api.WithConfigSaver(configController),
			api.WithVersion(version),
			api.WithReadiness(outputs.check),
		)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "torrentfs: initialize HTTP API: %v\n", err)
			sequence.run()
			if errors.Is(err, config.ErrInvalid) {
				return 2
			}
			return 1
		}
		sequence.api = apiServer
		if err := registerAppliers(
			api.NewMaxUploadApplier(apiServer),
			api.NewTokenTTLApplier(apiServer),
		); err != nil {
			_, _ = fmt.Fprintf(stderr, "torrentfs: initialize configuration controller: %v\n", err)
			sequence.run()
			return 1
		}
	}

	requests := []mountRequest{{mountpoint: mountpoint, backend: sess}}
	if strmMountpoint != "" {
		requests = append(requests, mountRequest{
			mountpoint: strmMountpoint,
			backend:    vfs.NewSTRMBackend(sess),
		})
	}
	sequence.mounts, err = mountFilesystems(requests, cfg.FUSE.AllowOther,
		func(path string, backend filesystem.Backend, options *fs.Options) (mountUnmounter, error) {
			server, mountErr := filesystem.Mount(path, backend, options)
			if mountErr != nil {
				logger.Error("fuse mount failed", "mountpoint", path, "err", mountErr)
			}
			return server, mountErr
		})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", err)
		sequence.run()
		return 1
	}
	outputs.setFuseMounts(len(sequence.mounts))
	outputs.watchMounts(sequence.mounts)

	serveErr := make(chan error, 2)
	if cfg.Backend == config.BackendSMB {
		shares := map[string]*vfs.Tree{smb.ShareName: vfs.New(sess)}
		if cfg.SMBSTRMEnabled() {
			shares[smb.STRMShareName] = vfs.New(vfs.NewSTRMBackend(sess))
		}
		native, startErr := smb.New(shares, smb.Options{Username: cfg.Username,
			Password: cfg.Password, ReadTimeout: time.Duration(cfg.Filesystem.ReadTimeout), Logger: logger})
		if startErr != nil {
			_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", startErr)
			sequence.run()
			return 1
		}
		listener, listenErr := net.Listen("tcp", cfg.SMB.ListenAddr)
		if listenErr != nil {
			_, _ = fmt.Fprintf(stderr, "torrentfs: smb listen: %v\n", listenErr)
			sequence.run()
			return 1
		}
		sequence.smb = native
		outputs.setSMBListening(true)
		go func() {
			err := unexpectedServeResult("smb", native.Serve(listener))
			outputs.setSMBListening(false)
			serveErr <- err
		}()
	}
	if apiServer != nil {
		go func() { serveErr <- unexpectedServeResult("http", apiServer.Serve(rootCtx, cfg.HTTP.ListenAddr)) }()
	}

	// A deployment that started without a configuration file has nothing to
	// watch. The poll runs beside the servers, and is stopped before the
	// shutdown sequence so a reload cannot race a closing component.
	var stopWatch context.CancelFunc
	var watchDone chan struct{}
	if configFile != "" {
		watchCtx, cancelWatch := context.WithCancel(rootCtx)
		stopWatch = cancelWatch
		watchDone = make(chan struct{})
		go func() {
			defer close(watchDone)
			configController.Watch(watchCtx)
		}()
	}

	var serveFailure error
	select {
	case <-signals:
	case serveFailure = <-serveErr:
	}

	if stopWatch != nil {
		stopWatch()
		<-watchDone
	}
	shutdown := sequence.run()
	cancel()

	if shutdown.unmount != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: %v\n", shutdown.unmount)
	}
	serveFailure = errors.Join(serveFailure, shutdown.api, shutdown.smb)
	if serveFailure != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: server: %v\n", serveFailure)
	}
	if shutdown.close != nil {
		_, _ = fmt.Fprintf(stderr, "torrentfs: close: %v\n", shutdown.close)
	}
	if shutdown.unmount != nil || serveFailure != nil || shutdown.close != nil {
		return 1
	}
	return 0
}

// httpShutdowner is the narrow API surface the shutdown sequence stops.
type httpShutdowner interface {
	Shutdown(context.Context) error
}

// sessionCloser is the narrow session surface the shutdown sequence closes.
type sessionCloser interface {
	Close(context.Context) error
}

// readinessRequirements reports which output backends this process is expected
// to serve. It follows the effective intent (the mountpoints actually handed to
// the mounter), not raw configuration: a non-fuse backend may keep a leftover
// mountpoint in the file, and that must not keep /readyz unready forever.
func readinessRequirements(backend config.Backend, mountpoint, strmMountpoint string) (fuse, smb bool) {
	return backend == config.BackendFUSE && (mountpoint != "" || strmMountpoint != ""), backend == config.BackendSMB
}

// outputReadiness tracks whether the configured output backends can serve.
// Only hard failures count: a mount that never happened or an SMB listener that
// stopped are different from a durability warning the user can ignore. Both
// flags are startup state; check does not re-probe a mount after it was made.
type outputReadiness struct {
	fuseMounts   atomic.Int64
	fuseLost     atomic.Bool
	fuseRequired atomic.Bool
	smbUp        atomic.Bool
	smbRequired  atomic.Bool
}

func (o *outputReadiness) setFuseMounts(n int)     { o.fuseMounts.Store(int64(n)) }
func (o *outputReadiness) setSMBListening(up bool) { o.smbUp.Store(up) }

// watchMounts flips readiness to not-ready when a mount ends. Shutdown stops
// HTTP before unmounting, so a Wait returning during a normal stop happens
// after the last readiness check; a mount that dies while serving keeps the
// process alive but unready, which is what the probe is for.
func (o *outputReadiness) watchMounts(mounts []mountedFilesystem) {
	for _, mounted := range mounts {
		waiter, ok := mounted.server.(interface{ Wait() })
		if !ok {
			continue
		}
		go func() {
			waiter.Wait()
			o.fuseLost.Store(true)
		}()
	}
}

func (o *outputReadiness) check() error {
	if o.fuseRequired.Load() && (o.fuseLost.Load() || o.fuseMounts.Load() <= 0) {
		return errors.New("fuse mountpoint is not mounted")
	}
	if o.smbRequired.Load() && !o.smbUp.Load() {
		return errors.New("smb listener is not serving")
	}
	return nil
}

// mountUnmounter is the narrow FUSE surface the shutdown sequence unmounts.
type mountUnmounter interface {
	Unmount() error
}

type mountRequest struct {
	mountpoint string
	backend    filesystem.Backend
}

type mountedFilesystem struct {
	mountpoint string
	server     mountUnmounter
}

// mountFilesystems keeps successful mounts even if a later mount fails, so the
// caller can clean them up after stopping HTTP and closing the session.
func mountFilesystems(requests []mountRequest, allowOther bool, mount func(string, filesystem.Backend, *fs.Options) (mountUnmounter, error)) ([]mountedFilesystem, error) {
	var mounts []mountedFilesystem
	for _, request := range requests {
		if request.mountpoint == "" {
			continue
		}
		// Mount modifies Options; each view needs its own options and inode space.
		options := &fs.Options{
			UID: uint32(os.Getuid()),
			GID: uint32(os.Getgid()),
		}
		options.MountOptions.AllowOther = allowOther
		server, err := mount(request.mountpoint, request.backend, options)
		if err != nil {
			return mounts, fmt.Errorf("mount %s: %w", request.mountpoint, err)
		}
		mounts = append(mounts, mountedFilesystem{mountpoint: request.mountpoint, server: server})
	}
	return mounts, nil
}

// defaultUnmountTimeout bounds the FUSE unmount stage. Unmount takes no
// context and no timeout, and it ends only when the FUSE connection reaches
// ENODEV. A peer mount namespace still holding a propagated copy of the mount
// keeps that connection alive, so Unmount would otherwise park in its
// event-loop Wait for as long as the peer lives.
const defaultUnmountTimeout = 30 * time.Second

// errUnmountTimeout reports that the unmount stage exceeded its deadline and
// was abandoned. The goroutine running Unmount is still parked in the
// event-loop Wait and cannot be cancelled; it ends only when the process does.
var errUnmountTimeout = errors.New("unmount did not complete")

// shutdownSequence stops a running torrentfs instance. The order is fixed and
// observable: stop the HTTP API, close the session, and only then unmount the
// FUSE servers. Closing the session first cancels and drains outstanding reads,
// so Unmount does not block on FUSE requests still waiting for data.
type shutdownSequence struct {
	logger *slog.Logger
	api    httpShutdowner
	smb    httpShutdowner
	sess   sessionCloser
	mounts []mountedFilesystem

	// unmountTimeout overrides defaultUnmountTimeout; zero or negative uses
	// the default. It is the seam unit tests use to inject a short deadline.
	unmountTimeout time.Duration
}

// shutdownResult carries one error per stage so each can be reported
// separately; a failed stage never skips the stages after it.
type shutdownResult struct {
	smb     error
	api     error
	close   error
	unmount error
}

func (s shutdownSequence) run() shutdownResult {
	logger := s.logger
	if logger == nil {
		logger = logging.Discard()
	}
	logger.Info("shutting down")
	var result shutdownResult
	if s.smb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		result.smb = s.smb.Shutdown(ctx)
		cancel()
	}
	if s.api != nil {
		result.api = s.api.Shutdown(context.Background())
	}
	if s.sess != nil {
		result.close = s.sess.Close(context.Background())
	}
	result.unmount = s.unmount()

	var failures []error
	var failedStages []string
	if result.smb != nil {
		failedStages = append(failedStages, "smb")
		failures = append(failures, fmt.Errorf("smb: %w", result.smb))
	}
	if result.api != nil {
		failedStages = append(failedStages, "http-api")
		failures = append(failures, fmt.Errorf("http api: %w", result.api))
	}
	if result.close != nil {
		failedStages = append(failedStages, "session")
		failures = append(failures, fmt.Errorf("session: %w", result.close))
	}
	if result.unmount != nil {
		failedStages = append(failedStages, "fuse-unmount")
		failures = append(failures, fmt.Errorf("fuse unmount: %w", result.unmount))
	}
	if len(failures) == 0 {
		logger.Info("stopped")
	} else {
		logger.Error("shutdown incomplete", slog.Any("stages", failedStages), "err", errors.Join(failures...))
	}
	return result
}

// unmount starts every Unmount concurrently under one deadline. Unmount has no
// context: a peer namespace holding a propagated copy leaves the call blocked
// in its event-loop Wait. Expiry reports each pending path without waiting an
// additional timeout for the next mount; process exit releases those goroutines.
func (s shutdownSequence) unmount() error {
	if len(s.mounts) == 0 {
		return nil
	}
	type outcome struct {
		index int
		err   error
	}
	timeout := s.effectiveUnmountTimeout()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	done := make(chan outcome, len(s.mounts))
	pending := make(map[int]bool, len(s.mounts))
	failures := make([]error, len(s.mounts))
	for index, mount := range s.mounts {
		pending[index] = true
		go func() { done <- outcome{index: index, err: mount.server.Unmount()} }()
	}
	recordOutcome := func(completed outcome) {
		delete(pending, completed.index)
		if completed.err != nil {
			failures[completed.index] = fmt.Errorf("unmount %s: %w", s.mounts[completed.index].mountpoint, completed.err)
		}
	}
	for len(pending) != 0 {
		select {
		case completed := <-done:
			recordOutcome(completed)
		case <-timer.C:
			// Preserve results already queued when the shared deadline fired.
			for len(pending) != 0 {
				select {
				case completed := <-done:
					recordOutcome(completed)
				default:
					for index := range pending {
						failures[index] = fmt.Errorf("unmount %s did not return within %s: another mount namespace may still hold a propagated copy of the FUSE mount; check `findmnt -T <mountpoint>` and `fuser -vm <mountpoint>` and see README: %w", s.mounts[index].mountpoint, timeout, errUnmountTimeout)
					}
					return errors.Join(failures...)
				}
			}
		}
	}
	return errors.Join(failures...)
}

func (s shutdownSequence) effectiveUnmountTimeout() time.Duration {
	if s.unmountTimeout > 0 {
		return s.unmountTimeout
	}
	return defaultUnmountTimeout
}

// validateMountpoints adds no checks to the original-file-only mode. STRM
// requires existing, canonical directories so aliases cannot hide either view.
func validateMountpoints(mountpoint, strmMountpoint, baseURL string) (string, string, error) {
	if strmMountpoint == "" {
		return mountpoint, strmMountpoint, nil
	}
	if baseURL == "" {
		return "", "", errors.New("strm.base_url is required with fuse.strm_mountpoint")
	}
	canonical := func(name, path string) (string, error) {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", fmt.Errorf("%s %q: %w", name, path, err)
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			return "", fmt.Errorf("%s %q must be an existing directory: %w", name, path, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return "", fmt.Errorf("%s %q: %w", name, path, err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%s %q must be an existing directory", name, path)
		}
		return resolved, nil
	}
	strmPath, err := canonical("STRM mountpoint", strmMountpoint)
	if err != nil {
		return "", "", err
	}
	if mountpoint == "" {
		return "", strmPath, nil
	}
	filesPath, err := canonical("mountpoint", mountpoint)
	if err != nil {
		return "", "", err
	}
	contains := func(parent, child string) bool {
		relative, err := filepath.Rel(parent, child)
		return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
	}
	if contains(filesPath, strmPath) || contains(strmPath, filesPath) {
		return "", "", fmt.Errorf("mountpoints %q and %q must not be the same or nested", filesPath, strmPath)
	}
	return filesPath, strmPath, nil
}

func validateTorrentDir(path string) error {
	if path == "" {
		return errors.New("torrents directory is required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("torrents directory %q must be an existing directory: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("torrents path %q must be an existing directory", path)
	}
	return nil
}

func unexpectedServeResult(name string, err error) error {
	if err == nil {
		return fmt.Errorf("%s server stopped unexpectedly", name)
	}
	return fmt.Errorf("%s server: %w", name, err)
}

// warnPlaintextPassword reports that the password came from a configuration
// file, where it stays readable on disk.
//
// The warning names the key but never the password value. A password the
// environment supplied is not warned about: the environment keeps it out of
// the configuration file.
func warnPlaintextPassword(logger *slog.Logger, cfg config.Config, sources config.Sources) {
	if cfg.Password == "" || !sources.FromFile("password") {
		return
	}
	logger.Warn("the password comes from the configuration file and is readable on disk; " +
		"prefer the TORRENTFS_PASSWORD environment variable")
}

// logEffectiveConfig records the effective configuration.
//
// The record names every configuration key, its effective value and the
// input the value came from, so a user who asks why a setting did not take
// effect reads the answer out of the log instead of guessing. The secret
// values are redacted.
func logEffectiveConfig(logger *slog.Logger, cfg config.Config, sources config.Sources) {
	logger.Info("effective configuration", config.Summary(cfg, sources))
}

// loadConfig loads the configuration and reports where every effective value
// came from.
func loadConfig(path string) (config.Config, config.Sources, error) {
	cfg, sources, err := configcheck.Load(path)
	if err != nil {
		if path == "" {
			return cfg, sources, fmt.Errorf("load config: %w", err)
		}
		return cfg, sources, fmt.Errorf("load config %q: %w", path, err)
	}
	return cfg, sources, nil
}

// installMemoryPlan derives the process memory plan from the configured cache
// capacity, installs the heap limit it names, and returns the plan so the
// session stages pieces inside the budget the same plan derived.
//
// The cache capacity bounds the resident payload, not the process: the runtime
// keeps a headroom above that payload, and a piece that is downloading is
// staged outside the cache's capacity accounting. Deriving all three from the
// one configured number is what keeps an 8 GiB capacity from settling at 14 GiB
// of resident memory.
func installMemoryPlan(logger *slog.Logger, cfg config.Config) memorybudget.Plan {
	plan := memorybudget.Derive(cfg.Cache.CapacityBytes.Int64())
	plan.Apply()
	logger.Info("memory plan installed", "plan", plan)
	available, ok := memorybudget.Available()
	if !ok {
		return plan
	}
	overrun := plan.Overrun(available)
	if overrun <= 0 {
		return plan
	}
	logger.Warn("memory plan exceeds the memory available to this process",
		"plan", plan,
		"available_bytes", available,
		"overrun_bytes", overrun,
		"suggested_capacity_bytes", memorybudget.SuggestCapacity(available),
	)
	return plan
}
