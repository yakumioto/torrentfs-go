import { Badge, Switch, Tooltip } from '@mantine/core';
import { IconSeedling } from '@tabler/icons-react';
import type { SeedingExperimentView, Torrent } from '../../types/api';
import { activityLabel, IDLE_ACTIVITY_HINT } from '../../utils/activity';
import {
  formatRelativeTime,
  SEEDING_CLAIM_HINT,
  seedingExperimentTorrent,
  seedingModeLabel,
} from '../../utils/experiments';
import { formatBytes } from '../../utils/format';
import styles from './TorrentSeedingPanel.module.css';

/**
 * Per-torrent view of the seeding claim experiment next to what the torrent is
 * actually doing right now. The claim is an operator mark that only changes an
 * announce in the `claim` arm, so the panel keeps the two apart: the switch
 * records the mark, while the real and reported remaining bytes show whether
 * the mark has any effect yet.
 */
export function TorrentSeedingPanel({ torrent, seeding, claimChanging, onClaimChange }: {
  torrent: Torrent;
  /** Live seeding experiment view; absent while it is unavailable. */
  seeding?: SeedingExperimentView;
  claimChanging: boolean;
  onClaimChange: (claimed: boolean) => void;
}) {
  const stat = seedingExperimentTorrent(seeding, torrent.info_hash);
  const claimDisabled = torrent.state === 'deleting' || claimChanging;

  return (
    <section className={`${styles.panel} panel panel--padding`} aria-labelledby="torrent-seeding-title">
      <div className="section-heading">
        <div>
          <p className="eyebrow">做种声明实验</p>
          <h2 id="torrent-seeding-title" className={styles.title}>
            <IconSeedling size={17} aria-hidden="true" /> 连接状态与做种声明
          </h2>
        </div>
        <Tooltip label={SEEDING_CLAIM_HINT} withArrow position="left">
          <span>
            <Switch
              checked={torrent.seeding_claim}
              onChange={(event) => onClaimChange(event.currentTarget.checked)}
              disabled={claimDisabled}
              label="声明做种"
            />
          </span>
        </Tooltip>
      </div>
      <dl className={styles.grid}>
        <div>
          <dt>当前活动</dt>
          <dd>{activityLabel(torrent.activity)}</dd>
        </div>
        <div>
          <dt>做种声明</dt>
          <dd>
            {torrent.seeding_claim
              ? <Badge variant="light" color="orange" title={SEEDING_CLAIM_HINT}>已声明</Badge>
              : <span className={styles.muted}>未声明</span>}
          </dd>
        </div>
        <div>
          <dt>实验模式</dt>
          <dd>{seedingModeLabel(seeding?.mode)}</dd>
        </div>
        <div>
          <dt>真实剩余</dt>
          <dd>{stat === undefined ? '—' : formatBytes(stat.real_left_bytes)}</dd>
        </div>
        <div>
          <dt>上报剩余</dt>
          <dd>{stat === undefined ? '—' : formatBytes(stat.reported_left_bytes)}</dd>
        </div>
        <div>
          <dt>上次 announce</dt>
          <dd>{stat === undefined ? '—' : formatRelativeTime(stat.last_announce_at)}</dd>
        </div>
      </dl>
      <p className={styles.note}>
        「声明做种」是实验标记，不代表真的在做种：mode = baseline 时声明只被记录，
        只有 mode = claim 时被声明的种子才会在 HTTP(S) tracker announce 里把剩余字节上报为 0。
        上报剩余取自最近一次 announce，两次 announce 之间真实剩余会继续变化。
      </p>
      {torrent.activity === 'idle' && <p className={styles.note}>{IDLE_ACTIVITY_HINT}</p>}
    </section>
  );
}
