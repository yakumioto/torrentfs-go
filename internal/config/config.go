// Package config defines torrentfs runtime settings and their TOML loader.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrInvalid identifies a configuration value that violates its contract.
	ErrInvalid = errors.New("invalid configuration")

	errRequired         = errors.New("value is required")
	errPortRange        = errors.New("must be between 0 and 65535")
	errCapacityRange    = errors.New("must be between 1 and the cache watermark safety limit")
	errProxyURL         = errors.New("must be a valid URL")
	errProxyScheme      = errors.New("must use socks5:// or socks5h://")
	errProxyHost        = errors.New("must include a proxy host")
	errProxyPort        = errors.New("proxy port must be between 1 and 65535")
	errPeerIDPrefixSize = errors.New("must be at most 20 bytes")
	errTrackerUserAgent = errors.New("must not contain carriage return or line feed")
	errListenAddr       = errors.New("must be a host:port address")
	errPositive         = errors.New("must be positive")
	errNonNegative      = errors.New("must not be negative")
	errAddressFamilies  = errors.New("must not disable IPv4 and IPv6 at the same time")
	errBootstrapNode    = errors.New("must be a host:port address with a port between 1 and 65535")
	errAuthTokenTTLMax  = errors.New("must not exceed 24 hours")
	errExposedNoAuth    = errors.New("exposing a non-loopback address requires enabled http.auth")
	errLogLevel         = errors.New("must be one of debug, info, warn, error")
	errLogFormat        = errors.New("must be one of text, json")
	errNoOutput         = errors.New("at least one output must be enabled: set http.listen_addr, or set backend to fuse or smb")
)

const (
	defaultCacheCapacityBytes int64 = 2 << 30
	defaultHTTPListenAddr           = "127.0.0.1:8080"
	defaultSMBListenAddr            = "0.0.0.0:1445"
	defaultMaxUploadBytes     int64 = 10 << 20
	defaultStreamLinkTTL            = 720 * time.Hour
	// defaultPrefetchWindowBytes is the default read-ahead window: the amount
	// of the file ahead of the playback cursor the session tries to hold.
	defaultPrefetchWindowBytes int64 = 32 << 20
	// defaultPrefetchBudgetBytes caps concurrent read-ahead downloads. It
	// equals four 4 MiB pieces, the limit the fixed piece count used before it
	// became a byte budget.
	defaultPrefetchBudgetBytes int64 = 16 << 20
	defaultLogLevel                  = "info"
	defaultLogFormat                 = "text"
	// defaultReadingConns is the connection allowance for a torrent that is
	// being read. It is generous enough to stream, and is granted per torrent
	// instead of being taken from a session-wide budget.
	defaultReadingConns = 50
	// defaultUploadingConns is the allowance while a torrent is uploading but
	// nobody is reading it. A popular torrent can serve several peers at once,
	// while an idle one never enters the uploading state at all.
	defaultUploadingConns = 10
	// defaultReadGrace is how long a torrent keeps its reading allowance after
	// its last file handle closes, so a seek, a pause or a player reconnect
	// does not tear down and rebuild the peer connections.
	defaultReadGrace = 2 * time.Minute

	// maxPasswordBytes is the longest password bcrypt accepts. A longer
	// password is truncated by bcrypt, so the configuration rejects it
	// instead of silently accepting a weaker password than the user wrote.
	maxPasswordBytes = 72
)

// ValidationError identifies the configuration field that failed validation.
type ValidationError struct {
	Field string
	Cause error
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("config: %s: %v", e.Field, e.Cause)
}

func (e *ValidationError) Unwrap() error {
	return e.Cause
}

func (e *ValidationError) Is(target error) bool {
	return target == ErrInvalid
}

func invalid(field string, cause error) error {
	return &ValidationError{Field: field, Cause: cause}
}

// ParseLogLevel parses one of the documented process log levels.
func ParseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, errLogLevel
	}
}

