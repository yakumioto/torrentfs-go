export interface Category {
  name: string;
  created_at: string;
}

export interface Torrent {
  id: string;
  info_hash: string;
  name: string;
  category: string;
  state: string;
  /**
   * The connection state the session's allocator assigned to the torrent:
   * idle, probe, uploading, reading, or metadata. It says whether the torrent
   * is being used right now, which state cannot: state is a lifecycle stage,
   * not a usage class. A value this build does not know is shown as 未知.
   */
  activity: string;
  total_bytes: number;
  downloaded_bytes: number;
  uploaded_bytes: number;
  cached_bytes: number;
  created_at: string;
  favorite: boolean;
  /**
   * The operator's experimental claim that the torrent is seeding. It is what
   * the operator marked, not what a tracker was told: the seeding experiment
   * mode decides whether the claim reaches an announce at all.
   */
  seeding_claim: boolean;
  error?: string;
}

/**
 * HandoffTarget reports the external downloader a torrent can be handed off
 * to. Version is present only after a successful connection test.
 */
export interface HandoffTarget {
  configured: boolean;
  target: string;
  version?: string;
}

export interface RuntimeStats {
  started_at: string;
  version: string;
  cache: {
    used_bytes: number;
    capacity_bytes: number;
    hits: number;
    misses: number;
    evictions: number;
    evicted_bytes: number;
    put_rejections: number;
    pin_reservation_rejections: number;
  };
  transfer: {
    downloaded_bytes: number;
    uploaded_bytes: number;
  };
  // Session-wide sum of per-torrent prefetch gauges.
  prefetch: {
    buffered_bytes: number;
    active_pieces: number;
    active_bytes: number;
  };
}

export interface PieceStatus {
  index: number;
  cached: boolean;
  cached_bytes: number;
  pinned: boolean;
}

export interface FileStatus {
  path: string;
  size: number;
  piece_start: number;
  piece_end: number;
}

export interface SubtitleTarget {
  video_path: string;
  mount_path: string;
  expected_basename: string;
  uploadable: boolean;
  reason?: string;
}

export interface Subtitle {
  video_path: string;
  path: string;
  mount_path: string;
  format: string;
  size: number;
  updated_at: string;
}

export interface SubtitleUploadResponse {
  torrent_id: string;
  video_path: string;
  path: string;
  mount_path: string;
  format: string;
  size: number;
  updated_at: string;
  replaced: boolean;
}

export interface TorrentStatus {
  torrent: Torrent;
  metainfo_ready: boolean;
  piece_length: number;
  pieces: PieceStatus[];
  files: FileStatus[];
  subtitle_targets: SubtitleTarget[];
  subtitles: Subtitle[];
}

export interface Operation {
  operation_id: string;
  torrent_id: string;
  state: string;
  error?: string;
  error_code?: string;
  /** Non-fatal loss on a successful operation, such as a missed stopped announce. */
  warning?: string;
}

export interface PruneFailure {
  torrent_id: string;
  error: string;
}

export interface PruneResult {
  operations: Operation[];
  excluded_favorites: number;
  /** Absent when every matched torrent started deleting. */
  failures?: PruneFailure[];
}

export interface LoginResponse {
  token: string;
  token_type: 'Bearer' | string;
  expires_in: number;
}

/**
 * How the experimental synthetic-upload harness reports upload counters to
 * trackers. `baseline` reports the real counters (control arm), `inject`
 * fabricates a time-based counter, and `amplify` multiplies the real payload
 * transfer.
 */
export type ExperimentMode = 'baseline' | 'inject' | 'amplify';

export interface ExperimentSettings {
  mode: ExperimentMode;
  /** Average synthetic growth per second in inject mode, in bytes. */
  rate_bytes_per_second: number;
  /** Reported-to-real factor in amplify mode; greater than one. */
  multiplier: number;
  /** Per-announce deviation in percent, 0-100. */
  jitter_percent: number;
  /** Per-torrent ceiling on the reported cumulative upload; zero is uncapped. */
  cap_bytes: number;
}

export interface ExperimentTorrentStat {
  info_hash: string;
  /** Live real upload counter for this torrent. */
  real_uploaded_bytes: number;
  /** Real upload counter captured when the last announce was sent. */
  real_uploaded_at_last_announce_bytes: number;
  reported_uploaded_bytes: number;
  /** RFC3339 timestamp of the last announce; may be null when unknown. */
  last_announce_at?: string | null;
}

export interface ExperimentTotals {
  /** Live real upload counter since start. */
  real_uploaded_bytes: number;
  /** Real upload counter at the moment the last announce was sent. */
  real_uploaded_at_last_announce_bytes: number;
  reported_uploaded_bytes: number;
  /** reported - real_at_last_announce; may be negative. */
  overreported_bytes: number;
  /** real_live - real_at_last_announce: real bytes not yet part of a report. */
  pending_real_upload_bytes: number;
}

export interface ExperimentView {
  /** The experiment is always on, so the settings are always present. */
  settings: ExperimentSettings;
  seed: number;
  announce_log: string;
  peer_sample_interval_seconds: number;
  /** Startup-wide reported growth, including deleted torrents; absent on older backends. */
  startup_reported_uploaded_bytes?: number;
  totals: ExperimentTotals;
  torrents: ExperimentTorrentStat[];
}

