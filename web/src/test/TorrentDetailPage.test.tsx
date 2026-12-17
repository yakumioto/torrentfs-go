import { MantineProvider } from '@mantine/core';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiClient } from '../api/client';
import { AuthContext, type AuthContextValue } from '../app/auth-context';
import { TorrentDetailPage } from '../pages/TorrentDetailPage';
import { queryKeys } from '../queries/keys';
import type { Torrent, TorrentStatus } from '../types/api';
import { theme } from '../styles/theme';

function jsonResponse(body: unknown): Response {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } });
}

function makeTorrent(overrides: Partial<Torrent> = {}): Torrent {
  return {
    id: 'torrent-1',
    info_hash: 'abc123',
    name: 'Stale detail title',
    category: '',
    state: 'adding',
    activity: 'idle',
    total_bytes: 100,
    downloaded_bytes: 0,
    uploaded_bytes: 0,
    cached_bytes: 0,
    created_at: '2026-09-17T00:00:00Z',
    favorite: false,
    seeding_claim: false,
    ...overrides,
  };
}

function makeStatus(torrent: Torrent): TorrentStatus {
  return { torrent, metainfo_ready: true, piece_length: 16, pieces: [], files: [], subtitle_targets: [], subtitles: [] };
}

function baselineExperiment() {
  return {
    settings: { mode: 'baseline', rate_bytes_per_second: 0, multiplier: 0, jitter_percent: 20, cap_bytes: 0 },
    seed: 0,
    announce_log: '',
    peer_sample_interval_seconds: 0,
    totals: {
      real_uploaded_bytes: 0,
      real_uploaded_at_last_announce_bytes: 0,
      reported_uploaded_bytes: 0,
      overreported_bytes: 0,
      pending_real_upload_bytes: 0,
    },
    torrents: [],
  };
}

function seedingExperiment() {
  return { mode: 'baseline', torrents: [] };
}