// Config holds torrentfs runtime settings.
type Config struct {
	// Backend selects the output backend: none, fuse, or smb.
	Backend Backend `toml:"backend" enum:"none,fuse,smb" component:"process"`
	// Username is the login name the SMB output accepts. The HTTP login does
	// not check a user name, so the key is only required for the SMB output.
	Username string `toml:"username" component:"auth"`
	// Password is the plaintext password shared by the SMB output and the
	// HTTP login. It is required for the SMB output and for enabled HTTP
	// authentication, and it has no default.
	Password string `toml:"password" secret:"true" component:"auth"`
	// Connections groups the network settings of the torrent session.
	Connections Connections `toml:"connections"`
	// Proxy groups the optional outbound proxy settings.
	Proxy Proxy `toml:"proxy"`
	// Cache groups the in-memory piece cache settings.
	Cache Cache `toml:"cache"`
	// Identity groups the client identity values.
	Identity Identity `toml:"identity"`
	// HTTP groups the optional torrent-management HTTP service settings.
	HTTP HTTP `toml:"http"`
	// STRM groups the optional signed HTTP streaming settings.
	STRM STRM `toml:"strm"`
	// Log groups the process log settings.
	Log Log `toml:"log"`
	// Filesystem groups the settings that describe the file output as a whole.
	Filesystem Filesystem `toml:"filesystem"`
	// FUSE groups the settings of the read-only FUSE file output.
	FUSE FUSE `toml:"fuse"`
	// SMB groups the settings of the built-in read-only SMB file output.
	SMB SMB `toml:"smb"`
	// UploadRate groups the session-wide aggregate upload limit and its
	// optional daily window.
	UploadRate UploadRate `toml:"upload_rate"`
	// Experiments groups the settings of the experimental features.
	Experiments Experiments `toml:"experiments"`
	// Handoff groups the settings of handing a torrent off to an external
	// downloader.
	Handoff Handoff `toml:"handoff"`
}

// Experiments groups the settings of the experimental features.
type Experiments struct {
	// Upload groups the settings of the upload statistics experiment.
	Upload UploadExperiment `toml:"upload"`
	// Seeding groups the settings of the seeding claim experiment.
	Seeding SeedingExperiment `toml:"seeding"`
	// Download groups the settings of the download report experiment.
	Download DownloadExperiment `toml:"download"`
}

// DownloadExperiment groups the settings of the download report experiment.
//
// The experiment answers one question: does a tracker notice a peer that
// reports less downloaded traffic than it actually received? The experiment is
// always on: baseline reports the client's real counters and records ground
// truth, so there is no configuration switch that turns the experiment off.
// Like the upload statistics experiment it belongs to a tracker the operator
// runs: pointing a rewriting mode at a third-party tracker misreports that
// tracker's statistics.
type DownloadExperiment struct {
	// Mode selects the reporting model: baseline or underreport. It defaults
	// to baseline, the control arm that reports the real counters. There is no
	// inference: a ratio needs its mode or the experiment refuses to start.
	Mode string `toml:"mode" enum:"baseline,underreport" component:"experiment" hotapply:"true"`
	// Ratio scales the reported downloaded counter in underreport mode: the
	// announce reports real downloaded times this factor, in the range (0, 1].
	Ratio Ratio `toml:"ratio" component:"experiment" hotapply:"true"`
}

// SeedingExperiment groups the settings of the seeding claim experiment.
//
// The experiment answers one question: does a tracker notice a peer that
// reports itself as a seeder while the torrent's pieces are not resident? The
// operator marks the torrents to test, the flag is persisted with the torrent,
// and the mode decides whether the claim reaches the wire.
//
// The experiment is always on in the sense that the flag is always kept and
// always recorded as ground truth, so there is no configuration switch that
// turns the experiment off. Like the upload statistics experiment it belongs to
// a tracker the operator runs: pointing a rewriting mode at a third-party
// tracker misreports that tracker's statistics, and a site that grants credit
// for seeding its members do not hold is a site whose rules forbid exactly
// that.
type SeedingExperiment struct {
	// Mode selects what the announce reports for a claimed torrent: baseline
	// reports the client's real remaining bytes, the control arm that measures
	// the claim without sending it; claim reports zero, the anomaly under test.
	// It defaults to baseline, and a torrent that is not claimed is never
	// rewritten in either mode. The experiment belongs to a tracker the
	// operator runs: pointing claim mode at a third-party tracker misreports
	// that tracker's statistics.
	Mode string `toml:"mode" enum:"baseline,claim" component:"experiment" hotapply:"true"`
}

