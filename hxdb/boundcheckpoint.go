package hxdb

import (
	"bytes"
	"encoding/hex"
	"errors"
	"maps"
	"strings"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/chunk"
	"github.com/helix-bedrock/world/cube"
	"github.com/helix-bedrock/world/dbkey"
	"github.com/helix-bedrock/world/hx"
	"github.com/helix-bedrock/world/mcdb"
	"github.com/helix-bedrock/world/nbtkey"
)

const (
	boundCheckpointPrefix = "helix:bound_player_checkpoint/v1/"
	currentCheckpointTag  = "helix:current_player_checkpoint/v1"
	maxBoundReceiptSize   = 256 << 10
)

type checkpointSlotRecord struct {
	Empty uint8
	Data  map[string]any
}

type checkpointBindingRecord struct {
	Version                   uint8
	MSA, SelfSigned           string
	Dimension                 int32
	Chunk, Block              []int32
	SourceSlot, InventorySlot uint8
	SourceBefore              checkpointSlotRecord
	SourceAfter               checkpointSlotRecord
	InventoryBefore           checkpointSlotRecord
	InventoryAfter            checkpointSlotRecord
}

func (db *DB) StorePlayerCheckpointWithReceipt(id [16]byte, columns []mcdb.LinkedColumn, players []mcdb.LinkedPlayer, binding mcdb.PlayerCheckpointBinding) (mcdb.PlayerPairResult, error) {
	if binding.PairBlock != nil {
		pair := *binding.PairBlock
		binding.PairBlock = &pair
	}
	record, err := recordCheckpointBinding(binding)
	if err != nil {
		return mcdb.PlayerPairRejected, err
	}
	return db.storePlayerCheckpoint(id, columns, players, &binding, record)
}

func recordCheckpointBinding(b mcdb.PlayerCheckpointBinding) ([]byte, error) {
	yr, ok := b.Dimension.Range()
	if !ok || !validPairID(b.Player.MsaID) || (b.Player.SelfSignedID != "" && !validPairID(b.Player.SelfSignedID)) ||
		b.SourceSlot >= 27 || b.InventorySlot >= 36 || b.Block[0]>>4 != b.Chunk[0] || b.Block[2]>>4 != b.Chunk[1] ||
		int(b.Block[1]) < yr[0] || int(b.Block[1]) > yr[1] {
		return nil, errors.New("hxdb: invalid bound player checkpoint identity or slot")
	}
	items := [4]mcdb.CheckpointSlotItem{b.SourceBefore, b.SourceAfter, b.InventoryBefore, b.InventoryAfter}
	var wire [4]checkpointSlotRecord
	var counts [4]int
	var itemIdentity []byte
	for i, it := range items {
		current, count, err := checkpointSlot(it)
		if err != nil {
			return nil, err
		}
		wire[i], counts[i] = current, count
		if count == 0 {
			continue
		}
		identity := maps.Clone(current.Data)
		delete(identity, nbtkey.Count)
		raw, err := nbt.MarshalEncoding(identity, nbt.LittleEndian)
		if err != nil {
			return nil, err
		}
		if itemIdentity != nil && !bytes.Equal(itemIdentity, raw) {
			return nil, errors.New("hxdb: bound player checkpoint changes item identity")
		}
		itemIdentity = raw
	}
	if counts[0] == counts[1] || counts[0]+counts[2] != counts[1]+counts[3] {
		return nil, errors.New("hxdb: bound player checkpoint is not a conserved single-slot transfer")
	}
	rec := checkpointBindingRecord{
		Version: 1, MSA: b.Player.MsaID, SelfSigned: b.Player.SelfSignedID, Dimension: int32(b.Dimension),
		Chunk: b.Chunk[:], Block: b.Block[:], SourceSlot: b.SourceSlot, InventorySlot: b.InventorySlot,
		SourceBefore: wire[0], SourceAfter: wire[1], InventoryBefore: wire[2], InventoryAfter: wire[3],
	}
	raw, err := nbt.MarshalEncoding(rec, nbt.LittleEndian)
	if err == nil && len(raw) > maxBoundReceiptSize {
		err = errors.New("hxdb: bound player checkpoint receipt exceeds its limit")
	}
	if err == nil && b.PairBlock != nil {
		return encodePairedCheckpoint(b, raw)
	}
	if err == nil && b.SourceLead {
		return nil, errors.New("hxdb: unpaired checkpoint has a lead flag")
	}
	return raw, err
}

