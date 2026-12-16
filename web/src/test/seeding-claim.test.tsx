import { MantineProvider } from '@mantine/core';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, cleanup, fireEvent, render, renderHook, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiClient } from '../api/client';
import { AuthContext, type AuthContextValue } from '../app/auth-context';
import { AppLayout } from '../components/layout/AppLayout';
import { DashboardPage } from '../pages/DashboardPage';
import { TorrentDetailPage } from '../pages/TorrentDetailPage';
import { useSetSeedingClaim } from '../queries/hooks';
import { queryKeys } from '../queries/keys';
import { theme } from '../styles/theme';
import type { RuntimeStats, SeedingExperimentView, Torrent, TorrentStatus } from '../types/api';

function jsonResponse(body: unknown): Response {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } });
}

function torrent(overrides: Partial<Torrent> = {}): Torrent {
  return {
    id: 'torrent-1',
    info_hash: 'abc123',
    name: 'Alpha archive',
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

function runtimeStats(): RuntimeStats {
  return {
    started_at: '2026-09-23T09:00:00Z',
    version: 'dev',
    cache: { used_bytes: 1024, capacity_bytes: 4096, hits: 0, misses: 0, evictions: 0, evicted_bytes: 0, put_rejections: 0, pin_reservation_rejections: 0 },
    transfer: { downloaded_bytes: 2048, uploaded_bytes: 1024 },
    prefetch: { buffered_bytes: 0, active_pieces: 0, active_bytes: 0 },
  };
}

function uploadExperiment() {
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

function seedingExperiment(overrides: Partial<SeedingExperimentView> = {}): SeedingExperimentView {
  return { mode: 'claim', torrents: [], ...overrides };
}

function makeStatus(value: Torrent): TorrentStatus {
  return { torrent: value, metainfo_ready: true, piece_length: 16, pieces: [], files: [], subtitle_targets: [], subtitles: [] };
}

function authValue(): AuthContextValue {
  return {
    api: new ApiClient(),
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
}

function renderAt(path: string, element: React.ReactElement, fetchMock: ReturnType<typeof vi.fn>) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  vi.stubGlobal('fetch', fetchMock);
  render(
    <MantineProvider theme={theme} defaultColorScheme="light">
      <QueryClientProvider client={queryClient}>
        <AuthContext.Provider value={authValue()}>
          <MemoryRouter initialEntries={[path]}>
            <Routes>
              <Route element={<AppLayout />}>
                <Route path="/" element={<DashboardPage />} />
                <Route path="/torrents/:id" element={element} />
              </Route>
            </Routes>
          </MemoryRouter>
        </AuthContext.Provider>
      </QueryClientProvider>
    </MantineProvider>,
  );
}

beforeEach(() => vi.unstubAllGlobals());
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('seeding claim experiment', () => {
  it('keeps the idle filter and the claim badge apart on the dashboard', async () => {
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith('/stats')) {
        return Promise.resolve(jsonResponse(runtimeStats()));
      }
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(uploadExperiment()));
      }
      if (url.endsWith('/experiments/seeding')) {
        return Promise.resolve(jsonResponse(seedingExperiment({ torrents: [{ info_hash: 'abc123', claimed: true, real_left_bytes: 0, reported_left_bytes: 0, last_announce_at: null }] })));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      return Promise.resolve(jsonResponse([
        torrent({ activity: 'idle', seeding_claim: true }),
        torrent({ id: 'torrent-2', name: 'Beta movie', info_hash: 'def456', activity: 'uploading' }),
      ]));
    });
    renderAt('/', <DashboardPage />, fetchMock);

    await waitFor(() => expect(screen.getByText('Alpha archive')).toBeInTheDocument());
    expect(screen.getByText('做种声明')).toBeInTheDocument();
    expect(screen.getByText('做种声明').parentElement).toHaveAttribute('title', '实验标记：仅在 [experiments.seeding] mode = claim 时上报给 tracker');

    fireEvent.click(screen.getByRole('button', { name: '无人下载' }));
    expect(screen.getByText('Alpha archive')).toBeInTheDocument();
    expect(screen.queryByText('Beta movie')).not.toBeInTheDocument();
  });

  it('shows the connection activity and the real against reported remaining bytes on the detail page', async () => {
    let claimed = false;
    const current = () => torrent({ activity: 'reading', seeding_claim: claimed });
    const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (init?.method === 'PUT') {
        claimed = true;
        return Promise.resolve(jsonResponse(current()));
      }
      if (url.endsWith('/status')) {
        return Promise.resolve(jsonResponse(makeStatus(current())));
      }
      if (url.endsWith('/experiments/upload')) {
        return Promise.resolve(jsonResponse(uploadExperiment()));
      }
      if (url.endsWith('/experiments/seeding')) {
        return Promise.resolve(jsonResponse(seedingExperiment({ torrents: [{ info_hash: 'abc123', claimed: false, real_left_bytes: 2048, reported_left_bytes: 0, last_announce_at: '2026-12-08T03:00:00Z' }] })));
      }
      if (url.endsWith('/experiments/download')) {
        return Promise.resolve(jsonResponse({ settings: { mode: 'baseline', ratio: 0 }, torrents: [] }));
      }
      if (url.endsWith('/handoff')) {
        return Promise.resolve(jsonResponse({ configured: false, target: '' }));
      }
      return Promise.resolve(jsonResponse(current()));
    });
    renderAt('/torrents/torrent-1', <TorrentDetailPage />, fetchMock);

    await waitFor(() => expect(screen.getByRole('heading', { name: '连接状态与做种声明' })).toBeInTheDocument());
    expect(screen.getByText('读取中')).toBeInTheDocument();
    expect(screen.getByText('未声明')).toBeInTheDocument();
    expect(screen.getByText('改写上报（left = 0）')).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText('真实剩余').parentElement).toHaveTextContent('2.0 KiB'));
    expect(screen.getByText('上报剩余').parentElement).toHaveTextContent('0 B');

    const toggle = screen.getByRole('switch', { name: '声明做种' });
    fireEvent.click(toggle);
    await waitFor(() => expect(screen.getByRole('switch', { name: '声明做种' })).toBeChecked());
    expect(screen.getByText('已声明')).toBeInTheDocument();
    const put = fetchMock.mock.calls.find(([, init]) => (init as RequestInit | undefined)?.method === 'PUT');
    expect(String(put?.[0])).toBe('/api/v1/torrents/torrent-1/seeding-claim');
    expect((put?.[1] as RequestInit).body).toBe(JSON.stringify({ claimed: true }));
  });

  it('replaces the torrent cache and invalidates only the list, like the favorite toggle', async () => {
    const claimed = torrent({ seeding_claim: true });
    const api = { setSeedingClaim: vi.fn().mockResolvedValue(claimed) } as unknown as ApiClient;
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0, staleTime: Infinity } } });
    queryClient.setQueryData(queryKeys.torrents, [torrent()]);
    const invalidateQueries = vi.spyOn(queryClient, 'invalidateQueries');
    const wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
    const hook = renderHook(() => useSetSeedingClaim(api), { wrapper });

    await act(async () => hook.result.current.mutateAsync({ id: 'torrent-1', claimed: true }));

    expect(api.setSeedingClaim).toHaveBeenCalledWith('torrent-1', true, undefined);
    expect(queryClient.getQueryData(queryKeys.torrent('torrent-1'))).toEqual(claimed);
    expect(invalidateQueries).toHaveBeenCalledTimes(2);
    expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: queryKeys.torrents });
    expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: queryKeys.torrentStatus('torrent-1') });

    hook.unmount();
    queryClient.clear();
  });
});
