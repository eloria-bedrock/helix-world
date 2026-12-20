package hxdb

import (
	"bytes"
	"errors"
	"maps"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/chunk"
	"github.com/helix-bedrock/world/cube"
	"github.com/helix-bedrock/world/hx"
	"github.com/helix-bedrock/world/mcdb"
	"github.com/helix-bedrock/world/nbtkey"
)

type pairedCheckpointRecord struct {
	Version    uint8
	Single     []byte
	OtherBlock []int32
	SourceLead uint8
}

func encodePairedCheckpoint(b mcdb.PlayerCheckpointBinding, single []byte) ([]byte, error) {
	a, z := b.Block, *b.PairBlock
	dx, dz := int64(a[0])-int64(z[0]), int64(a[2])-int64(z[2])
	if a[1] != z[1] || !((dx == 0 && (dz == 1 || dz == -1)) || (dz == 0 && (dx == 1 || dx == -1))) {
		return nil, errors.New("hxdb: bound chest halves must be adjacent on the same level")
	}
	var lead uint8
	if b.SourceLead {
		lead = 1
	}
	out, err := nbt.MarshalEncoding(pairedCheckpointRecord{2, single, z[:], lead}, nbt.LittleEndian)
	if err == nil && len(out) > maxBoundReceiptSize {
		return nil, errors.New("hxdb: paired player checkpoint receipt exceeds its limit")
	}
	return out, err
}

func decodePairedCheckpoint(raw []byte) (mcdb.PlayerCheckpointBinding, error) {
	var rec pairedCheckpointRecord
	if err := nbt.UnmarshalEncoding(raw, &rec, nbt.LittleEndian); err != nil {
		return mcdb.PlayerCheckpointBinding{}, err
	}
	if rec.Version != 2 || rec.SourceLead > 1 || len(rec.OtherBlock) != 3 {
		return mcdb.PlayerCheckpointBinding{}, errors.New("hxdb: invalid paired checkpoint receipt")
	}
	b, err := decodeSingleCheckpointBinding(rec.Single)
	if err != nil {
		return mcdb.PlayerCheckpointBinding{}, err
	}
	other := [3]int32(rec.OtherBlock)
	b.PairBlock, b.SourceLead = &other, rec.SourceLead == 1
	again, err := recordCheckpointBinding(b)
	if err != nil || !bytes.Equal(again, raw) {
		return mcdb.PlayerCheckpointBinding{}, errors.New("hxdb: noncanonical paired checkpoint receipt")
	}
	return b, nil
}

func (db *DB) checkPairedBoundCheckpoint(held []mcdb.LinkedColumn, profiles []mcdb.LinkedPlayer, b mcdb.PlayerCheckpointBinding) error {
	other := *b.PairBlock
	otherChunk := mcdb.ChunkPos{other[0] >> 4, other[2] >> 4}
	want := 1
	if b.Chunk != otherChunk {
		want = 2
	}
	if len(held) != want || len(profiles) != 1 || profiles[0].IDs != b.Player {
		return errors.New("hxdb: paired checkpoint requires both chest halves and one authenticated profile")
	}
	columns := map[mcdb.ChunkPos]*chunk.Column{}
	for _, next := range held {
		if next.Dimension != b.Dimension || next.Pos != b.Chunk && next.Pos != otherChunk || next.Column.KeepBlockEntities {
			return errors.New("hxdb: invalid paired checkpoint column")
		}
		columns[next.Pos] = next.Column
	}
	prior, known, err := db.w.LoadPlayer(hx.PlayerIDs(b.Player))
	if err != nil {
		return err
	}
	if !known {
		return errors.New("hxdb: paired checkpoint requires a stored before profile")
	}
	if err := checkCheckpointSlot(prior, "Inventory", b.InventorySlot, b.InventoryBefore); err != nil {
		return err
	}
	if err := checkCheckpointSlot(profiles[0].Data, "Inventory", b.InventorySlot, b.InventoryAfter); err != nil {
		return err
	}
	if err := checkUntouchedCheckpointSlots(prior, profiles[0].Data, "Inventory", 36, int(b.InventorySlot)); err != nil {
		return err
	}
	before, after, first, err := db.checkpointPairedHalf(b.Dimension, b.Block, other, b.SourceLead, columns[b.Chunk])
	if err != nil {
		return err
	}
	if err := checkCheckpointSlot(before, nbtkey.Items, b.SourceSlot, b.SourceBefore); err != nil {
		return err
	}
	if err := checkCheckpointSlot(after, nbtkey.Items, b.SourceSlot, b.SourceAfter); err != nil {
		return err
	}
	if err := checkUntouchedCheckpointSlots(before, after, nbtkey.Items, 27, int(b.SourceSlot)); err != nil {
		return err
	}
	before, after, second, err := db.checkpointPairedHalf(b.Dimension, other, b.Block, !b.SourceLead, columns[otherChunk])
	if err != nil {
		return err
	}
	if first != second {
		return errors.New("hxdb: paired checkpoint chest halves do not have the same terrain state")
	}
	return checkUntouchedCheckpointSlots(before, after, nbtkey.Items, 27, -1)
}