func decodeCheckpointBinding(raw []byte) (mcdb.PlayerCheckpointBinding, error) {
	if len(raw) == 0 || len(raw) > maxBoundReceiptSize {
		return mcdb.PlayerCheckpointBinding{}, errors.New("hxdb: invalid bound player checkpoint receipt size")
	}
	head, err := nbt.DecodeWithout(raw, nbt.LittleEndian, func(name string) bool { return name != "Version" })
	if err != nil {
		return mcdb.PlayerCheckpointBinding{}, err
	}
	if head["Version"] == uint8(2) {
		return decodePairedCheckpoint(raw)
	}
	return decodeSingleCheckpointBinding(raw)
}

func decodeSingleCheckpointBinding(raw []byte) (mcdb.PlayerCheckpointBinding, error) {
	var b mcdb.PlayerCheckpointBinding
	var rec checkpointBindingRecord
	if len(raw) == 0 || len(raw) > maxBoundReceiptSize {
		return b, errors.New("hxdb: invalid bound player checkpoint receipt size")
	}
	if err := nbt.UnmarshalEncoding(raw, &rec, nbt.LittleEndian); err != nil {
		return b, err
	}
	if rec.Version != 1 || len(rec.Chunk) != 2 || len(rec.Block) != 3 {
		return b, errors.New("hxdb: invalid bound player checkpoint receipt format")
	}
	b.Player = mcdb.PlayerIDs{MsaID: rec.MSA, SelfSignedID: rec.SelfSigned}
	b.Dimension = mcdb.Dimension(rec.Dimension)
	copy(b.Chunk[:], rec.Chunk)
	copy(b.Block[:], rec.Block)
	b.SourceSlot, b.InventorySlot = rec.SourceSlot, rec.InventorySlot
	b.SourceBefore, b.SourceAfter = rec.SourceBefore.item(), rec.SourceAfter.item()
	b.InventoryBefore, b.InventoryAfter = rec.InventoryBefore.item(), rec.InventoryAfter.item()
	again, err := recordCheckpointBinding(b)
	if err != nil || !bytes.Equal(again, raw) {
		return mcdb.PlayerCheckpointBinding{}, errors.New("hxdb: noncanonical bound player checkpoint receipt")
	}
	return b, nil
}

func (s checkpointSlotRecord) item() mcdb.CheckpointSlotItem {
	return mcdb.CheckpointSlotItem{Empty: s.Empty == 1, Data: s.Data}
}

func checkpointSlot(s mcdb.CheckpointSlotItem) (checkpointSlotRecord, int, error) {
	if s.Empty {
		if len(s.Data) != 0 {
			return checkpointSlotRecord{}, 0, errors.New("hxdb: explicit empty checkpoint slot has item data")
		}
		return checkpointSlotRecord{Empty: 1, Data: map[string]any{}}, 0, nil
	}
	name, _ := s.Data[nbtkey.Name].(string)
	count, _ := s.Data[nbtkey.Count].(uint8)
	if name == "" || count == 0 {
		return checkpointSlotRecord{}, 0, errors.New("hxdb: unbound or invalid nonempty checkpoint item")
	}
	data := maps.Clone(s.Data)
	delete(data, nbtkey.Slot)
	return checkpointSlotRecord{Data: data}, int(count), nil
}

func readCheckpointSlot(data map[string]any, key string, slot uint8) (mcdb.CheckpointSlotItem, error) {
	var out mcdb.CheckpointSlotItem
	slots, ok := data[key].([]any)
	if !ok {
		return out, errors.New("hxdb: invalid saved checkpoint slot list")
	}
	found := false
	for _, entry := range slots {
		m, item := entry.(map[string]any)
		n, hasSlot := m[nbtkey.Slot].(uint8)
		if !item || !hasSlot {
			return out, errors.New("hxdb: invalid saved checkpoint slot")
		}
		if n != slot {
			continue
		}
		if found {
			return out, errors.New("hxdb: duplicate saved checkpoint slot")
		}
		found = true
		count, hasCount := m[nbtkey.Count].(uint8)
		name, hasName := m[nbtkey.Name].(string)
		if !hasCount || !hasName || (count == 0) != (name == "") {
			return out, errors.New("hxdb: invalid saved checkpoint stack")
		}
		if count == 0 {
			out = mcdb.CheckpointSlotItem{Empty: true}
		} else {
			out = mcdb.CheckpointSlotItem{Data: m}
		}
	}
	if !found {
		out = mcdb.CheckpointSlotItem{Empty: true}
	}
	return out, nil
}

