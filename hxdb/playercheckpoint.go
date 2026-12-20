package hxdb

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/hx"
	"github.com/helix-bedrock/world/mcdb"
)

const (
	checkpointPrefix     = "helix:player_checkpoint/"
	maxCheckpointColumns = 8
	maxCheckpointPlayers = 2
)

func (db *DB) StorePlayerCheckpoint(id [16]byte, columns []mcdb.LinkedColumn, players []mcdb.LinkedPlayer) (mcdb.PlayerPairResult, error) {
	return db.storePlayerCheckpoint(id, columns, players, nil, nil)
}

func (db *DB) storePlayerCheckpoint(id [16]byte, columns []mcdb.LinkedColumn, players []mcdb.LinkedPlayer, binding *mcdb.PlayerCheckpointBinding, receipt []byte) (mcdb.PlayerPairResult, error) {
	if db.conf.Store.NoSync || db.conf.Store.ReadOnly || db.conf.Blocks == nil || id == ([16]byte{}) {
		return mcdb.PlayerPairRejected, errors.New("hxdb: durable player checkpoint unavailable")
	}
	held, profiles, proof, err := checkpointInputs(columns, players)
	if err != nil {
		return mcdb.PlayerPairRejected, err
	}

	key := checkpointPrefix + hex.EncodeToString(id[:])
	db.flushMu.Lock()
	defer db.flushMu.Unlock()
	switch _, err := db.w.Level(key, nil); {
	case err == nil:
		return mcdb.PlayerPairUnknown, errors.New("hxdb: player checkpoint ID already used; read the receipt")
	case !errors.Is(err, hx.ErrNotFound):
		return mcdb.PlayerPairUnknown, err
	case db.pairUncertain:
		return mcdb.PlayerPairUnknown, errors.New("hxdb: player checkpoint requires store recovery")
	}
	if err := db.flush(); err != nil {
		return mcdb.PlayerPairRejected, err
	}
	if err := db.checkPairAliases(profiles); err != nil {
		return mcdb.PlayerPairRejected, err
	}
	if binding != nil {
		if err := db.checkBoundCheckpoint(held, profiles, *binding); err != nil {
			return mcdb.PlayerPairRejected, err
		}
	}
	round := db.w.NewRound()
	for _, p := range profiles {
		data := plainCheckpointProfile(p.Data)
		if binding != nil {
			data = markedCheckpointProfile(data, id)
		}
		if err := round.PutPlayer(hx.PlayerIDs(p.IDs), data); err != nil {
			return mcdb.PlayerPairRejected, err
		}
	}
	s := db.getScratch()
	defer db.putScratch(s)
	for _, next := range held {
		dim, pos, col := next.Dimension, next.Pos, next.Column
		if err := db.terrainKeys(s, dim, col); err != nil {
			return mcdb.PlayerPairRejected, err
		}
		bes, err := db.splitContainers(&s.split, hx.Dimension(dim), hx.ChunkPos(pos), col, round)
		if err != nil {
			return mcdb.PlayerPairRejected, err
		}
		split := *col
		split.BlockEntities = bes
		if err := db.storeColumnInto(round, s, hx.Dimension(dim), hx.ChunkPos(pos), &split, true); err != nil {
			return mcdb.PlayerPairRejected, err
		}
		if round.Size() > db.conf.RoundSize {
			return mcdb.PlayerPairRejected, errors.New("hxdb: player checkpoint exceeds the save round limit")
		}
	}
	round.PutLevel(key, proof[:])
	if binding != nil {
		round.PutLevel(boundCheckpointPrefix+hex.EncodeToString(id[:]), receipt)
	}
	if _, err := db.w.Commit(round); err != nil {
		stored, readErr := db.w.Level(key, nil)
		if readErr == nil && bytes.Equal(stored, proof[:]) && db.boundCheckpointCommitted(id, receipt) {
			return mcdb.PlayerPairCommitted, err
		}
		db.pairUncertain = true
		return mcdb.PlayerPairUnknown, errors.Join(err, readErr)
	}
	return mcdb.PlayerPairCommitted, nil
}

