package hxdb

import (
	"strings"

	"github.com/helix-bedrock/world/hx"
	"github.com/helix-bedrock/world/mcdb"
)

func (db *DB) TradePersistenceHealthy() bool {
	return !db.conf.Store.NoSync && !db.conf.Store.ReadOnly && !db.tradePersistenceFailed.Load()
}

func (db *DB) LoadAuditedBaselinePlayer(ids mcdb.PlayerIDs, maxRound uint64) (map[string]any, bool, error) {
	if maxRound == 0 || !db.TradePersistenceHealthy() || !validPairID(ids.MsaID) ||
		(ids.SelfSignedID != "" && !validPairID(ids.SelfSignedID)) {
		return nil, false, nil
	}
	db.flushMu.Lock()
	defer db.flushMu.Unlock()
	if db.pairUncertain {
		return nil, false, nil
	}
	db.mu.Lock()
	for pending := range db.held.players {
		for _, a := range [2]string{ids.MsaID, ids.SelfSignedID} {
			if a != "" && (strings.EqualFold(a, pending.MsaID) || strings.EqualFold(a, pending.SelfSignedID)) {
				db.mu.Unlock()
				return nil, false, nil
			}
		}
	}
	s, err := db.w.Snapshot()
	db.mu.Unlock()
	if err != nil {
		return nil, false, err
	}
	defer s.Release()
	out, ok, err := s.LoadAuditedPlayer(hx.PlayerIDs(ids), maxRound)
	if err != nil || !ok {
		return nil, false, err
	}
	delete(out, currentCheckpointTag)
	return out, true, nil
}