func checkCheckpointSlot(data map[string]any, list string, slot uint8, want mcdb.CheckpointSlotItem) error {
	if data == nil {
		return errors.New("hxdb: missing bound checkpoint record")
	}
	got, err := readCheckpointSlot(data, list, slot)
	if err != nil {
		return err
	}
	x, _, err := checkpointSlot(got)
	if err != nil {
		return err
	}
	y, _, err := checkpointSlot(want)
	if err != nil {
		return err
	}
	before, err := nbt.MarshalEncoding(x, nbt.LittleEndian)
	if err != nil {
		return err
	}
	after, err := nbt.MarshalEncoding(y, nbt.LittleEndian)
	if err != nil {
		return err
	}
	if !bytes.Equal(before, after) {
		return errors.New("hxdb: bound player checkpoint slot does not match")
	}
	return nil
}

func checkCheckpointChest(data map[string]any, b mcdb.PlayerCheckpointBinding, item mcdb.CheckpointSlotItem) error {
	x, validX := data[nbtkey.X].(int32)
	y, validY := data[nbtkey.Y].(int32)
	z, validZ := data[nbtkey.Z].(int32)
	if !validX || !validY || !validZ || data[nbtkey.ID] != "Chest" || data[nbtkey.PairX] != nil || data[nbtkey.PairZ] != nil ||
		data["LootTable"] != nil || data[nbtkey.Items] == nil || [3]int32{x, y, z} != b.Block {
		return errors.New("hxdb: bound checkpoint source is not one stationary resolved chest")
	}
	return checkCheckpointSlot(data, nbtkey.Items, b.SourceSlot, item)
}

func (db *DB) checkBoundCheckpoint(held []mcdb.LinkedColumn, profiles []mcdb.LinkedPlayer, b mcdb.PlayerCheckpointBinding) error {
	if b.PairBlock != nil {
		return db.checkPairedBoundCheckpoint(held, profiles, b)
	}
	if len(held) != 1 || len(profiles) != 1 || held[0].Dimension != b.Dimension || held[0].Pos != b.Chunk || profiles[0].IDs != b.Player {
		return errors.New("hxdb: bound checkpoint requires exactly its chest column and authenticated profile")
	}
	data, found, err := db.w.LoadPlayer(hx.PlayerIDs(b.Player))
	if err != nil {
		return err
	}
	if !found {
		return errors.New("hxdb: bound checkpoint requires a stored before profile")
	}
	if err := checkCheckpointSlot(data, "Inventory", b.InventorySlot, b.InventoryBefore); err != nil {
		return err
	}
	if err := checkCheckpointSlot(profiles[0].Data, "Inventory", b.InventorySlot, b.InventoryAfter); err != nil {
		return err
	}
	block := cube.Pos{int(b.Block[0]), int(b.Block[1]), int(b.Block[2])}
	s := db.getScratch()
	defer db.putScratch(s)
	terrain, err := db.loadTerrain(s, hx.Dimension(b.Dimension), hx.ChunkPos(b.Chunk))
	if err != nil {
		return err
	}
	for _, col := range []*chunk.Column{terrain, held[0].Column} {
		raw := col.Chunk.Block(uint8(b.Block[0]&15), int16(b.Block[1]), uint8(b.Block[2]&15), 0)
		name, _, valid := db.conf.Blocks.RuntimeIDToState(raw)
		if !valid || name != "minecraft:chest" {
			return errors.New("hxdb: bound checkpoint source block is not a vanilla chest")
		}
	}
	before, err := db.loadStoredBlockEntity(b.Chunk, b.Dimension, block)
	if err != nil {
		return err
	}
	if err := checkCheckpointChest(before, b, b.SourceBefore); err != nil {
		return err
	}
	c := held[0].Column
	if c.KeepBlockEntities {
		return errors.New("hxdb: bound checkpoint missing explicit chest snapshot")
	}
	var after map[string]any
	found = false
	for _, next := range c.BlockEntities {
		if next.Pos != block {
			continue
		}
		if found || next.Raw != nil {
			return errors.New("hxdb: ambiguous or opaque bound checkpoint chest snapshot")
		}
		found, after = true, next.Data
	}
	return checkCheckpointChest(after, b, b.SourceAfter)
}

func plainCheckpointProfile(data map[string]any) map[string]any {
	if _, marked := data[currentCheckpointTag]; !marked {
		return data
	}
	out := maps.Clone(data)
	delete(out, currentCheckpointTag)
	return out
}

func markedCheckpointProfile(data map[string]any, id [16]byte) map[string]any {
	out := maps.Clone(data)
	out[currentCheckpointTag] = id[:]
	return out
}