func (db *DB) PlayerCheckpointReceipt(id [16]byte) (bool, error) {
	return db.playerRoundReceipt(id, checkpointPrefix)
}

func checkpointInputs(columns []mcdb.LinkedColumn, players []mcdb.LinkedPlayer) ([]mcdb.LinkedColumn, []mcdb.LinkedPlayer, [sha256.Size]byte, error) {
	if len(columns) == 0 || len(columns) > maxCheckpointColumns || len(players) == 0 || len(players) > maxCheckpointPlayers {
		return nil, nil, [sha256.Size]byte{}, errors.New("hxdb: invalid player checkpoint participant or column count")
	}
	held, profiles := slices.Clone(columns), slices.Clone(players)
	slices.SortFunc(held, func(a, b mcdb.LinkedColumn) int {
		if x := cmp.Compare(a.Pos[0], b.Pos[0]); x != 0 {
			return x
		}
		return cmp.Compare(a.Pos[1], b.Pos[1])
	})
	slices.SortFunc(profiles, func(a, b mcdb.LinkedPlayer) int { return strings.Compare(a.IDs.MsaID, b.IDs.MsaID) })
	dim := held[0].Dimension
	bounds, ok := dim.Range()
	if !ok {
		return nil, nil, [sha256.Size]byte{}, errors.New("hxdb: unknown player checkpoint dimension")
	}
	input := make([]byte, 0, 2+1+len(held)*8+len(profiles)*3*sha256.Size)
	input = append(input, byte(len(held)), byte(len(profiles)), byte(dim))
	actors := map[int64]struct{}{}
	for i, next := range held {
		if next.Dimension != dim || next.Column == nil || next.Column.Chunk == nil ||
			next.Column.Chunk.Range() != bounds || i > 0 && next.Pos == held[i-1].Pos {
			return nil, nil, [sha256.Size]byte{}, errors.New("hxdb: invalid or duplicate player checkpoint column")
		}
		input = binary.LittleEndian.AppendUint32(input, uint32(next.Pos[0]))
		input = binary.LittleEndian.AppendUint32(input, uint32(next.Pos[1]))
		for _, a := range next.Column.Entities {
			if _, dup := actors[a.ID]; dup {
				return nil, nil, [sha256.Size]byte{}, errors.New("hxdb: duplicate actor in player checkpoint")
			}
			actors[a.ID] = struct{}{}
		}
	}
	for i, p := range profiles {
		ids := p.IDs
		if !validPairID(ids.MsaID) || (ids.SelfSignedID != "" && !validPairID(ids.SelfSignedID)) || len(p.Data) == 0 {
			return nil, nil, [sha256.Size]byte{}, errors.New("hxdb: invalid player checkpoint profile")
		}
		for _, previous := range profiles[:i] {
			for _, id := range [2]string{ids.MsaID, ids.SelfSignedID} {
				if id != "" && (strings.EqualFold(id, previous.IDs.MsaID) || strings.EqualFold(id, previous.IDs.SelfSignedID)) {
					return nil, nil, [sha256.Size]byte{}, errors.New("hxdb: duplicate player checkpoint identity")
				}
			}
		}
		payload, err := nbt.MarshalEncoding(plainCheckpointProfile(p.Data), nbt.LittleEndian)
		if err != nil {
			return nil, nil, [sha256.Size]byte{}, fmt.Errorf("hxdb: encode checkpoint profile: %w", err)
		}
		for _, digest := range [3][sha256.Size]byte{sha256.Sum256([]byte(ids.MsaID)), sha256.Sum256([]byte(ids.SelfSignedID)), sha256.Sum256(payload)} {
			input = append(input, digest[:]...)
		}
	}
	return held, profiles, sha256.Sum256(input), nil
}

var _ mcdb.PlayerCheckpointStore = (*DB)(nil)
