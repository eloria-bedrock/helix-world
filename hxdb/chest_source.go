package hxdb

import (
	"bytes"
	"errors"
	"maps"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/cube"
	"github.com/helix-bedrock/world/hx"
	"github.com/helix-bedrock/world/mcdb"
	"github.com/helix-bedrock/world/nbtkey"
)

type ChestSourceCutoff struct {
	db    *DB
	round uint64
}

type auditedChestHalf struct {
	chunk *hx.AuditedChunk
	data  map[string]any
	block uint32
}

func (db *DB) CaptureChestSourceCutoff(maxPersistedAuditRound uint64) (ChestSourceCutoff, error) {
	if !db.TradePersistenceHealthy() || maxPersistedAuditRound == 0 {
		return ChestSourceCutoff{}, hx.ErrOutsideAuditCutoff
	}
	db.flushMu.Lock()
	defer db.flushMu.Unlock()
	if db.pairUncertain {
		return ChestSourceCutoff{}, hx.ErrOutsideAuditCutoff
	}
	s, err := db.w.Snapshot()
	if err != nil {
		return ChestSourceCutoff{}, err
	}
	defer s.Release()
	if maxPersistedAuditRound > s.Round() {
		return ChestSourceCutoff{}, hx.ErrOutsideAuditCutoff
	}
	return ChestSourceCutoff{db: db, round: maxPersistedAuditRound}, nil
}

func (db *DB) ReadChestSourceAtCutoff(cutoff ChestSourceCutoff, ref mcdb.ChestSourceRef) (mcdb.CheckpointSlotItem, bool, error) {
	if !db.acceptChestSourceCutoff(cutoff, ref) {
		return mcdb.CheckpointSlotItem{}, false, nil
	}
	s, err := db.chestSourceSnapshot(ref.Dimension, ref.Chunk)
	if err != nil || s == nil {
		return mcdb.CheckpointSlotItem{}, false, err
	}
	defer s.Release()
	h, err := db.loadAuditedChestHalf(s, cutoff.round, ref)
	if err != nil {
		return auditedChestResult(mcdb.CheckpointSlotItem{}, err)
	}
	if h.data[nbtkey.PairX] != nil || h.data[nbtkey.PairZ] != nil || h.data[nbtkey.PairLead] != nil {
		return mcdb.CheckpointSlotItem{}, false, nil
	}
	item, err := h.slot(ref)
	return auditedChestResult(item, err)
}

func (db *DB) ReadPairedChestSourceAtCutoff(cutoff ChestSourceCutoff, ref mcdb.PairedChestSourceRef) (mcdb.CheckpointSlotItem, bool, error) {
	source, other := ref.Source, ref.OtherBlock
	if !db.acceptChestSourceCutoff(cutoff, source) || !adjacentChestHalves(source.Block, other) {
		return mcdb.CheckpointSlotItem{}, false, nil
	}
	peer := mcdb.ChestSourceRef{Dimension: source.Dimension, Chunk: mcdb.ChunkPos{other[0] >> 4, other[2] >> 4}, Block: other, Slot: source.Slot}
	s, err := db.chestSourceSnapshot(source.Dimension, source.Chunk, peer.Chunk)
	if err != nil || s == nil {
		return mcdb.CheckpointSlotItem{}, false, err
	}
	defer s.Release()
	a, err := db.loadAuditedChestHalf(s, cutoff.round, source)
	if err != nil {
		return auditedChestResult(mcdb.CheckpointSlotItem{}, err)
	}
	b, err := db.loadAuditedChestHalf(s, cutoff.round, peer)
	if err != nil {
		return auditedChestResult(mcdb.CheckpointSlotItem{}, err)
	}
	if a.block != b.block || !a.matchesPair(other, ref.SourceLead) || !b.matchesPair(source.Block, !ref.SourceLead) {
		return mcdb.CheckpointSlotItem{}, false, nil
	}
	_, state, _ := db.conf.Blocks.RuntimeIDToState(a.block)
	facing, _ := state["minecraft:cardinal_direction"].(string)
	switch facing {
	case "north", "south":
		if source.Block[0] == other[0] {
			return mcdb.CheckpointSlotItem{}, false, nil
		}
	case "west", "east":
		if source.Block[2] == other[2] {
			return mcdb.CheckpointSlotItem{}, false, nil
		}
	default:
		return mcdb.CheckpointSlotItem{}, false, nil
	}
	if _, err := b.slot(peer); err != nil {
		return auditedChestResult(mcdb.CheckpointSlotItem{}, err)
	}
	item, err := a.slot(source)
	return auditedChestResult(item, err)
}

func adjacentChestHalves(a, b [3]int32) bool {
	dx, dz := int64(a[0])-int64(b[0]), int64(a[2])-int64(b[2])
	return a[1] == b[1] && ((dx == 0 && (dz == 1 || dz == -1)) || (dz == 0 && (dx == 1 || dx == -1)))
}

func (db *DB) acceptChestSourceCutoff(cutoff ChestSourceCutoff, ref mcdb.ChestSourceRef) bool {
	yr, ok := ref.Dimension.Range()
	return cutoff.db == db && cutoff.round != 0 && db.TradePersistenceHealthy() && db.conf.Blocks != nil &&
		ref.Slot < 27 && ok && ref.Block[0]>>4 == ref.Chunk[0] && ref.Block[2]>>4 == ref.Chunk[1] &&
		int(ref.Block[1]) >= yr[0] && int(ref.Block[1]) <= yr[1]
}