func (db *DB) VerifyPlayerCheckpointReceipt(id [16]byte, b mcdb.PlayerCheckpointBinding) (bool, error) {
	record, err := recordCheckpointBinding(b)
	if err != nil {
		return false, err
	}
	if id == ([16]byte{}) || db.conf.Store.NoSync {
		return false, errors.New("hxdb: durable bound checkpoint verification unavailable")
	}
	db.flushMu.Lock()
	defer db.flushMu.Unlock()
	got, err := db.w.Level(boundCheckpointPrefix+hex.EncodeToString(id[:]), nil)
	if errors.Is(err, hx.ErrNotFound) && !db.pairUncertain {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !bytes.Equal(got, record) {
		return false, errors.New("hxdb: bound player checkpoint receipt does not match")
	}
	return true, nil
}

func (db *DB) VerifyCurrentPlayerCheckpointReceipt(id [16]byte, b mcdb.PlayerCheckpointBinding) (bool, error) {
	want, err := recordCheckpointBinding(b)
	if err != nil {
		return false, err
	}
	current, stored, found, err := db.LoadCurrentPlayerCheckpointReceipt(b.Player)
	if err != nil || !found {
		return false, err
	}
	got, err := recordCheckpointBinding(stored)
	if err != nil {
		return false, err
	}
	if current != id || !bytes.Equal(got, want) {
		return false, errors.New("hxdb: current player checkpoint receipt does not match")
	}
	return true, nil
}

func (db *DB) LoadCurrentPlayerCheckpointReceipt(ids mcdb.PlayerIDs) ([16]byte, mcdb.PlayerCheckpointBinding, bool, error) {
	var id [16]byte
	var b mcdb.PlayerCheckpointBinding
	if db.conf.Store.NoSync || !validPairID(ids.MsaID) || (ids.SelfSignedID != "" && !validPairID(ids.SelfSignedID)) {
		return id, b, false, errors.New("hxdb: durable current checkpoint verification unavailable")
	}
	db.flushMu.Lock()
	defer db.flushMu.Unlock()
	if db.pairUncertain {
		return id, b, false, errors.New("hxdb: bound player checkpoint requires store recovery")
	}
	db.mu.Lock()
	for saving := range db.held.players {
		if strings.EqualFold(saving.MsaID, ids.MsaID) || strings.EqualFold(saving.SelfSignedID, ids.MsaID) || (ids.SelfSignedID != "" && (strings.EqualFold(saving.MsaID, ids.SelfSignedID) || strings.EqualFold(saving.SelfSignedID, ids.SelfSignedID))) {
			db.mu.Unlock()
			return id, b, false, nil
		}
	}
	snap, err := db.w.Snapshot()
	db.mu.Unlock()
	if err != nil {
		return id, b, false, err
	}
	defer snap.Release()
	data, found, err := snap.LoadPlayer(hx.PlayerIDs(ids))
	if err != nil || !found {
		return id, b, false, err
	}
	marker, present := data[currentCheckpointTag]
	if !present {
		return id, b, false, nil
	}
	key, ok := marker.([]byte)
	if !ok || len(key) != len(id) || bytes.Equal(key, id[:]) {
		return id, b, false, errors.New("hxdb: invalid saved player checkpoint marker")
	}
	copy(id[:], key)
	raw, err := snap.Level(boundCheckpointPrefix+hex.EncodeToString(id[:]), nil)
	if err != nil {
		return id, b, false, err
	}
	b, err = decodeCheckpointBinding(raw)
	if err != nil {
		return id, b, false, err
	}
	if b.Player != ids {
		return id, b, false, errors.New("hxdb: checkpoint marker is for another player identity")
	}
	lookup, err := snap.PlayerRecord(dbkey.PlayerPrefix+ids.MsaID, nil)
	if err != nil {
		return id, b, false, err
	}
	var own map[string]any
	if err := nbt.UnmarshalEncoding(lookup, &own, nbt.LittleEndian); err != nil {
		return id, b, false, err
	}
	if own["MsaId"] != ids.MsaID || (ids.SelfSignedID != "" && own["SelfSignedId"] != ids.SelfSignedID) {
		return id, b, false, errors.New("hxdb: inconsistent authenticated checkpoint lookup")
	}
	if ids.SelfSignedID != "" {
		self, err := snap.PlayerRecord(dbkey.PlayerPrefix+ids.SelfSignedID, nil)
		if err != nil || !bytes.Equal(lookup, self) {
			return id, b, false, errors.New("hxdb: inconsistent checkpoint alias")
		}
	}
	if err := checkCheckpointSlot(data, "Inventory", b.InventorySlot, b.InventoryAfter); err != nil {
		return id, b, false, err
	}
	return id, b, true, nil
}

var _ mcdb.BoundPlayerCheckpointStore = (*DB)(nil)

func (db *DB) boundCheckpointCommitted(id [16]byte, receipt []byte) bool {
	if receipt == nil {
		return true
	}
	stored, err := db.w.Level(boundCheckpointPrefix+hex.EncodeToString(id[:]), nil)
	return err == nil && bytes.Equal(stored, receipt)
}
