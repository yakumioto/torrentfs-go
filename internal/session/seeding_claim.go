package session

import (
	"context"
	"sync/atomic"

	"github.com/anacrolix/torrent/metainfo"
)

// SetSeedingClaim sets or clears the experimental seeding claim on one torrent
// and persists it in the sidecar.
//
// The claim reports nothing by itself: the [experiments.seeding] mode decides
// whether a claimed torrent announces zero remaining bytes. The flag is also
// independent of the torrent's real pieces, which is what the experiment
// measures: whether a tracker can tell a claim from the data behind it.
func (s *Session) SetSeedingClaim(ctx context.Context, id string, claimed bool) (TorrentView, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hash, err := parseInfoHash(id)
	if err != nil {
		return TorrentView{}, ErrUnknownTorrent
	}
	unlock := s.lockHash(hash)
	defer unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureActiveLocked(); err != nil {
		return TorrentView{}, err
	}
	entry, ok := s.states[hash]
	if !ok {
		return TorrentView{}, ErrUnknownTorrent
	}
	switch entry.State {
	case StateDeleting, StateDeleteFailed:
		return TorrentView{}, ErrDeleting
	}
	updated := cloneRegistryEntry(entry)
	updated.SeedingClaim = claimed
	if err := s.writeRegistryEntryLocked(updated); err != nil {
		s.logger.Error("torrent seeding claim update failed", "hash", hash.HexString(), "err", err)
		return TorrentView{}, err
	}
	s.states[hash] = updated
	s.publishSeedingClaimLocked(hash, claimed)
	s.logger.Info("torrent seeding claim updated", "hash", hash.HexString(), "claimed", claimed)
	return s.buildView(hash, s.torrents[hash], updated), nil
}

// ClaimedSeeding reports whether the operator claimed one torrent as seeding.
//
// It is the experiments.SeedingClaimSource the announce reporter asks, so it
// reads the lock-free mirror instead of the registry: an announce is rewritten
// while the client holds its own locks, and the management API holds mu for the
// whole duration of a sidecar write.
func (s *Session) ClaimedSeeding(infoHashHex string) bool {
	value, ok := s.seedingClaims.Load(infoHashHex)
	if !ok {
		return false
	}
	claim, ok := value.(*atomic.Bool)
	return ok && claim.Load()
}

// publishSeedingClaimLocked mirrors one torrent's persisted claim for the
// announce path. The caller holds mu, so the mirror of one hash is written by
// one goroutine at a time.
//
// The mirror is published where a claim can become true: the registry load and
// SetSeedingClaim. Everywhere else a torrent's claim is false and a missing
// entry reads as false.
func (s *Session) publishSeedingClaimLocked(hash metainfo.Hash, claimed bool) {
	value, _ := s.seedingClaims.LoadOrStore(hash.HexString(), new(atomic.Bool))
	if claim, ok := value.(*atomic.Bool); ok {
		claim.Store(claimed)
	}
}

// forgetSeedingClaimLocked drops the mirror of a torrent whose sidecar is gone,
// so a later torrent with the same info hash starts unclaimed.
func (s *Session) forgetSeedingClaimLocked(hash metainfo.Hash) {
	s.seedingClaims.Delete(hash.HexString())
}
