import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest';
import { ApiClient } from '../api/client';
import { ApiError } from '../api/errors';

beforeEach(() => vi.stubGlobal('fetch', vi.fn()));
afterEach(() => vi.unstubAllGlobals());

function response(body: unknown, init: ResponseInit = {}) {
  return new Response(body === undefined ? null : JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' }, ...init });
}

describe('ApiClient', () => {
  it('sends password-only login JSON without a bearer token and accepts a JSON response', async () => {
    vi.mocked(fetch).mockResolvedValue(response({ token: 'opaque', token_type: 'Bearer', expires_in: 60 }));
    const api = new ApiClient({ getToken: () => 'must-not-send' });
    const controller = new AbortController();
    await expect(api.login('secret', controller.signal)).resolves.toMatchObject({ token: 'opaque' });
    const request = vi.mocked(fetch).mock.calls[0][1] as RequestInit;
    expect(new Headers(request.headers).get('Authorization')).toBeNull();
    expect(new Headers(request.headers).get('Content-Type')).toBe('application/json');
    expect(request.body).toBe(JSON.stringify({ password: 'secret' }));
    expect(request.cache).toBe('no-store');
    expect(request.signal).toBe(controller.signal);
  });

  it('adds the bearer header to management calls', async () => {
    vi.mocked(fetch).mockResolvedValue(response([]));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await api.listTorrents();
    const request = vi.mocked(fetch).mock.calls[0][1] as RequestInit;
    expect(new Headers(request.headers).get('Authorization')).toBe('Bearer opaque');
  });

  it('fetches runtime stats through the additive endpoint', async () => {
    const stats = {
      started_at: '2026-09-23T09:00:00Z',
      version: 'dev',
      cache: { used_bytes: 1, capacity_bytes: 2, hits: 0, misses: 0, evictions: 0, evicted_bytes: 0, put_rejections: 0, pin_reservation_rejections: 0 },
      transfer: { downloaded_bytes: 3, uploaded_bytes: 4 },
      prefetch: { buffered_bytes: 0, active_pieces: 0, active_bytes: 0 },
    };
    vi.mocked(fetch).mockResolvedValue(response(stats));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await expect(api.getRuntimeStats()).resolves.toEqual(stats);
    expect(String(vi.mocked(fetch).mock.calls[0][0])).toBe('/api/v1/stats');
  });

  it('lets fetch set multipart boundaries', async () => {
    vi.mocked(fetch).mockResolvedValue(response({ id: 'a' }));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await api.addTorrent(new File(['payload'], 'x.torrent'));
    const request = vi.mocked(fetch).mock.calls[0][1] as RequestInit;
    expect(new Headers(request.headers).get('Content-Type')).toBeNull();
    expect(request.body).toBeInstanceOf(FormData);
  });

  it('reads the experiment view from the experiment endpoint', async () => {
    const experiment = {
      settings: { mode: 'inject', rate_bytes_per_second: 2_097_152, multiplier: 0, jitter_percent: 20, cap_bytes: 0 },
      seed: 42,
      announce_log: '/var/log/torrentfs/experiment.jsonl',
      peer_sample_interval_seconds: 5,
      totals: {
        real_uploaded_bytes: 5_000_000,
        real_uploaded_at_last_announce_bytes: 0,
        reported_uploaded_bytes: 4_197_247,
        overreported_bytes: 4_197_247,
        pending_real_upload_bytes: 5_000_000,
      },
      torrents: [{
        info_hash: 'abc123',
        real_uploaded_bytes: 5_000_000,
        real_uploaded_at_last_announce_bytes: 0,
        reported_uploaded_bytes: 4_197_247,
        last_announce_at: '2026-11-05T15:12:00.123456Z',
      }],
    };
    vi.mocked(fetch).mockResolvedValue(response(experiment));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await expect(api.getExperiment()).resolves.toEqual(experiment);
    const [url, request] = vi.mocked(fetch).mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/v1/experiments/upload');
    expect(request.method ?? 'GET').toBe('GET');
    expect(new Headers(request.headers).get('Authorization')).toBe('Bearer opaque');
  });

  it('reads the download report experiment from its own endpoint', async () => {
    const experiment = {
      settings: { mode: 'underreport', ratio: 0.5 },
      torrents: [{
        info_hash: 'abc123',
        real_downloaded_bytes: 4096,
        real_downloaded_at_last_announce_bytes: 4000,
        reported_downloaded_bytes: 2000,
        last_announce_at: '2026-12-16T15:12:00Z',
      }],
    };
    vi.mocked(fetch).mockResolvedValue(response(experiment));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await expect(api.getDownloadExperiment()).resolves.toEqual(experiment);
    const [url, request] = vi.mocked(fetch).mock.calls.at(-1) as [string, RequestInit];
    expect(url).toBe('/api/v1/experiments/download');
    expect(request.method ?? 'GET').toBe('GET');
  });

  it('reports WWW-Authenticate and invokes the unauthorized hook only for management calls', async () => {
    const onUnauthorized = vi.fn();
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ error: 'unauthorized' }, { status: 401, statusText: 'Unauthorized', headers: { 'WWW-Authenticate': 'Bearer' } }))
      .mockResolvedValueOnce(response({ error: 'invalid credentials' }, { status: 401, statusText: 'Unauthorized' }));
    const api = new ApiClient({ getToken: () => 'opaque', onUnauthorized });
    await expect(api.listTorrents()).rejects.toMatchObject({ status: 401, wwwAuthenticate: 'Bearer' });
    expect(onUnauthorized).toHaveBeenCalledOnce();
    expect(onUnauthorized).toHaveBeenCalledWith('opaque');
    await expect(api.login('wrong')).rejects.toBeInstanceOf(ApiError);
    expect(onUnauthorized).toHaveBeenCalledOnce();
  });

  it('accepts a 204 logout with no JSON body', async () => {
    vi.mocked(fetch).mockResolvedValue(new Response(null, { status: 204 }));
    const api = new ApiClient();
    await expect(api.logout('opaque')).resolves.toBeUndefined();
  });
});