// UploadExperiment groups the settings of the upload statistics experiment.
//
// The experiment is always on. Its baseline mode reports the client's real
// counters and records ground truth, so there is no configuration switch that
// turns the experiment off. It belongs to a tracker the operator runs: pointing
// a rewriting mode at a third-party tracker misreports that tracker's
// statistics.
//
// The rules that relate one setting to another live in the experiment
// package. The configuration holds the values and checks their shape.
type UploadExperiment struct {
	// Mode selects the reporting model: baseline, inject, or amplify. It
	// defaults to baseline, the control arm that reports the real counters.
	// There is no inference: a rate or multiplier needs its mode or the
	// experiment refuses to start.
	Mode string `toml:"mode" enum:"baseline,inject,amplify" component:"experiment" hotapply:"true"`
	// Rate is the average synthetic growth of the reported upload in inject
	// mode.
	Rate ByteRate `toml:"rate" component:"experiment" hotapply:"true"`
	// Multiplier grows the reported upload by this factor of the real payload
	// bytes in amplify mode.
	Multiplier Ratio `toml:"multiplier" component:"experiment" hotapply:"true"`
	// Jitter is the per-announce deviation from the nominal increment, in
	// percent. It defaults to 20 percent; zero disables the deviation.
	Jitter Percent `toml:"jitter" component:"experiment" hotapply:"true"`
	// Cap is the per-torrent ceiling on the cumulative reported upload.
	Cap OptionalByteQuantity `toml:"cap" component:"experiment" hotapply:"true"`
	// Seed fixes the random jitter sequence for reproducible runs. Zero lets
	// the process choose one. The seed is fixed at startup; a new value takes
	// effect after a restart.
	Seed int64 `toml:"seed" component:"experiment"`
	// AnnounceLog is the JSON Lines file that receives one record per tracker
	// announce. Empty disables it. The file is opened at startup; a new value
	// takes effect after a restart.
	AnnounceLog string `toml:"announce_log" component:"experiment"`
	// PeerSampleInterval is how often peer activity is sampled into the
	// announce log. It is read at startup; a new value takes effect after a
	// restart.
	PeerSampleInterval OptionalDuration `toml:"peer_sample_interval" component:"experiment"`
}

// HTTP groups the optional torrent-management HTTP service settings.
type HTTP struct {
	// ListenAddr is the address the HTTP service binds. Empty disables the
	// service. The default binds loopback only.
	ListenAddr string `toml:"listen_addr" component:"api"`
	// Auth configures the optional single-user HTTP authentication service.
	Auth Auth `toml:"auth"`
	// MaxUploadBytes caps any uploaded request body: a .torrent upload or a
	// managed subtitle file.
	MaxUploadBytes ByteQuantity `toml:"max_upload_size" component:"api" hotapply:"true"`
	// TrustedProxies lists the reverse proxies whose forwarding headers are
	// believed. When the immediate peer is one of these addresses or networks,
	// the client address is read from the last X-Forwarded-For hop that is not
	// itself trusted. Empty means the peer address is always the client.
	TrustedProxies []string `toml:"trusted_proxies" component:"api"`
	// Stream groups the signed streaming link settings.
	Stream Stream `toml:"stream" component:"api"`
}

// Stream groups the signed streaming link settings.
type Stream struct {
	// LinkTTL is how long a generated STRM link stays valid. Expiry is part of
	// the signature, so a copied link stops working without any server state.
	// It is read at startup; a new value takes effect after a restart.
	LinkTTL Duration `toml:"link_ttl" component:"stream"`
}

