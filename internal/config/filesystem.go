package config

import (
	"time"
)

// Backend names the output backend: the way the file tree reaches the user.
type Backend string

// The output backends of torrentfs.
const (
	// BackendNone serves no file tree: only the HTTP API stays.
	BackendNone Backend = "none"
	// BackendFUSE serves the file tree as a read-only FUSE mount.
	BackendFUSE Backend = "fuse"
	// BackendSMB serves the file tree as a read-only SMB share.
	BackendSMB Backend = "smb"
)

// STRMSwitch names the state of the STRM share of the SMB output.
type STRMSwitch string

// The states of the STRM share of the SMB output.
const (
	// STRMAuto provides the share when a streaming base URL is configured.
	STRMAuto STRMSwitch = "auto"
	// STRMOn always provides the share; it requires a streaming base URL.
	STRMOn STRMSwitch = "on"
	// STRMOff never provides the share.
	STRMOff STRMSwitch = "off"
)

const (
	defaultReadTimeout = Duration(30 * time.Second)

	// backendPath is the configuration key that selects the output backend.
	backendPath = "backend"
	// smbSTRMPath is the configuration key that switches the STRM share of
	// the SMB output on or off.
	smbSTRMPath = "smb.strm"
	// experimentsUploadModePath is the configuration key that selects the
	// reporting model of the upload statistics experiment.
	experimentsUploadModePath = "experiments.upload.mode"
	// experimentsSeedingModePath is the configuration key that selects whether
	// a claimed torrent reports itself as a seeder.
	experimentsSeedingModePath = "experiments.seeding.mode"
	// experimentsDownloadModePath is the configuration key that selects the
	// reporting model of the download report experiment.
	experimentsDownloadModePath = "experiments.download.mode"
)

// Filesystem groups the settings that describe the file output as a whole.
type Filesystem struct {
	// ReadTimeout bounds a single read of a piece from the torrent.
	ReadTimeout Duration `toml:"read_timeout" component:"filesystem"`
	Prefetch    Prefetch `toml:"prefetch" component:"filesystem"`
}

// Prefetch groups the read-ahead settings of the playback path. Both values
// are restart-only: they size the cache pins and the session-wide download
// budget, which are fixed when the session starts.
type Prefetch struct {
	// WindowBytes is how far ahead of the playback cursor pieces are read. It
	// also decides which foreground reads count as inside the playback window,
	// so shrinking it makes more seeks look like new anchor positions.
	WindowBytes ByteQuantity `toml:"window_bytes" component:"filesystem"`
	// BudgetBytes caps the bytes of concurrent read-ahead downloads summed
	// across every torrent in the session. At least one piece is always
	// admitted, so a budget smaller than one piece cannot stall playback.
	BudgetBytes ByteQuantity `toml:"budget_bytes" component:"filesystem"`
}

// FUSE groups the settings of the read-only FUSE file output.
type FUSE struct {
	// Mountpoint is the directory the file tree is mounted on.
	Mountpoint string `toml:"mountpoint" component:"fuse"`
	// STRMMountpoint is the directory the signed-streaming view is mounted on.
	STRMMountpoint string `toml:"strm_mountpoint" component:"fuse"`
	// AllowOther passes allow_other to the kernel, lifting FUSE's default
	// restriction that only the mounting user may access the mount.
	AllowOther bool `toml:"allow_other" component:"fuse"`
}

// SMB groups the settings of the built-in read-only SMB file output.
type SMB struct {
	// ListenAddr is the address the SMB service binds.
	ListenAddr string `toml:"listen_addr" component:"smb"`
	// STRM switches the STRM share of the SMB output: auto, on, or off.
	STRM STRMSwitch `toml:"strm" enum:"auto,on,off" component:"smb"`
}

// validateEnum reports whether a value is one of the accepted values of an
// enumerated configuration key. The accepted values come from the schema, so
// the validator and the environment parser name the same list.
func validateEnum(path, value string) error {
	values, ok := schemaEnumValues(path)
	if !ok {
		return nil
	}
	if err := acceptEnumValue(values, value); err != nil {
		return invalid(path, err)
	}
	return nil
}

// String returns the name of the output backend.
func (b Backend) String() string { return string(b) }

// String returns the name of the STRM switch.
func (s STRMSwitch) String() string { return string(s) }
