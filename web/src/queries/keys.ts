export const queryKeys = {
  torrents: ['torrents'] as const,
  categories: ['categories'] as const,
  runtimeStats: ['runtime-stats'] as const,
  config: ['config'] as const,
  experiments: ['experiments'] as const,
  seedingExperiment: ['seeding-experiment'] as const,
  downloadExperiment: ['download-experiment'] as const,
  handoffTarget: ['handoff-target'] as const,
  torrent: (id: string) => ['torrent', id] as const,
  torrentStatus: (id: string) => ['torrent-status', id] as const,
  operation: (operationId: string) => ['operation', operationId] as const,
};