describe('ApiClient subtitle upload', () => {
  it('sends video_path and the file as multipart without a manual boundary', async () => {
    const responseBody = {
      torrent_id: 'abc',
      video_path: 'Movie.2026.mkv',
      path: 'Movie.2026.srt',
      mount_path: 'Show/Movie.2026.srt',
      format: 'srt',
      size: 4,
      updated_at: '2026-09-26T12:00:00Z',
      replaced: false,
    };
    vi.mocked(fetch).mockResolvedValue(response({ ...responseBody }));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await expect(api.uploadSubtitle('abc/def', 'Movie.2026.mkv', new File(['sub'], 'Movie.2026.srt'))).resolves.toEqual(responseBody);

    const call = vi.mocked(fetch).mock.calls[0];
    expect(String(call[0])).toBe('/api/v1/torrents/abc%2Fdef/subtitles');
    const request = call[1] as RequestInit;
    expect(request.method).toBe('PUT');
    expect(new Headers(request.headers).get('Content-Type')).toBeNull();
    const body = request.body as FormData;
    expect(body.get('video_path')).toBe('Movie.2026.mkv');
    expect((body.get('file') as File).name).toBe('Movie.2026.srt');
  });

  it('deletes a subtitle by its torrent-relative path', async () => {
    vi.mocked(fetch).mockResolvedValue(new Response(null, { status: 204 }));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await expect(api.deleteSubtitle('abc/def', 'Season 1/E01.srt')).resolves.toBeUndefined();

    const call = vi.mocked(fetch).mock.calls[0];
    expect(String(call[0])).toBe('/api/v1/torrents/abc%2Fdef/subtitles?path=Season%201%2FE01.srt');
    expect((call[1] as RequestInit).method).toBe('DELETE');
  });

  it('exposes the stable error code from a rejected upload', async () => {
    vi.mocked(fetch).mockResolvedValue(
      response({ error: '字幕文件名必须与目标视频的名称严格对应。', code: 'subtitle_name_mismatch' }, { status: 415, statusText: 'Unsupported Media Type' }),
    );
    const api = new ApiClient({ getToken: () => 'opaque' });
    await expect(api.uploadSubtitle('abc', 'Movie.2026.mkv', new File(['x'], 'other.srt'))).rejects.toMatchObject({
      status: 415,
      code: 'subtitle_name_mismatch',
    });
  });
});