// STRM groups the optional signed HTTP streaming settings.
type STRM struct {
	// BaseURL is the player-reachable HTTP(S) URL, optionally with a reverse
	// proxy path prefix. Empty disables signed streaming links.
	BaseURL string `toml:"base_url" component:"stream"`
}

// Log groups the process log settings.
type Log struct {
	// Level is the minimum level of a log record: debug, info, warn, or
	// error. Debug is disabled by default.
	Level string `toml:"level" component:"logging" hotapply:"true"`
	// Format is the shape of a log record: text for humans or json for log
	// collectors.
	Format string `toml:"format" component:"logging"`
	// AddSource adds the source file and line to every log record.
	AddSource bool `toml:"add_source" component:"logging"`
}

// Duration is a time.Duration decoded from a TOML duration string.
type Duration time.Duration

// UnmarshalText decodes a Go duration string from TOML.
func (d *Duration) UnmarshalText(text []byte) error {
	value, err := time.ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("invalid duration: %w", err)
	}
	*d = Duration(value)
	return nil
}

// String returns the duration in Go's standard duration format.
func (d Duration) String() string {
	return time.Duration(d).String()
}

// Auth configures single-user password login and in-memory Bearer tokens.
//
// The credentials live in the top-level username and password keys: the
// login checks the password only, so the authentication service needs no
// user name of its own.
type Auth struct {
	// Enabled turns on the HTTP login. It is required for a listener that is
	// not bound to the loopback address.
	Enabled bool `toml:"enabled" component:"auth"`
	// TokenTTL is the inactivity window of a login token. A valid request
	// slides the window; the tokens live in memory and die with the process.
	TokenTTL Duration `toml:"token_ttl" component:"auth" hotapply:"true"`
}

// Connections groups network settings of the torrent session.
type Connections struct {
	// ListenHost is the address the session listens on for peer
	// connections. Empty lets the client pick its default.
	ListenHost string `toml:"listen_host" component:"session"`
	// ListenPort is the TCP/UDP port for incoming peer connections.
	// 0 selects a random free port.
	ListenPort int `toml:"listen_port" component:"session"`
	// ReadingConns is the peer connection allowance for a torrent that is
	// being read: a file handle is open, or one was open within ReadGrace.
	// A torrent whose whole content is already in the piece cache does not use
	// it, because playback is served from the cache. It must be at least 1.
	ReadingConns int `toml:"reading_conns" component:"session" hotapply:"true"`
	// UploadingConns is the peer connection allowance while a torrent is
	// uploading but nobody is reading it. There is no session-wide budget;
	// every torrent's allowance is decided independently. A value of 0 disables
	// the uploading allowance, leaving a cached torrent its probe connection.
	UploadingConns int `toml:"uploading_conns" component:"session" hotapply:"true"`
	// ReadGrace is how long a torrent keeps its reading allowance after its
	// last file handle closes. It covers a seek, a pause or a player reconnect
	// without dropping the peer connections. It must be positive.
	ReadGrace Duration `toml:"read_grace" component:"session" hotapply:"true"`
	// DisableIPv4 turns off every IPv4 listener, dialer, and DHT server.
	DisableIPv4 bool `toml:"disable_ipv4" component:"session"`
	// DisableIPv6 turns off every IPv6 listener, dialer, and DHT server.
	// Only one family may be disabled: disabling both leaves no transport.
	DisableIPv6 bool `toml:"disable_ipv6" component:"session"`
	// NoPortForwarding disables UPnP/NAT-PMP port mapping. It defaults to true
	// so a deployment with no UPnP device behaves the same as one that has a
	// device but no mapping rule.
	NoPortForwarding bool `toml:"no_port_forwarding" component:"session"`
	// BootstrapNodes overrides the default DHT bootstrap hosts with explicit
	// host:port entries. Entries are resolved per address family and filtered
	// to the family of the socket that asks for them. Empty uses the
	// client's built-in bootstrap list.
	BootstrapNodes []string `toml:"bootstrap_nodes" component:"session"`
}