/**
 * The arm of the seeding claim experiment. `baseline` only records the
 * operator's claim, `claim` reports a claimed torrent's remaining bytes as
 * zero in HTTP(S) tracker announces. Claiming is therefore never the same as
 * actually seeding.
 */
export type SeedingExperimentMode = 'baseline' | 'claim';

export interface SeedingExperimentTorrent {
  info_hash: string;
  /** The operator's claim, persisted with the torrent sidecar. */
  claimed: boolean;
  /** Remaining bytes the client computed for the last announce; zero before the first. */
  real_left_bytes: number;
  /** What that announce actually sent: zero while the claim is reported, otherwise equal to real. */
  reported_left_bytes: number;
  /** RFC3339 timestamp of the last announce; may be null when unknown. */
  last_announce_at?: string | null;
}

export interface SeedingExperimentView {
  mode: SeedingExperimentMode | string;
  /** Every registered torrent, not only the claimed ones. */
  torrents: SeedingExperimentTorrent[];
}

/**
 * The arm of the download report experiment. `baseline` reports the client's
 * real downloaded counter, `underreport` scales it by `ratio` so the tracker
 * sees less traffic than the client actually received.
 */
export type DownloadExperimentMode = 'baseline' | 'underreport';

export interface DownloadExperimentSettings {
  mode: DownloadExperimentMode | string;
  /** Reported-to-real factor in underreport mode; zero in baseline. */
  ratio: number;
}

export interface DownloadExperimentTorrent {
  info_hash: string;
  /** Real cumulative downloaded bytes at the last announce. */
  real_downloaded_bytes: number;
  /** The same counter when the last announce was sent; compare like the upload totals. */
  real_downloaded_at_last_announce_bytes: number;
  /** What the last announce actually reported for downloaded. */
  reported_downloaded_bytes: number;
  last_announce_at?: string | null;
}

export interface DownloadExperimentView {
  settings: DownloadExperimentSettings;
  /** Every torrent that has announced at least once in this process. */
  torrents: DownloadExperimentTorrent[];
}

/** Where a configuration value came from, in precedence order. */
export type ConfigSource = 'default' | 'file' | 'environment';

/** A stable machine-readable reason a configuration key cannot be edited. */
export type ConfigKeyReadOnlyReason = 'environment_override' | 'secret';

/** A stable machine-readable reason the whole configuration page is read-only. */
export type ConfigPageReadOnlyReason = 'not_configured' | 'file_not_writable';

/**
 * One configuration key as the read-only configuration page sees it. The
 * schema metadata drives the grouping, the labels and the apply badge; the
 * values come from the file layer and from the effective configuration.
 */
export interface ConfigKey {
  path: string;
  /** The configuration section that groups the key; empty for top-level keys. */
  section: string;
  /** The schema type: string, bool, int, int64, duration, byte_quantity, byte_rate, percent, ratio, list, or enum. */
  kind: string;
  /** The accepted values of an enumerated key; empty for every other kind. */
  values: string[];
  default: string;
  /** The file layer value, before the environment is merged. A secret is empty. */
  file_value: string;
  /** The value the process uses. A secret is empty. */
  effective_value: string;
  source: ConfigSource | string;
  environment: string;
  overridable: boolean;
  secret: boolean;
  component: string;
  hot_apply: boolean;
  documentation: string;
  read_only_reason: ConfigKeyReadOnlyReason | '';
}

/** The outcome of the most recent save or reload. */
export interface ConfigOperationStatus {
  at: string | null;
  ok: boolean;
  error: string;
  keys: string[];
}

/** The read-only configuration view: schema metadata, values, sources and read-only reasons. */
export interface ConfigView {
  /** The configuration file the process loaded; empty when it started without one. */
  config_file: string;
  /**
   * Digest of the configuration file the view was rendered from. A save sends
   * it back; a file another writer changed has a different digest, so the save
   * is refused instead of overwriting the change. Empty without a file.
   */
  baseline: string;
  read_only_reason: ConfigPageReadOnlyReason | '';
  /**
   * Why the configuration file on disk cannot be used right now, for example
   * an external edit that made it invalid. The values of the view stay those
   * of the last successful load. Empty means the file still matches them.
   */
  file_error: string;
  keys: ConfigKey[];
  last_save: ConfigOperationStatus;
  last_reload: ConfigOperationStatus;
}

/** A sparse save: changed configuration keys by path, and the file baseline. */
export interface ConfigSaveRequest {
  baseline: string;
  patch: Record<string, string>;
}

/** The changed keys that took effect and those that wait for a restart. */
export interface ConfigSaveResult {
  applied: string[];
  restart_required: string[];
  /** Whether the new file is confirmed to survive a crash. */
  persisted: boolean;
}

/** One rejected configuration key of a save. */
export interface ConfigFieldError {
  path: string;
  message: string;
}

/** Stable machine-readable reasons a configuration save was rejected. */
export type ConfigSaveErrorCode =
  | 'invalid'
  | 'conflict'
  | 'read_only'
  | 'not_configured'
  | 'persistence_unavailable'
  | 'durability_unconfirmed';

/**
 * The failure body of a rejected save. `applied` is non-empty for a durability
 * failure: the new values are already in force, only the restart-recovery
 * guarantee is unproven.
 */
export interface ConfigSaveFailure {
  error: string;
  code: ConfigSaveErrorCode | string;
  field_errors: ConfigFieldError[];
  applied: string[];
  restart_required: string[];
  persisted: boolean;
}
