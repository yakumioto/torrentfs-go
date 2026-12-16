import type {
  DownloadExperimentMode,
  DownloadExperimentView,
  ExperimentMode,
  ExperimentTorrentStat,
  ExperimentView,
  SeedingExperimentMode,
  SeedingExperimentTorrent,
  SeedingExperimentView,
} from '../types/api';
import { formatBytes, formatDate } from './format';

export interface ExperimentModeOption {
  value: ExperimentMode;
  label: string;
  description: string;
}

/**
 * The three arms of the experiment. The copy has to make the traffic model
 * explicit, because which one is active decides whether the reported upload is
 * related to real peer traffic at all.
 */
export const EXPERIMENT_MODE_OPTIONS: readonly ExperimentModeOption[] = [
  {
    value: 'baseline',
    label: '基线（真实上报）',
    description: '不修改上报量，只记录真实上报与 peer 采样，作为对照组。',
  },
  {
    value: 'inject',
    label: '注入虚报',
    description: '按固定速率随时间虚增上报量，与真实传输无关，用于验证 tracker 能否识别异常。',
  },
  {
    value: 'amplify',
    label: '放大真实上传',
    description: '按倍率放大真实传输量，只有真实上传才会增长，模拟更隐蔽的作弊。',
  },
];

export function experimentModeOption(mode: ExperimentMode | '' | undefined): ExperimentModeOption | undefined {
  return EXPERIMENT_MODE_OPTIONS.find((option) => option.value === mode);
}

export function experimentModeLabel(mode: ExperimentMode | '' | undefined): string {
  return experimentModeOption(mode)?.label ?? '—';
}

export interface SeedingModeOption {
  value: SeedingExperimentMode;
  label: string;
  description: string;
}

/**
 * The two arms of the seeding claim experiment. The copy has to keep the claim
 * apart from actually seeding: claiming is an operator mark, and only the
 * `claim` arm makes it change what an announce reports.
 */
export const SEEDING_MODE_OPTIONS: readonly SeedingModeOption[] = [
  {
    value: 'baseline',
    label: '基线（只记录声明）',
    description: '声明只被记录下来，上报给 tracker 的仍然是客户端算出的真实剩余字节。',
  },
  {
    value: 'claim',
    label: '改写上报（left = 0）',
    description: '被声明的种子在 HTTP(S) tracker announce 里把剩余字节上报为 0，声明因此会表现为已下载完。',
  },
];

export function seedingModeOption(mode: SeedingExperimentMode | string | undefined): SeedingModeOption | undefined {
  return SEEDING_MODE_OPTIONS.find((option) => option.value === mode);
}

export function seedingModeLabel(mode: SeedingExperimentMode | string | undefined): string {
  return seedingModeOption(mode)?.label ?? '—';
}

/** The claimed/total counts of the seeding experiment; absent while the view is unusable. */
export function seedingClaimCounts(view: SeedingExperimentView | undefined): { claimed: number; total: number } | undefined {
  if (view === undefined || !Array.isArray(view.torrents)) {
    return undefined;
  }
  return {
    claimed: view.torrents.filter((torrent) => torrent.claimed).length,
    total: view.torrents.length,
  };
}

export function seedingExperimentTorrent(
  view: SeedingExperimentView | undefined,
  infoHash: string,
): SeedingExperimentTorrent | undefined {
  if (view === undefined || infoHash === '' || !Array.isArray(view.torrents)) {
    return undefined;
  }
  return view.torrents.find((torrent) => torrent.info_hash === infoHash);
}

/**
 * The claim a torrent carries is an operator mark, not a tracker fact: this is
 * the wording every claim badge and tooltip uses, so the distinction is stated
 * the same way wherever it appears.
 */
export const SEEDING_CLAIM_HINT = '实验标记：仅在 [experiments.seeding] mode = claim 时上报给 tracker';

export interface DownloadExperimentModeOption {
  value: DownloadExperimentMode;
  label: string;
  description: string;
}

/**
 * The two arms of the download report experiment. The copy has to keep the
 * reported value apart from the real counter: which one is active decides
 * whether the tracker sees the traffic the client actually received.
 */