// Proxy groups optional outbound proxy settings.
type Proxy struct {
	// Socks5URL is an optional SOCKS5 or SOCKS5H endpoint.
	Socks5URL string `toml:"socks5_url" component:"session"`
}

// Cache groups in-memory piece cache settings.
type Cache struct {
	// CapacityBytes is the maximum number of bytes retained in memory. The
	// process derives the rest of its memory plan from this value, so it is the
	// only knob to size: pieces are admitted up to the cache high-water mark of
	// 7/8 of it, buffers for pieces still being downloaded get an eighth of it
	// (between 32MiB and 256MiB), and the Go heap is capped at 1.2 times the
	// high-water mark plus that staging budget plus a fixed 256MiB. In practice
	// the process settles between 1.1 and 1.3 times this value (2GiB plans
	// 2.60GiB, 8GB plans 8.32GiB), so size it against the memory the host can
	// actually spare.
	CapacityBytes ByteQuantity `toml:"capacity" component:"cache"`
}

// Identity groups the client identity values sent to trackers and peers.
type Identity struct {
	// TrackerUserAgent is sent as the User-Agent header on HTTP tracker announces.
	TrackerUserAgent string `toml:"tracker_user_agent" component:"session"`
	// PeerIDPrefix is the prefix of the generated 20-byte BitTorrent peer ID.
	PeerIDPrefix string `toml:"peer_id_prefix" component:"session"`
	// ExtendedHandshakeClientVersion is sent as the BEP 10 extended handshake v field.
	ExtendedHandshakeClientVersion string `toml:"extended_handshake_client_version" component:"session"`
}

// Default returns the default configuration: an ephemeral listen port, an
// empty proxy, qBittorrent 4.4.0 identity values, owner-only FUSE access, and
// a 2 GiB in-memory piece cache sized for a host with about 4 GB of RAM.
//
// This is the only place where configuration defaults are defined. A TOML
// document is decoded directly onto this value, so a configuration file that
// omits a key keeps the same default whether or not a file was loaded.
func Default() Config {
	return Config{
		Backend: BackendNone,
		Connections: Connections{
			ListenHost:       "",
			ListenPort:       0,
			ReadingConns:     defaultReadingConns,
			UploadingConns:   defaultUploadingConns,
			ReadGrace:        Duration(defaultReadGrace),
			NoPortForwarding: true,
		},
		Cache: Cache{
			CapacityBytes: ByteQuantity(defaultCacheCapacityBytes),
		},
		HTTP: HTTP{
			ListenAddr: defaultHTTPListenAddr,
			Auth: Auth{
				TokenTTL: Duration(30 * time.Minute),
			},
			MaxUploadBytes: ByteQuantity(defaultMaxUploadBytes),
			Stream: Stream{
				LinkTTL: Duration(defaultStreamLinkTTL),
			},
		},
		Identity: Identity{
			TrackerUserAgent:               "qBittorrent/4.4.0",
			PeerIDPrefix:                   "-qB4400-",
			ExtendedHandshakeClientVersion: "qBittorrent/4.4.0",
		},
		Log: Log{
			Level:  defaultLogLevel,
			Format: defaultLogFormat,
		},
		Filesystem: Filesystem{
			ReadTimeout: defaultReadTimeout,
			Prefetch: Prefetch{
				WindowBytes: ByteQuantity(defaultPrefetchWindowBytes),
				BudgetBytes: ByteQuantity(defaultPrefetchBudgetBytes),
			},
		},
		FUSE: FUSE{AllowOther: false},
		SMB:  SMB{ListenAddr: defaultSMBListenAddr, STRM: STRMAuto},
		Experiments: Experiments{
			Upload:   UploadExperiment{Mode: "baseline", Jitter: 20},
			Seeding:  SeedingExperiment{Mode: "baseline"},
			Download: DownloadExperiment{Mode: "baseline"},
		},
	}
}

