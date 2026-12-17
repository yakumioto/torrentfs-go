import { MantineProvider } from '@mantine/core';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiClient } from '../api/client';
import { App } from '../app/App';
import { AuthContext, type AuthContextValue } from '../app/auth-context';
import { queryKeys } from '../queries/keys';
import type { Torrent, TorrentStatus } from '../types/api';
import { theme } from '../styles/theme';

type FetchMock = ReturnType<typeof vi.fn>;

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

// A rate-limited poll is the shared policy's non-retryable background failure: `shouldRetry` never
// retries a client error, so the failed refresh settles in one attempt instead of racing the 5s poll.
function failingResponse(): Response {
  return jsonResponse({ error: 'too many requests' }, 429);
}

function makeTorrent(overrides: Partial<Torrent> = {}): Torrent {
  return {
    id: 'torrent-1',
    info_hash: 'abc123',
    name: 'Example torrent',
    category: '',
    state: 'ready',
    activity: 'idle',
    total_bytes: 100,
    downloaded_bytes: 0,
    uploaded_bytes: 0,
    cached_bytes: 25,
    created_at: '2026-09-17T00:00:00Z',
    favorite: false,
    seeding_claim: false,
    ...overrides,
  };
}

function makeStatus(torrent: Torrent): TorrentStatus {
  return {
    torrent,
    metainfo_ready: true,
    piece_length: 16,
    pieces: [{ index: 0, cached: true, cached_bytes: 16, pinned: false }],
    files: [{ path: 'file.txt', size: 100, piece_start: 0, piece_end: 1 }],
    subtitle_targets: [],
    subtitles: [],
  };
}

function makeRuntimeStats() {
  return {
    started_at: '2026-09-23T09:00:00Z',
    version: 'dev',
    cache: { used_bytes: 1, capacity_bytes: 2, hits: 0, misses: 0, evictions: 0, evicted_bytes: 0, put_rejections: 0, pin_reservation_rejections: 0 },
    transfer: { downloaded_bytes: 3, uploaded_bytes: 4 },
    prefetch: { buffered_bytes: 0, active_pieces: 0, active_bytes: 0 },
  };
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

function renderApp(path: string, fetchMock: FetchMock) {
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
          <MemoryRouter initialEntries={[path]}>
            <App />
          </MemoryRouter>
        </AuthContext.Provider>
      </MantineProvider>
    </QueryClientProvider>,
  );
  return { queryClient };
}

beforeEach(() => vi.unstubAllGlobals());
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('background refresh resilience', () => {
  it('keeps the last valid torrent list when a background refresh fails', async () => {
    const torrent = makeTorrent({ name: 'Ubuntu Desktop ISO', downloaded_bytes: 2048, uploaded_bytes: 1024 });
    let listRequests = 0;
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/stats')) {
        return Promise.resolve(jsonResponse(makeRuntimeStats()));
      }
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(baselineExperiment()));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      listRequests += 1;
      return Promise.resolve(listRequests === 1 ? jsonResponse([torrent]) : failingResponse());
    });

    const { queryClient } = renderApp('/', fetchMock);
    await waitFor(() => expect(screen.getByText('Ubuntu Desktop ISO')).toBeInTheDocument());
    expect(queryClient.getQueryData(queryKeys.torrents)).toHaveLength(1);

    await act(async () => {
      void queryClient.refetchQueries({ queryKey: queryKeys.torrents });
    });

    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('当前显示上一次有效快照'));
    expect(screen.getByText('Ubuntu Desktop ISO')).toBeInTheDocument();
    expect(screen.getByRole('listitem')).toHaveTextContent('2.0 KiB');
    expect(screen.getByRole('listitem')).toHaveTextContent('1.0 KiB');
    expect(screen.queryByText('任务列表暂不可用')).not.toBeInTheDocument();
    expect(screen.queryByLabelText('正在加载任务列表')).not.toBeInTheDocument();
    expect(queryClient.getQueryData(queryKeys.torrents)).toHaveLength(1);
  });

  it('keeps the last valid status snapshot when a background refresh fails', async () => {
    const torrent = makeTorrent({ name: 'Detail torrent', cached_bytes: 100 });
    let statusRequests = 0;
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/status')) {
        statusRequests += 1;
        return Promise.resolve(statusRequests === 1 ? jsonResponse(makeStatus(torrent)) : failingResponse());
      }
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(baselineExperiment()));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      return Promise.resolve(jsonResponse(torrent));
    });

    const { queryClient } = renderApp('/torrents/torrent-1', fetchMock);
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Detail torrent' })).toBeInTheDocument());
    expect(screen.getByRole('tab', { name: /文件/ })).toBeInTheDocument();

    await act(async () => {
      void queryClient.refetchQueries({ queryKey: queryKeys.torrentStatus('torrent-1') });
    });

    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('当前显示上一次有效快照'));
    expect(screen.queryByText('状态快照暂不可用')).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('tab', { name: /文件/ }));
    expect(screen.getByText('file.txt')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('tab', { name: /数据块/ }));
    expect(screen.getByRole('list', { name: '数据块地图' })).toBeInTheDocument();
  });
});
