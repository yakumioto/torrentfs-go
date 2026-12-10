import { ActionIcon, Badge, Menu, Tooltip } from '@mantine/core';
import { IconDots, IconExternalLink, IconFolder, IconSeedling, IconSend, IconStar, IconStarFilled, IconTrash } from '@tabler/icons-react';
import { useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import type { ExperimentTorrentStat, Torrent } from '../../types/api';
import { useAuth } from '../../app/auth-context';
import { useHandoffTarget, useSetFavorite, useSetSeedingClaim } from '../../queries/hooks';
import { CategoryAssignmentDialog } from '../dialogs/CategoryAssignmentDialog';
import { DeleteTorrentDialog } from '../dialogs/DeleteTorrentDialog';
import { HandoffTorrentDialog } from '../dialogs/HandoffTorrentDialog';
import styles from './TorrentRow.module.css';
import { formatBytes, formatDate } from '../../utils/format';
import {
  formatSignedBytes,
  experimentOverreportedBytes,
  experimentPendingRealUploadBytes,
  SEEDING_CLAIM_HINT,
} from '../../utils/experiments';
import { StateBadge } from './StateBadge';

/**
 * The row compares reported bytes with the real counter captured at the last
 * announce, not with the live counter: only the former is the value the
 * tracker actually received. The pending real upload is surfaced in the title
 * so the usually large live-vs-reported gap is explained instead of looking
 * like a reporting bug.
 */
function experimentRowTitle(experimentStat: ExperimentTorrentStat | undefined): string {
  if (experimentStat === undefined) {
    return '上传实验：这个种子还没有向 tracker 上报过上传量。';
  }
  const pending = experimentPendingRealUploadBytes(
    experimentStat.real_uploaded_bytes,
    experimentStat.real_uploaded_at_last_announce_bytes,
  );
  return `相对上次上报时真实量；待上报 ${formatBytes(pending)} 尚未计入`;
}

export function TorrentRow({ torrent, showExperiment = false, experimentStat }: {
  torrent: Torrent;
  /** When the experiment view is loaded, each row also shows reported/overreported bytes. */
  showExperiment?: boolean;
  experimentStat?: ExperimentTorrentStat;
}) {
  const auth = useAuth();
  const navigate = useNavigate();
  const favorite = useSetFavorite(auth.api);
  const seedingClaim = useSetSeedingClaim(auth.api);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [categoryOpen, setCategoryOpen] = useState(false);
  const [handoffOpen, setHandoffOpen] = useState(false);
  const handoffTarget = useHandoffTarget(auth.api, true);
  const disabled = torrent.state === 'deleting';
  const name = torrent.name || '未命名任务';
  const favoriteLabel = torrent.favorite ? `取消收藏 ${name}` : `收藏 ${name}`;
  const seedingClaimLabel = torrent.seeding_claim ? '取消做种声明' : '声明做种（实验）';

  const openDelete = () => setDeleteOpen(true);
  const handoffDisabledReason = torrent.state !== 'ready'
    ? '只有已就绪的任务可以移种。'
    : handoffTarget.data !== undefined && !handoffTarget.data.configured
      ? '尚未配置移交目标，请先在配置页填写 Transmission 地址。'
      : '';
  const toggleFavorite = () => favorite.mutate({ id: torrent.id, favorite: !torrent.favorite });
  const toggleSeedingClaim = () => seedingClaim.mutate({ id: torrent.id, claimed: !torrent.seeding_claim });

  return (
    <div className={styles.row} role="listitem">
      <Link className={styles.main} to={`/torrents/${encodeURIComponent(torrent.id)}`} aria-label={`打开任务详情：${name}`}>
        <div className={styles.name}>
          <span className={styles.title}>{name}</span>
          {(torrent.category !== '' || torrent.seeding_claim) && (
            <span className={styles.badges}>
              {torrent.category && <Badge size="xs" variant="light" color="torrent" leftSection={<IconFolder size={11} />}>{torrent.category}</Badge>}
              {torrent.seeding_claim && (
                <Tooltip label={SEEDING_CLAIM_HINT} withArrow>
                  <Badge size="xs" variant="light" color="orange" title={SEEDING_CLAIM_HINT}>做种声明</Badge>
                </Tooltip>
              )}
            </span>
          )}
          <span className={styles.hash}>{torrent.info_hash || '信息哈希等待生成'}</span>
        </div>
        <div className={`${styles.size} text-mono`}>
          <span className={styles.mobileLabel}>大小</span>
          <span>{formatBytes(torrent.total_bytes)}</span>
        </div>
        <div className={`${styles.download} text-mono`}>
          <span className={styles.mobileLabel}>下载量</span>
          <span>{formatBytes(torrent.downloaded_bytes)}</span>
        </div>
        <div className={`${styles.upload} text-mono`}>
          <span className={styles.mobileLabel}>上传量</span>
          <span>{formatBytes(torrent.uploaded_bytes)}</span>
          {showExperiment && (
            <span
              className={styles.experimentValues}
              title={experimentRowTitle(experimentStat)}
            >
              上报 {experimentStat === undefined ? '—' : formatBytes(experimentStat.reported_uploaded_bytes)}
              {' · '}
              虚报 {experimentStat === undefined ? '—' : formatSignedBytes(experimentOverreportedBytes(experimentStat.reported_uploaded_bytes, experimentStat.real_uploaded_at_last_announce_bytes))}
            </span>
          )}
        </div>
        <div className={styles.state}>
          <span className={styles.mobileLabel}>状态</span>
          <StateBadge state={torrent.state} />
        </div>
        <div className={`${styles.added} text-mono`} title={torrent.created_at}>{formatDate(torrent.created_at)}</div>
      </Link>
      <div className={styles.action}>
        <Tooltip label={favoriteLabel}>
          <ActionIcon
            variant="subtle"
            color={torrent.favorite ? 'yellow' : 'gray'}
            aria-label={favoriteLabel}
            aria-pressed={torrent.favorite}
            disabled={disabled}
            loading={favorite.isPending}
            onClick={toggleFavorite}
          >
            {torrent.favorite ? <IconStarFilled size={18} /> : <IconStar size={18} />}
          </ActionIcon>
        </Tooltip>
        <Menu shadow="md" width={220} position="bottom-end" withinPortal>
          <Menu.Target>
            <Tooltip label="更多操作">
              <ActionIcon
                variant="subtle"
                color={torrent.state === 'delete_failed' ? 'danger' : 'gray'}
                aria-label={`打开 ${name} 的更多操作`}
                disabled={disabled}
              >
                <IconDots size={18} />
              </ActionIcon>
            </Tooltip>
          </Menu.Target>
          <Menu.Dropdown>
            <Menu.Label>任务操作</Menu.Label>
            <Menu.Item leftSection={<IconExternalLink size={15} />} onClick={() => navigate(`/torrents/${encodeURIComponent(torrent.id)}`)}>
              查看详情
            </Menu.Item>
            <Menu.Item leftSection={<IconFolder size={15} />} onClick={() => setCategoryOpen(true)}>
              设置分类
            </Menu.Item>
            <Menu.Item
              leftSection={<IconSeedling size={15} />}
              onClick={toggleSeedingClaim}
              disabled={disabled || seedingClaim.isPending}
            >
              {seedingClaimLabel}
            </Menu.Item>
            <Menu.Divider />
            {handoffDisabledReason === '' ? (
              <Menu.Item leftSection={<IconSend size={15} />} onClick={() => setHandoffOpen(true)}>
                移种到 Transmission
              </Menu.Item>
            ) : (
              <Tooltip label={handoffDisabledReason} withArrow position="left">
                <span>
                  <Menu.Item leftSection={<IconSend size={15} />} disabled>移种到 Transmission</Menu.Item>
                </span>
              </Tooltip>
            )}
            <Menu.Item color="red" leftSection={<IconTrash size={15} />} onClick={openDelete}>
              删除任务
            </Menu.Item>
          </Menu.Dropdown>
        </Menu>
      </div>
      <CategoryAssignmentDialog
        torrent={torrent}
        opened={categoryOpen}
        onClose={() => setCategoryOpen(false)}
      />
      <DeleteTorrentDialog
        torrent={torrent}
        opened={deleteOpen}
        onClose={() => setDeleteOpen(false)}
      />
      <HandoffTorrentDialog
        torrent={torrent}
        target={handoffTarget.data}
        opened={handoffOpen}
        onClose={() => setHandoffOpen(false)}
      />
    </div>
  );
}