// Validate checks values that must be valid before starting a session.
//
// Every invalid value is reported, not just the first one: a user who changed
// several values learns about all of them in one run.
//
// The rules that belong to the process rather than to a value (that at least
// one output is enabled) live in ValidateOutput: a start and the check apply
// both, and an audit reads the values alone.
//
// The checks split in two kinds. A syntax check rejects a value that can never
// work, wherever it stands, so it runs for every configuration key even when
// the key belongs to an output that is not selected. A requirement check
// rejects a configuration that is incomplete for the selected output, so it
// runs only when that output needs the key. Keeping both groups lets a user
// keep the settings of two outputs and switch between them by changing one
// value.
func (c Config) Validate() error {
	collector := &validationCollector{}
	c.validateSyntax(collector)
	c.validateRequirements(collector)
	return collector.err()
}

// validateSyntax checks the values that can never work. A malformed value is
// a mistake wherever it stands, so these checks do not depend on the selected
// output.
func (c Config) validateSyntax(collector *validationCollector) {
	collector.add(validateEnum(backendPath, string(c.Backend)))
	collector.add(validateEnum(smbSTRMPath, string(c.SMB.STRM)))
	collector.add(validateEnum(experimentsUploadModePath, strings.ToLower(strings.TrimSpace(c.Experiments.Upload.Mode))))
	collector.add(validateEnum(experimentsSeedingModePath, strings.ToLower(strings.TrimSpace(c.Experiments.Seeding.Mode))))
	collector.add(validateEnum(experimentsDownloadModePath, strings.ToLower(strings.TrimSpace(c.Experiments.Download.Mode))))
	if c.Filesystem.ReadTimeout <= 0 {
		collector.add(invalid("filesystem.read_timeout", errPositive))
	}
	if c.Connections.ListenPort < 0 || c.Connections.ListenPort > 65535 {
		collector.add(invalid("connections.listen_port", errPortRange))
	}
	if c.Connections.ReadingConns < 1 {
		collector.add(invalid("connections.reading_conns", errPositive))
	}
	if c.Connections.UploadingConns < 0 {
		collector.add(invalid("connections.uploading_conns", errNonNegative))
	}
	if c.Connections.ReadGrace <= 0 {
		collector.add(invalid("connections.read_grace", errPositive))
	}
	if c.Connections.DisableIPv4 && c.Connections.DisableIPv6 {
		collector.add(invalid("connections.disable_ipv4", errAddressFamilies))
	}
	for _, node := range c.Connections.BootstrapNodes {
		if err := validateBootstrapNode(node); err != nil {
			collector.add(invalid("connections.bootstrap_nodes", fmt.Errorf("%q: %w", node, err)))
		}
	}
	if c.Filesystem.Prefetch.WindowBytes <= 0 {
		collector.add(invalid("filesystem.prefetch.window_bytes", errPositive))
	}
	if c.Filesystem.Prefetch.BudgetBytes <= 0 {
		collector.add(invalid("filesystem.prefetch.budget_bytes", errPositive))
	}
	if c.Cache.CapacityBytes <= 0 || c.Cache.CapacityBytes > math.MaxInt64/7 {
		collector.add(invalid("cache.capacity", errCapacityRange))
	}
	if err := validateProxyURL(c.Proxy.Socks5URL); err != nil {
		collector.add(invalid("proxy.socks5_url", err))
	}
	if len(c.Identity.PeerIDPrefix) > 20 {
		collector.add(invalid("identity.peer_id_prefix", errPeerIDPrefixSize))
	}
	if strings.ContainsAny(c.Identity.TrackerUserAgent, "\r\n") {
		collector.add(invalid("identity.tracker_user_agent", errTrackerUserAgent))
	}
	if c.HTTP.ListenAddr != "" {
		if host, _, err := net.SplitHostPort(c.HTTP.ListenAddr); err != nil {
			collector.add(invalid("http.listen_addr", errListenAddr))
		} else if !c.HTTP.Auth.Enabled && !isLoopbackHost(host) {
			collector.add(invalid("http.listen_addr", errExposedNoAuth))
		}
	}
	if c.HTTP.MaxUploadBytes <= 0 {
		collector.add(invalid("http.max_upload_size", errPositive))
	}
	if c.HTTP.Stream.LinkTTL <= 0 {
		collector.add(invalid("http.stream.link_ttl", errPositive))
	}
	if err := validateTrustedProxies(c.HTTP.TrustedProxies); err != nil {
		collector.add(invalid("http.trusted_proxies", err))
	}
	collector.add(validateAuth(c.HTTP.Auth))
	if err := validateSTRM(c.STRM, c.HTTP.ListenAddr); err != nil {
		collector.add(invalid("strm.base_url", err))
	}
	if _, err := ParseLogLevel(c.Log.Level); err != nil {
		collector.add(invalid("log.level", errLogLevel))
	}
	if rawFormat := strings.TrimSpace(c.Log.Format); rawFormat != "" {
		switch strings.ToLower(rawFormat) {
		case "text", "json":
		default:
			collector.add(invalid("log.format", errLogFormat))
		}
	}
	collector.add(c.validateCredentialShape())
	collector.add(c.validateSMBShape())
	collector.add(c.validateUploadRateShape())
	collector.add(c.validateUploadExperimentShape())
	collector.add(c.Experiments.Download.ValidateShape())
	collector.add(c.Handoff.Transmission.ValidateShape())
}

