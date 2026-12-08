/**
 * The allocator's connection state answers a different question than the
 * torrent's lifecycle state: whether anything is using the torrent right now.
 * `idle` is therefore the "nobody is downloading" signal, and the other classes
 * name what is using it instead.
 */
const ACTIVITY_LABELS: Record<string, string> = {
  idle: '空闲',
  probe: '探针',
  uploading: '上传中',
  reading: '读取中',
  metadata: '获取元数据',
};

/** Chinese label for a connection state; an unknown or empty value never renders as raw nothing. */
export function activityLabel(activity: string | undefined): string {
  if (activity === undefined || activity === '') {
    return '—';
  }
  return ACTIVITY_LABELS[activity] ?? `未知（${activity}）`;
}

/** Explains what an idle torrent is not doing, so the filter and detail copy agree. */
export const IDLE_ACTIVITY_HINT = '空闲表示当前没有读取、没有上传、没有缓存内容，也不在抓取元数据，即没有人在下载。';