function renderPage(fetchMock: ReturnType<typeof vi.fn>) {
  const api = new ApiClient();
  const auth: AuthContextValue = {
    api,
    phase: 'anonymous',
    isReady: true,
    isAuthenticated: false,
    loginError: '',
    sessionNotice: '',
    connectionError: '',
    login: async () => false,
    logout: async () => undefined,
    retryProbe: () => undefined,
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  vi.stubGlobal('fetch', fetchMock);
  render(
    <QueryClientProvider client={queryClient}>
      <MantineProvider theme={theme} defaultColorScheme="light">
        <AuthContext.Provider value={auth}>
          <MemoryRouter initialEntries={['/torrents/torrent-1']}>
            <Routes><Route path="/torrents/:id" element={<TorrentDetailPage />} /></Routes>
          </MemoryRouter>
        </AuthContext.Provider>
      </MantineProvider>
    </QueryClientProvider>,
  );
  return queryClient;
}

beforeEach(() => vi.unstubAllGlobals());
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('TorrentDetailPage', () => {
  it('uses the latest status torrent for metadata and pending state', async () => {
    const detailTorrent = makeTorrent();
    const statusSnapshots = [
      makeStatus(makeTorrent({ name: 'Resolved detail title', state: 'ready', cached_bytes: 35 })),
      makeStatus(makeTorrent({ name: 'Updated detail title', state: 'error', cached_bytes: 100 })),
    ];
    let statusIndex = 0;
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/status')) {
        const snapshot = statusSnapshots[Math.min(statusIndex++, statusSnapshots.length - 1)];
        return Promise.resolve(jsonResponse(snapshot));
      }
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(baselineExperiment()));
      }
      if (url.endsWith('/experiments/seeding')) {
        return Promise.resolve(jsonResponse(seedingExperiment()));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      return Promise.resolve(jsonResponse(detailTorrent));
    });
    vi.stubGlobal('fetch', fetchMock);

    const api = new ApiClient();
    const auth: AuthContextValue = {
      api,
      phase: 'anonymous',
      isReady: true,
      isAuthenticated: false,
      loginError: '',
      sessionNotice: '',
      connectionError: '',
      login: async () => false,
      logout: async () => undefined,
      retryProbe: () => undefined,
    };
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MantineProvider theme={theme} defaultColorScheme="light">
          <AuthContext.Provider value={auth}>
            <MemoryRouter initialEntries={['/torrents/torrent-1']}>
              <Routes><Route path="/torrents/:id" element={<TorrentDetailPage />} /></Routes>
            </MemoryRouter>
          </AuthContext.Provider>
        </MantineProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(screen.getByRole('heading', { name: 'Resolved detail title' })).toBeInTheDocument());
    expect(screen.queryByText('正在等待元数据')).not.toBeInTheDocument();
    expect(screen.getAllByText('就绪')).toHaveLength(2);

    await queryClient.refetchQueries({ queryKey: queryKeys.torrentStatus('torrent-1') });
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Updated detail title' })).toBeInTheDocument());
    expect(screen.getAllByText('错误')).toHaveLength(2);
    expect(fetchMock).toHaveBeenCalledTimes(6);
  });

  it('keeps Torrent, file, and absolute piece scopes explicit', async () => {
    const pieceLength = 4 * 1024 * 1024;
    const totalBytes = 8131 * pieceLength;
    const fileBytes = 344 * pieceLength;
    const torrent = makeTorrent({
      name: 'Geometric fixture',
      state: 'ready',
      total_bytes: totalBytes,
      cached_bytes: Math.floor(1.1 * 1024 * 1024 * 1024),
    });
    const status: TorrentStatus = {
      torrent,
      metainfo_ready: true,
      piece_length: pieceLength,
      pieces: Array.from({ length: 8131 }, (_, index) => ({ index, cached: index < 344, cached_bytes: index < 344 ? pieceLength : 0, pinned: false })),
      files: [{ path: 'video.mkv', size: fileBytes, piece_start: 0, piece_end: 344 }],
      subtitle_targets: [],
      subtitles: [],
    };
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/status')) {
        return Promise.resolve(jsonResponse(status));
      }
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(baselineExperiment()));
      }
      if (url.endsWith('/experiments/seeding')) {
        return Promise.resolve(jsonResponse(seedingExperiment()));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      return Promise.resolve(jsonResponse(torrent));
    });
    vi.stubGlobal('fetch', fetchMock);

    const api = new ApiClient();
    const auth: AuthContextValue = {
      api,
      phase: 'anonymous',
      isReady: true,
      isAuthenticated: false,
      loginError: '',
      sessionNotice: '',
      connectionError: '',
      login: async () => false,
      logout: async () => undefined,
      retryProbe: () => undefined,
    };
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });

    render(
      <QueryClientProvider client={queryClient}>
        <MantineProvider theme={theme} defaultColorScheme="light">
          <AuthContext.Provider value={auth}>
            <MemoryRouter initialEntries={['/torrents/torrent-1']}>
              <Routes><Route path="/torrents/:id" element={<TorrentDetailPage />} /></Routes>
            </MemoryRouter>
          </AuthContext.Provider>
        </MantineProvider>
      </QueryClientProvider>,
    );

    await waitFor(() => expect(screen.getByRole('heading', { name: 'Geometric fixture' })).toBeInTheDocument());
    expect(screen.getByText('Torrent 总大小')).toBeInTheDocument();
    expect(screen.getAllByText('Torrent 缓存占用').length).toBeGreaterThan(0);
    expect(screen.getAllByText('1.3 GiB').length).toBeGreaterThan(0);
    expect(screen.getAllByText('32 GiB').length).toBeGreaterThan(0);
    expect(screen.getByText('文件涉及的数据块范围（Torrent 绝对 piece 索引）')).toBeInTheDocument();
    expect(screen.getByText('所涉 piece 当前驻留内存缓存')).toBeInTheDocument();
    expect(screen.getByText(/不是文件下载百分比或播放进度/)).toBeInTheDocument();
  });

  it('gates the subtitle entry on server-derived targets and explains why', async () => {
    const torrent = makeTorrent({ name: 'No video targets', state: 'ready' });
    const status: TorrentStatus = {
      ...makeStatus(torrent),
      files: [{ path: 'notes.txt', size: 9, piece_start: 0, piece_end: 1 }],
    };
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(baselineExperiment()));
      }
      if (url.endsWith('/experiments/seeding')) {
        return Promise.resolve(jsonResponse(seedingExperiment()));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      return Promise.resolve(jsonResponse(url.endsWith('/status') ? status : torrent));
    });
    renderPage(fetchMock);

    await waitFor(() => expect(screen.getByRole('heading', { name: 'No video targets' })).toBeInTheDocument());
    const button = screen.getByRole('button', { name: '上传字幕' });
    expect(button).toBeDisabled();
    expect(screen.getByText(/没有可上传字幕的视频/)).toBeInTheDocument();
  });

  it('enables the subtitle entry and keeps managed subtitles out of the payload table', async () => {
    const torrent = makeTorrent({ name: 'With subtitle', state: 'ready' });
    const status: TorrentStatus = {
      ...makeStatus(torrent),
      files: [{ path: 'Movie.2026.mkv', size: 4096, piece_start: 0, piece_end: 1 }],
      subtitle_targets: [{ video_path: 'Movie.2026.mkv', mount_path: 'Show/Movie.2026.srt', expected_basename: 'Movie.2026', uploadable: true }],
      subtitles: [{
        video_path: 'Movie.2026.mkv',
        path: 'Movie.2026.srt',
        mount_path: 'Show/Movie.2026.srt',
        format: 'srt',
        size: 12,
        updated_at: '2026-09-26T12:00:00Z',
      }],
    };
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(baselineExperiment()));
      }
      if (url.endsWith('/experiments/seeding')) {
        return Promise.resolve(jsonResponse(seedingExperiment()));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      return Promise.resolve(jsonResponse(url.endsWith('/status') ? status : torrent));
    });
    renderPage(fetchMock);

    await waitFor(() => expect(screen.getByRole('button', { name: '上传字幕' })).toBeEnabled());
    const filesTab = screen.getByRole('tab', { name: /文件/ });
    expect(filesTab).toHaveTextContent('1');
    fireEvent.click(filesTab);

    // The payload table keeps its piece-range meaning.
    expect(screen.getByText('文件涉及的数据块范围（Torrent 绝对 piece 索引）')).toBeInTheDocument();
    expect(screen.getByText('[0, 1)')).toBeInTheDocument();

    // The managed subtitle is listed separately, with its FUSE path.
    expect(screen.getByRole('heading', { name: '已管理字幕' })).toBeInTheDocument();
    expect(screen.getByText('Show/Movie.2026.srt')).toBeInTheDocument();
    expect(screen.getByText('.srt')).toBeInTheDocument();
    expect(screen.getByText('12 B')).toBeInTheDocument();
  });

  it('shows the per-torrent experiment counters of the running experiment', async () => {
    const torrent = makeTorrent({ name: 'Experiment fixture', state: 'ready', info_hash: 'abc123' });
    const status = makeStatus(torrent);
    const lastAnnounceAt = new Date(Date.now() - 13 * 60 * 1000).toISOString();
    const experimentView = {
        settings: { mode: 'amplify', rate_bytes_per_second: 0, multiplier: 2, jitter_percent: 20, cap_bytes: 0 },
      seed: 42,
      announce_log: '/var/log/torrentfs/experiment.jsonl',
      peer_sample_interval_seconds: 5,
      totals: {
        real_uploaded_bytes: 5_000_000,
        real_uploaded_at_last_announce_bytes: 1000,
        reported_uploaded_bytes: 4_197_247,
        overreported_bytes: 4_196_247,
        pending_real_upload_bytes: 4_999_000,
      },
      torrents: [{
        info_hash: 'abc123',
        real_uploaded_bytes: 5_000_000,
        real_uploaded_at_last_announce_bytes: 1000,
        reported_uploaded_bytes: 4_197_247,
        last_announce_at: lastAnnounceAt,
      }],
    };
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(experimentView));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      return Promise.resolve(jsonResponse(url.endsWith('/status') ? status : torrent));
    });
    renderPage(fetchMock);

    await waitFor(() => expect(screen.getByRole('heading', { name: '上传实验' })).toBeInTheDocument());
    expect(screen.getByText('实时真实上传')).toBeInTheDocument();
    expect(screen.getByText('上次上报时真实')).toBeInTheDocument();
    expect(screen.getByText('Tracker 上报')).toBeInTheDocument();
    expect(screen.getByText('待上报真实增量')).toBeInTheDocument();
    expect(screen.getByText('放大真实上传')).toBeInTheDocument();
    expect(screen.getByText('1000 B')).toBeInTheDocument();
    expect(screen.getByText('+4.0 MiB')).toBeInTheDocument();
    expect(screen.getAllByText('4.8 MiB')).toHaveLength(2);
    expect(screen.getByText(/分钟前/)).toBeInTheDocument();
    expect(screen.getByText(/Tracker 只在上报（announce）时看到新值/)).toBeInTheDocument();
    expect(screen.getByText(/peer 采样间隔为 5 秒/)).toBeInTheDocument();
  });
});