// validateUploadExperimentShape checks the shape of the upload statistics
// experiment settings.
//
// The rules that relate one setting to another live in the experiment
// package: they decide what a set of settings means, not whether a value is
// usable on its own.
func (c Config) validateUploadExperimentShape() error {
	return c.Experiments.Upload.ValidateShape()
}

// ValidateShape checks the value ranges of the upload statistics experiment.
//
// The rules that relate one setting to another (which mode a rate or a
// multiplier belongs to) live in the experiment package, because they decide
// what a set of settings means. The experiment settings mapping calls this
// function too, so the value ranges are written down once.
func (u UploadExperiment) ValidateShape() error {
	if u.Rate < 0 {
		return invalid("experiments.upload.rate", errPositive)
	}
	if u.Jitter < 0 || u.Jitter > 100 {
		return invalid("experiments.upload.jitter", errors.New("must be between 0 and 100 percent"))
	}
	if u.Multiplier != 0 && u.Multiplier <= 1 {
		return invalid("experiments.upload.multiplier", errors.New("must be greater than 1"))
	}
	if u.PeerSampleInterval < 0 {
		return invalid("experiments.upload.peer_sample_interval", errPositive)
	}
	return nil
}

// ValidateShape checks the value ranges of the download report experiment.
//
// The rules that relate one setting to another (which mode a ratio belongs to)
// live in the experiment package, because they decide what a set of settings
// means. The experiment settings mapping calls this function too, so the value
// ranges are written down once.
func (d DownloadExperiment) ValidateShape() error {
	if d.Ratio < 0 {
		return invalid("experiments.download.ratio", errPositive)
	}
	if d.Ratio > 1 {
		return invalid("experiments.download.ratio", errors.New("must be at most 1"))
	}
	return nil
}

// ValidateOutput checks that the configuration enables at least one output.
//
// The rule belongs to the process, not to the values: a configuration file may
// describe a service that is switched off, and an audit that prints the
// effective values must still be able to read it. A start and the check apply
// the rule, and they report it together with the other problems so one run
// names every mistake.
func (c Config) ValidateOutput() error {
	if c.Backend == BackendNone && c.HTTP.ListenAddr == "" {
		return invalid("backend", errNoOutput)
	}
	return nil
}

// validateRequirements checks the configuration that has to be complete for
// the selected output.
func (c Config) validateRequirements(collector *validationCollector) {
	switch c.Backend {
	case BackendFUSE:
		if c.FUSE.Mountpoint == "" && c.FUSE.STRMMountpoint == "" {
			collector.add(invalid("fuse.mountpoint", errors.New("at least one FUSE mountpoint is required")))
		}
		if c.FUSE.STRMMountpoint != "" && c.STRM.BaseURL == "" {
			collector.add(invalid("fuse.strm_mountpoint", errors.New("requires strm.base_url and HTTP")))
		}
	case BackendSMB:
		if c.Username == "" {
			collector.add(invalid("username", errRequired))
		}
	}
	if c.Backend == BackendSMB || c.HTTP.Auth.Enabled {
		if c.Password == "" {
			collector.add(invalid("password", errRequired))
		}
	}
	if c.Backend == BackendSMB && c.SMB.STRM == STRMOn && c.STRM.BaseURL == "" {
		collector.add(invalid(smbSTRMPath, errors.New("requires strm.base_url and the HTTP listener")))
	}
}