export const DOWNLOAD_EXPERIMENT_MODE_OPTIONS: readonly DownloadExperimentModeOption[] = [
  {
    value: 'baseline',
    label: '基线（真实上报）',
    description: '不修改上报量，只记录真实下载量与上报值，作为对照组。',
  },
  {
    value: 'underreport',
    label: '低报下载量',
    description: '按比例降低上报的累计下载量：上报值 = 真实值 × 比例，用于验证 tracker 能否识别异常。',
  },
];

export function downloadExperimentModeOption(
  mode: DownloadExperimentMode | string | undefined,
): DownloadExperimentModeOption | undefined {
  return DOWNLOAD_EXPERIMENT_MODE_OPTIONS.find((option) => option.value === mode);
}

export function downloadExperimentModeLabel(mode: DownloadExperimentMode | string | undefined): string {
  return downloadExperimentModeOption(mode)?.label ?? '—';
}

/**
 * Reported minus real at the last announce. This must compare the two counters
 * at the same instant: the tracker only receives a new value during an
 * announce, so diffing it against the live counter would show a misleading
 * negative "overreport" while real traffic is simply ahead of the last report.
 */
export function experimentOverreportedBytes(reported: number, realAtLastAnnounce: number): number {
  return reported - realAtLastAnnounce;
}

/**
 * Real upload bytes accumulated since the last announce. They are visible to
 * the local counters but not yet reflected in the reported value.
 */
export function experimentPendingRealUploadBytes(realUploaded: number, realAtLastAnnounce: number): number {
  return realUploaded - realAtLastAnnounce;
}

/**
 * Formats a diff with an explicit sign so a shortfall is never mistaken for a
 * surplus. Uses the same byte units as the rest of the UI.
 */
export function formatSignedBytes(value: number): string {
  if (!Number.isFinite(value)) {
    return '—';
  }
  if (value === 0) {
    return formatBytes(0);
  }
  return `${value > 0 ? '+' : '-'}${formatBytes(Math.abs(value))}`;
}

export function experimentTorrentStat(view: ExperimentView | undefined, infoHash: string): ExperimentTorrentStat | undefined {
  if (view === undefined || infoHash === '') {
    return undefined;
  }
  return view.torrents.find((stat) => stat.info_hash === infoHash);
}

/** The download report row of one torrent, matched by hex info hash. */
export function downloadExperimentTorrent(view: DownloadExperimentView | undefined, infoHash: string) {
  if (view === undefined || infoHash === '' || !Array.isArray(view.torrents)) {
    return undefined;
  }
  return view.torrents.find((torrent) => torrent.info_hash === infoHash);
}

/** Indexes per-torrent experiment counters by info hash for the task list. */
export function indexExperimentTorrentStats(view: ExperimentView | undefined): Map<string, ExperimentTorrentStat> {
  if (view === undefined) {
    return new Map();
  }
  return new Map(view.torrents.map((stat) => [stat.info_hash, stat]));
}

/** Human-readable peer sampling period; the daemon reports whole seconds. */
export function formatPeerSampleInterval(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) {
    return '—';
  }
  return `${seconds} 秒`;
}

/**
 * Relative time for the last announce, e.g. "13 分钟前". The absolute time is
 * shown for older announces so the value never drifts into useless precision.
 */
export function formatRelativeTime(value: string | null | undefined, now: number = Date.now()): string {
  if (value === null || value === undefined || value === '') {
    return '—';
  }
  const timestamp = Date.parse(value);
  if (!Number.isFinite(timestamp)) {
    return '—';
  }
  const elapsed = now - timestamp;
  if (elapsed < 0) {
    return '刚刚';
  }
  const seconds = Math.floor(elapsed / 1000);
  if (seconds < 10) {
    return '刚刚';
  }
  if (seconds < 60) {
    return `${seconds} 秒前`;
  }
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) {
    return `${minutes} 分钟前`;
  }
  const hours = Math.floor(minutes / 60);
  if (hours < 24) {
    return `${hours} 小时前`;
  }
  const days = Math.floor(hours / 24);
  if (days < 30) {
    return `${days} 天前`;
  }
  return formatDate(value);
}
