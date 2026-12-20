package hx

import (
	"errors"
	"strings"

	"github.com/helix-bedrock/world/dbkey"
	"github.com/helix-bedrock/world/hx/store"
)

func (s *Snapshot) LoadAuditedPlayer(ids PlayerIDs, maxRound uint64) (map[string]any, bool, error) {
	if maxRound == 0 || maxRound > s.Round() || ids.MsaID == "" {
		return nil, false, nil
	}
	look, ok, err := s.playerLookup(PlayerIDs{MsaID: ids.MsaID})
	if err != nil || !ok {
		return nil, false, err
	}
	if look.MsaID != ids.MsaID || look.SelfSignedID != ids.SelfSignedID ||
		!strings.HasPrefix(look.ServerID, dbkey.PlayerServerPrefix) {
		return nil, false, nil
	}
	for _, id := range [2]string{ids.MsaID, ids.SelfSignedID} {
		if id == "" {
			continue
		}
		alias, ok, err := s.playerLookup(PlayerIDs{MsaID: id})
		if err != nil || !ok {
			return nil, false, err
		}
		if alias != look {
			return nil, false, nil
		}
		e, err := s.sn.Stat(s.w.players, []byte(dbkey.PlayerPrefix+id))
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if e.Kind != KindPlayer || e.Round == 0 || e.Round > maxRound {
			return nil, false, nil
		}
	}
	e, err := s.sn.Stat(s.w.players, []byte(look.ServerID))
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if e.Kind != KindPlayer || e.Round == 0 || e.Round > maxRound {
		return nil, false, nil
	}
	return s.LoadPlayer(PlayerIDs{MsaID: ids.MsaID})
}