func (db *DB) chestSourceSnapshot(dim mcdb.Dimension, keys ...mcdb.ChunkPos) (*hx.Snapshot, error) {
	db.flushMu.Lock()
	defer db.flushMu.Unlock()
	if db.pairUncertain || !db.TradePersistenceHealthy() {
		return nil, nil
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, key := range keys {
		if _, pending := db.held.chunks[chunkID{dim: dim, pos: key}]; pending {
			return nil, nil
		}
	}
	return db.w.Snapshot()
}

func (db *DB) loadAuditedChestHalf(s *hx.Snapshot, cutoff uint64, ref mcdb.ChestSourceRef) (auditedChestHalf, error) {
	c, err := s.AuditedChunk(hx.Dimension(ref.Dimension), hx.ChunkPos(ref.Chunk), cutoff)
	if err != nil {
		return auditedChestHalf{}, err
	}
	terrain, err := c.Terrain()
	if err != nil {
		return auditedChestHalf{}, err
	}
	x, y, z := ref.Block[0], ref.Block[1], ref.Block[2]
	rid := terrain.Block(uint8(x&15), int16(y), uint8(z&15), 0)
	if name, _, ok := db.conf.Blocks.RuntimeIDToState(rid); !ok || name != "minecraft:chest" {
		return auditedChestHalf{}, hx.ErrOutsideAuditCutoff
	}
	objects, err := c.Objects()
	if err != nil {
		return auditedChestHalf{}, err
	}
	block := cube.Pos{int(x), int(y), int(z)}
	var chest map[string]any
	for _, sh := range objects.BlockEntities {
		at, err := shellPos(sh)
		if err != nil {
			return auditedChestHalf{}, err
		}
		if at != block {
			continue
		}
		if chest != nil {
			return auditedChestHalf{}, hx.ErrOutsideAuditCutoff
		}
		raw, err := c.ExpandBlockShell(sh)
		if err != nil {
			return auditedChestHalf{}, err
		}
		if err := nbt.UnmarshalEncoding(raw, &chest, nbt.LittleEndian); err != nil {
			return auditedChestHalf{}, err
		}
	}
	if chest == nil || chest[nbtkey.ID] != "Chest" || chest[nbtkey.X] != x || chest[nbtkey.Y] != y || chest[nbtkey.Z] != z ||
		chest["LootTable"] != nil || chest[hx.LightMarker] != nil {
		return auditedChestHalf{}, hx.ErrOutsideAuditCutoff
	}
	return auditedChestHalf{chunk: c, data: chest, block: rid}, nil
}

func (h auditedChestHalf) matchesPair(other [3]int32, lead bool) bool {
	var role uint8
	if lead {
		role = 1
	}
	return h.data[nbtkey.PairX] == other[0] && h.data[nbtkey.PairZ] == other[2] &&
		h.data[nbtkey.PairLead] == role && h.data[nbtkey.ForceUnpair] == nil
}

func (h auditedChestHalf) slot(ref mcdb.ChestSourceRef) (mcdb.CheckpointSlotItem, error) {
	var empty mcdb.CheckpointSlotItem
	x, y, z := ref.Block[0], ref.Block[1], ref.Block[2]
	chest := h.data
	slot, split, err := h.chunk.ContainerSlot(hx.Local(int(x), int(y), int(z)), ref.Slot)
	if err != nil {
		return empty, err
	}
	if split {
		if chest[nbtkey.Items] != nil {
			return empty, hx.ErrOutsideAuditCutoff
		}
		if slot == nil {
			return mcdb.CheckpointSlotItem{Empty: true}, nil
		}
		var data map[string]any
		// Split slot records are list element compounds without their root header.
		raw := append([]byte{10, 0, 0}, slot...)
		if err := nbt.UnmarshalEncoding(raw, &data, nbt.LittleEndian); err != nil {
			return empty, err
		}
		if data[nbtkey.Slot] != ref.Slot {
			return empty, hx.ErrOutsideAuditCutoff
		}
		chest[nbtkey.Items] = []any{data}
	}
	item, err := readCheckpointSlot(chest, nbtkey.Items, ref.Slot)
	if err != nil || item.Empty {
		return item, err
	}
	item.Data = maps.Clone(item.Data)
	delete(item.Data, nbtkey.Slot)
	raw, err := nbt.MarshalEncoding(item.Data, nbt.LittleEndian)
	if err != nil {
		return empty, err
	}
	if bytes.Contains(raw, []byte(hx.ItemsRefTag)) || bytes.Contains(raw, []byte(hx.PagesRefTag)) {
		return empty, hx.ErrOutsideAuditCutoff
	}
	return item, nil
}

func auditedChestResult(item mcdb.CheckpointSlotItem, err error) (mcdb.CheckpointSlotItem, bool, error) {
	if errors.Is(err, hx.ErrOutsideAuditCutoff) || errors.Is(err, hx.ErrNotFound) {
		return mcdb.CheckpointSlotItem{}, false, nil
	}
	return item, err == nil, err
}