describe('ApiClient favorite and prune calls', () => {
  it('sends a favorite update to the per-torrent endpoint', async () => {
    vi.mocked(fetch).mockResolvedValue(response({ id: 'abc', favorite: true }));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await api.setFavorite('abc/def', true);

    const call = vi.mocked(fetch).mock.calls[0];
    expect(String(call[0])).toBe('/api/v1/torrents/abc%2Fdef/favorite');
    const request = call[1] as RequestInit;
    expect(request.method).toBe('PUT');
    expect(request.body).toBe(JSON.stringify({ favorite: true }));
  });

  it('sends the prune threshold as older_than_days', async () => {
    vi.mocked(fetch).mockResolvedValue(response({ operations: [], excluded_favorites: 0 }));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await expect(api.pruneTorrents(30)).resolves.toEqual({ operations: [], excluded_favorites: 0 });

    const call = vi.mocked(fetch).mock.calls[0];
    expect(String(call[0])).toBe('/api/v1/torrents/prune');
    const request = call[1] as RequestInit;
    expect(request.method).toBe('POST');
    expect(request.body).toBe(JSON.stringify({ older_than_days: 30 }));
  });
});

describe('ApiClient category calls', () => {
  it('lists and creates categories', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(response([{ name: 'movies', created_at: '2026-09-28T08:00:00Z' }]))
      .mockResolvedValueOnce(response({ name: 'series', created_at: '2026-09-28T08:01:00Z' }, { status: 201 }));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await expect(api.listCategories()).resolves.toHaveLength(1);
    await expect(api.createCategory('series')).resolves.toMatchObject({ name: 'series' });
    const post = vi.mocked(fetch).mock.calls[1];
    expect(String(post[0])).toBe('/api/v1/categories');
    expect((post[1] as RequestInit).method).toBe('POST');
    expect((post[1] as RequestInit).body).toBe(JSON.stringify({ name: 'series' }));
  });

  it('sends a torrent category assignment and supports clearing it', async () => {
    vi.mocked(fetch)
      .mockResolvedValueOnce(response({ id: 'abc', category: 'movies' }))
      .mockResolvedValueOnce(response({ id: 'abc', category: '' }));
    const api = new ApiClient({ getToken: () => 'opaque' });
    await api.setTorrentCategory('abc/def', 'movies');
    await api.setTorrentCategory('abc/def', '');
    expect(String(vi.mocked(fetch).mock.calls[0][0])).toBe('/api/v1/torrents/abc%2Fdef/category');
    expect((vi.mocked(fetch).mock.calls[1][1] as RequestInit).body).toBe(JSON.stringify({ category: '' }));
  });
});

describe('ApiClient configuration save', () => {
  it('writes a sparse patch with the baseline and the bearer header', async () => {
    const result = { applied: ['log.level'], restart_required: [], persisted: true };
    vi.mocked(fetch).mockResolvedValue(response(result));
    const api = new ApiClient({ getToken: () => 'opaque' });

    await expect(api.saveConfig({ baseline: 'digest', patch: { 'log.level': 'debug' } })).resolves.toEqual(result);

    const [url, request] = vi.mocked(fetch).mock.calls[0] as [string, RequestInit];
    expect(url).toBe('/api/v1/config');
    expect(request.method).toBe('PUT');
    expect(request.body).toBe(JSON.stringify({ baseline: 'digest', patch: { 'log.level': 'debug' } }));
    expect(new Headers(request.headers).get('Authorization')).toBe('Bearer opaque');
  });

  it('keeps the structured failure payload of a rejected save', async () => {
    vi.mocked(fetch).mockResolvedValue(response({
      error: '配置校验失败',
      code: 'invalid',
      field_errors: [{ path: 'log.level', message: 'must be one of debug, info, warn, error' }],
      applied: [],
      restart_required: [],
      persisted: false,
    }, { status: 400, statusText: 'Bad Request' }));
    const api = new ApiClient();

    await expect(api.saveConfig({ baseline: 'digest', patch: { 'log.level': 'verbose' } })).rejects.toMatchObject({
      status: 400,
      code: 'invalid',
      payload: {
        field_errors: [{ path: 'log.level', message: 'must be one of debug, info, warn, error' }],
      },
    });
  });
});