// validateSMBShape checks the shape of the SMB settings. The settings of an
// unselected output are kept so switching only the output is sufficient, but
// a value that can never work is still a mistake: an invalid listen address
// would bind an unexpected port the moment the SMB output is selected.
func (c Config) validateSMBShape() error {
	_, port, err := net.SplitHostPort(c.SMB.ListenAddr)
	if err != nil || port == "" {
		return invalid("smb.listen_addr", errListenAddr)
	}
	value, err := parseEnvInt(port)
	if err != nil || value < 1 || value > 65535 {
		return invalid("smb.listen_addr", errListenAddr)
	}
	return nil
}

func validateAuth(auth Auth) error {
	return ValidateTokenTTL(time.Duration(auth.TokenTTL))
}

// ValidateTokenTTL checks a login-token lifetime against the configuration and
// the authentication service. Both entry points call it, so a lifetime the
// configuration page saves is the lifetime the running service accepts.
func ValidateTokenTTL(ttl time.Duration) error {
	if ttl <= 0 {
		return invalid("http.auth.token_ttl", errPositive)
	}
	if ttl > 24*time.Hour {
		return invalid("http.auth.token_ttl", errAuthTokenTTLMax)
	}
	return nil
}

// validateCredentialShape checks the shape of the credentials.
//
// The shape is always checked, even when no output needs a credential yet: the
// credentials are shared by every output, so a malformed one is a mistake
// wherever it stands.
func (c Config) validateCredentialShape() error {
	if c.Username != "" && strings.IndexFunc(c.Username, unicode.IsControl) >= 0 {
		return invalid("username", errors.New("must not contain control characters"))
	}
	if c.Password != "" {
		if !utf8.ValidString(c.Password) {
			return invalid("password", errors.New("must be valid UTF-8"))
		}
		if strings.ContainsAny(c.Password, "\r\n\x00") {
			return invalid("password", errors.New("must be a single line without null bytes"))
		}
	}
	if c.HTTP.Auth.Enabled && len([]byte(c.Password)) > maxPasswordBytes {
		// The HTTP login hashes the password with bcrypt, which ignores
		// everything past the 72nd byte. A longer password would reach
		// the SMB output in full and the HTTP login truncated, so the
		// configuration rejects it instead.
		return invalid("password", fmt.Errorf("must be at most %d bytes", maxPasswordBytes))
	}
	return nil
}

// isLoopbackHost reports whether an HTTP listen host is confined to the local
// machine. An empty host binds every interface and is therefore not loopback.
func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validateBootstrapNode checks one DHT bootstrap entry. Port 0 is rejected
// because a bootstrap host offering port 0 is a configuration mistake the
// resolver would otherwise turn into a silent no-op.
func validateBootstrapNode(raw string) error {
	host, port, err := net.SplitHostPort(raw)
	if err != nil || host == "" {
		return errBootstrapNode
	}
	value, err := strconv.Atoi(port)
	if err != nil || value < 1 || value > 65535 {
		return errBootstrapNode
	}
	return nil
}

func validateProxyURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return &url.Error{Op: "parse", URL: "<redacted>", Err: errProxyURL}
	}
	if !strings.EqualFold(u.Scheme, "socks5") && !strings.EqualFold(u.Scheme, "socks5h") {
		return errProxyScheme
	}
	if u.Host == "" || u.Hostname() == "" {
		return errProxyHost
	}
	if strings.HasSuffix(u.Host, ":") {
		return errProxyPort
	}
	if port := u.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return errProxyPort
		}
	}
	return nil
}