func (db *DB) checkpointPairedHalf(dim mcdb.Dimension, at, partner [3]int32, lead bool, post *chunk.Column) (map[string]any, map[string]any, uint32, error) {
	invalid := errors.New("hxdb: paired checkpoint requires an exact reciprocal stationary chest half")
	key := mcdb.ChunkPos{at[0] >> 4, at[2] >> 4}
	x, y, z := uint8(at[0]&15), int16(at[1]), uint8(at[2]&15)
	pos := cube.Pos{int(at[0]), int(at[1]), int(at[2])}
	s := db.getScratch()
	defer db.putScratch(s)
	terrain, err := db.loadTerrain(s, hx.Dimension(dim), hx.ChunkPos(key))
	if err != nil {
		return nil, nil, 0, err
	}
	block := terrain.Chunk.Block(x, y, z, 0)
	name, _, valid := db.conf.Blocks.RuntimeIDToState(block)
	if !valid || name != "minecraft:chest" || block != post.Chunk.Block(x, y, z, 0) {
		return nil, nil, 0, invalid
	}
	objects, err := db.objects(s, hx.Dimension(dim), hx.ChunkPos(key))
	if err != nil {
		return nil, nil, 0, err
	}
	count := 0
	if objects != nil {
		for _, sh := range objects.BlockEntities {
			p, err := shellPos(sh)
			if err != nil {
				return nil, nil, 0, err
			}
			if p == pos {
				count++
			}
		}
	}
	if count != 1 {
		return nil, nil, 0, invalid
	}
	before, err := db.loadStoredBlockEntity(key, dim, pos)
	if err != nil {
		return nil, nil, 0, err
	}
	var after map[string]any
	for _, be := range post.BlockEntities {
		if be.Pos != pos {
			continue
		}
		if after != nil || be.Raw != nil || be.Data == nil {
			return nil, nil, 0, invalid
		}
		after = be.Data
	}
	var role uint8
	if lead {
		role = 1
	}
	for _, m := range []map[string]any{before, after} {
		if m[nbtkey.ID] != "Chest" || m[nbtkey.X] != at[0] || m[nbtkey.Y] != at[1] || m[nbtkey.Z] != at[2] ||
			m[nbtkey.PairX] != partner[0] || m[nbtkey.PairZ] != partner[2] || m[nbtkey.PairLead] != role ||
			m[nbtkey.ForceUnpair] != nil || m["LootTable"] != nil || m[hx.LightMarker] != nil {
			return nil, nil, 0, invalid
		}
	}
	a, b := maps.Clone(before), maps.Clone(after)
	delete(a, nbtkey.Items)
	delete(b, nbtkey.Items)
	err = equalPairedChestValue(a, b)
	return before, after, block, err
}

func checkUntouchedCheckpointSlots(before, after map[string]any, key string, max, skip int) error {
	var rows [2][36][]byte
	for i, m := range []map[string]any{before, after} {
		items, ok := m[key].([]any)
		if !ok {
			return errors.New("hxdb: invalid paired checkpoint slot list")
		}
		var seen [36]bool
		for _, x := range items {
			row, ok := x.(map[string]any)
			slot, located := row[nbtkey.Slot].(uint8)
			if !ok || !located || int(slot) >= max || seen[slot] {
				return errors.New("hxdb: invalid or duplicate paired checkpoint slot")
			}
			seen[slot] = true
			if int(slot) == skip {
				continue
			}
			count, hasCount := row[nbtkey.Count].(uint8)
			name, hasName := row[nbtkey.Name].(string)
			if !hasCount || !hasName || (count == 0) != (name == "") {
				return errors.New("hxdb: invalid paired checkpoint stack")
			}
			if count == 0 {
				continue
			}
			data, err := nbt.MarshalEncoding(row, nbt.LittleEndian)
			if err != nil {
				return err
			}
			rows[i][slot] = data
		}
	}
	for slot := range max {
		if !bytes.Equal(rows[0][slot], rows[1][slot]) {
			return errors.New("hxdb: paired checkpoint changes an unrelated slot")
		}
	}
	return nil
}

func equalPairedChestValue(before, after map[string]any) error {
	a, err := nbt.MarshalEncoding(before, nbt.LittleEndian)
	if err != nil {
		return err
	}
	b, err := nbt.MarshalEncoding(after, nbt.LittleEndian)
	if err != nil {
		return err
	}
	if !bytes.Equal(a, b) {
		return errors.New("hxdb: paired checkpoint changes the chest identity")
	}
	return nil
}
