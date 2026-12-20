package hxdb

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/dbkey"
	"github.com/helix-bedrock/world/hx"
	"github.com/helix-bedrock/world/mcdb"
)

const playerPairPrefix = "helix:player_pair/"

func (db *DB) StorePlayerPair(id [16]byte, players [2]mcdb.LinkedPlayer) (mcdb.PlayerPairResult, error) {
	return db.storePlayerPair(id, players, nil)
}

func (db *DB) storePlayerPair(id [16]byte, players [2]mcdb.LinkedPlayer, certified *[2]mcdb.CertifiedPairOffer) (mcdb.PlayerPairResult, error) {
	if db.conf.Store.NoSync || db.conf.Store.ReadOnly || id == ([16]byte{}) {
		return mcdb.PlayerPairRejected, errors.New("hxdb: durable player pair unavailable")
	}
	receipt, err := pairReceipt(players)
	if err != nil {
		return mcdb.PlayerPairRejected, err
	}
	key := playerPairPrefix + hex.EncodeToString(id[:])
	db.flushMu.Lock()
	defer db.flushMu.Unlock()

	switch stored, err := db.w.Level(key, nil); {
	case err == nil && certified != nil:
		return mcdb.PlayerPairUnknown, errors.New("hxdb: certified pair ID already exists; verify its outcome")
	case err == nil && bytes.Equal(stored, receipt[:]):
		return mcdb.PlayerPairCommitted, nil
	case err == nil:
		return mcdb.PlayerPairRejected, errors.New("hxdb: conflicting player pair receipt")
	case !errors.Is(err, hx.ErrNotFound):
		return mcdb.PlayerPairUnknown, err
	case db.pairUncertain:
		return mcdb.PlayerPairUnknown, errors.New("hxdb: player pair requires store recovery")
	}
	if err := db.flush(); err != nil {
		return mcdb.PlayerPairRejected, err
	}
	if err := db.checkPairAliases(players[:]); err != nil {
		return mcdb.PlayerPairRejected, err
	}
	if certified != nil {
		if err := db.checkCertifiedPlayerPair(players, *certified); err != nil {
			return mcdb.PlayerPairRejected, err
		}
	}
	round := db.w.NewRound()
	for _, p := range players {
		if err := round.PutPlayer(hx.PlayerIDs(p.IDs), plainCheckpointProfile(p.Data)); err != nil {
			return mcdb.PlayerPairRejected, err
		}
	}
	round.PutLevel(key, receipt[:])
	if _, err := db.w.Commit(round); err != nil {
		stored, readErr := db.w.Level(key, nil)
		if readErr == nil && bytes.Equal(stored, receipt[:]) {
			return mcdb.PlayerPairCommitted, err
		}
		db.pairUncertain = true
		if certified != nil {
			db.tradePersistenceFailed.Store(true)
		}
		return mcdb.PlayerPairUnknown, errors.Join(err, readErr)
	}
	return mcdb.PlayerPairCommitted, nil
}

func (db *DB) PlayerPairReceipt(id [16]byte) (bool, error) {
	return db.playerRoundReceipt(id, playerPairPrefix)
}

func (db *DB) playerRoundReceipt(id [16]byte, prefix string) (bool, error) {
	if id == ([16]byte{}) {
		return false, errors.New("hxdb: missing player pair ID")
	}
	db.flushMu.Lock()
	defer db.flushMu.Unlock()
	b, err := db.w.Level(prefix+hex.EncodeToString(id[:]), nil)
	if errors.Is(err, hx.ErrNotFound) {
		if db.pairUncertain {
			return false, errors.New("hxdb: player pair requires store recovery")
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(b) != sha256.Size {
		return false, errors.New("hxdb: invalid player pair receipt")
	}
	return true, nil
}

func pairReceipt(players [2]mcdb.LinkedPlayer) ([sha256.Size]byte, error) {
	if players[0].IDs.MsaID > players[1].IDs.MsaID {
		players[0], players[1] = players[1], players[0]
	}
	var proof [2][3][sha256.Size]byte
	for i, p := range players {
		ids := p.IDs
		if !validPairID(ids.MsaID) || (ids.SelfSignedID != "" && !validPairID(ids.SelfSignedID)) {
			return [sha256.Size]byte{}, errors.New("hxdb: invalid player pair identity")
		}
		for _, a := range [2]string{ids.MsaID, ids.SelfSignedID} {
			other := players[1-i].IDs
			if a != "" && (strings.EqualFold(a, other.MsaID) || strings.EqualFold(a, other.SelfSignedID)) {
				return [sha256.Size]byte{}, errors.New("hxdb: duplicated player pair identity")
			}
		}
		if len(p.Data) == 0 {
			return [sha256.Size]byte{}, errors.New("hxdb: missing player pair profile")
		}
		data, err := nbt.MarshalEncoding(plainCheckpointProfile(p.Data), nbt.LittleEndian)
		if err != nil {
			return [sha256.Size]byte{}, fmt.Errorf("hxdb: encode player pair profile: %w", err)
		}
		proof[i] = [3][sha256.Size]byte{sha256.Sum256([]byte(ids.MsaID)), sha256.Sum256([]byte(ids.SelfSignedID)), sha256.Sum256(data)}
	}
	b := make([]byte, 0, len(proof)*len(proof[0])*sha256.Size)
	for _, player := range proof {
		for _, digest := range player {
			b = append(b, digest[:]...)
		}
	}
	return sha256.Sum256(b), nil
}

func validPairID(id string) bool {
	return len(id) > 0 && len(id) <= 128 && utf8.ValidString(id) &&
		strings.IndexFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}

func (db *DB) checkPairAliases(players []mcdb.LinkedPlayer) error {
	var records [2]string
	for i, p := range players {
		for _, id := range [2]string{p.IDs.MsaID, p.IDs.SelfSignedID} {
			if id == "" {
				continue
			}
			raw, err := db.w.PlayerRecord(dbkey.PlayerPrefix+id, nil)
			if errors.Is(err, hx.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			var lookup map[string]any
			if err := nbt.UnmarshalEncoding(raw, &lookup, nbt.LittleEndian); err != nil {
				return err
			}
			serverID, _ := lookup["ServerId"].(string)
			ownerID, _ := lookup["MsaId"].(string)
			if ownerID != p.IDs.MsaID || !strings.HasPrefix(serverID, dbkey.PlayerServerPrefix) || len(serverID) <= len(dbkey.PlayerServerPrefix) ||
				(records[i] != "" && records[i] != serverID) {
				return errors.New("hxdb: inconsistent player pair lookup")
			}
			records[i] = serverID
		}
	}
	if len(players) == 2 && records[0] != "" && records[0] == records[1] {
		return errors.New("hxdb: both accounts resolve to one player record")
	}
	return nil
}

var _ mcdb.PlayerPairStore = (*DB)(nil)
