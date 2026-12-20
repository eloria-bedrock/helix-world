package hxdb

import (
	"bytes"
	"encoding/hex"
	"errors"
	"maps"

	"github.com/helix-bedrock/protocol/nbt"
	"github.com/helix-bedrock/world/hx"
	"github.com/helix-bedrock/world/mcdb"
	"github.com/helix-bedrock/world/nbtkey"
)

func (db *DB) StoreCertifiedPlayerPair(id [16]byte, players [2]mcdb.LinkedPlayer, sources [2]mcdb.CertifiedPairOffer) (mcdb.PlayerPairResult, error) {
	return db.storePlayerPair(id, players, &sources)
}

func (db *DB) checkCertifiedPlayerPair(players [2]mcdb.LinkedPlayer, sources [2]mcdb.CertifiedPairOffer) error {
	if !db.TradePersistenceHealthy() {
		return errors.New("hxdb: certified pair persistence unavailable")
	}
	s, err := db.w.Snapshot()
	if err != nil {
		return err
	}
	defer s.Release()
	for i, p := range players {
		from, to := sources[i], sources[1-i]
		if from.Slot >= 36 || len(from.Record) == 0 || len(from.Record) > maxBoundReceiptSize ||
			(from.BaselineRound != 0) == (from.ReceiptID != [16]byte{}) {
			return errors.New("hxdb: one exact certified slot source is required")
		}
		round := from.BaselineRound
		if round == 0 {
			round = s.Round()
		}
		old, found, err := s.LoadAuditedPlayer(hx.PlayerIDs(p.IDs), round)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("hxdb: certified pair profile revision is not eligible")
		}
		if from.BaselineRound == 0 {
			if err := checkCertifiedPairReceipt(s, p.IDs, old, from); err != nil {
				return err
			}
		} else if from.Receipt != nil {
			return errors.New("hxdb: ambiguous certified pair provenance")
		}
		if err := checkCertifiedPairRecord(old, from.Slot, from.Record); err != nil {
			return err
		}
		if err := checkCertifiedPairRecord(p.Data, from.Slot, to.Record); err != nil {
			return err
		}
		if err := checkUntouchedCheckpointSlots(old, p.Data, "Inventory", 36, int(from.Slot)); err != nil {
			return err
		}
		before, after := maps.Clone(plainCheckpointProfile(old)), maps.Clone(plainCheckpointProfile(p.Data))
		delete(before, "Inventory")
		delete(after, "Inventory")
		if held, ok := before["SelectedInventorySlot"].(int32); ok && held == int32(from.Slot) {
			if err := checkCertifiedPairHand(before, from.Record); err != nil {
				return err
			}
			if err := checkCertifiedPairHand(after, to.Record); err != nil {
				return err
			}
			delete(before, nbtkey.Mainhand)
			delete(after, nbtkey.Mainhand)
		}
		if err := equalPairedChestValue(before, after); err != nil {
			return errors.New("hxdb: certified pair changes unrelated profile data")
		}
	}
	return nil
}

func checkCertifiedPairReceipt(s *hx.Snapshot, ids mcdb.PlayerIDs, old map[string]any, source mcdb.CertifiedPairOffer) error {
	marker, _ := old[currentCheckpointTag].([]byte)
	if source.Receipt == nil || source.Receipt.Player != ids || source.Receipt.InventorySlot != source.Slot ||
		!bytes.Equal(marker, source.ReceiptID[:]) {
		return errors.New("hxdb: certified container receipt no longer current")
	}
	expected, err := recordCheckpointBinding(*source.Receipt)
	if err != nil {
		return err
	}
	got, err := s.Level(boundCheckpointPrefix+hex.EncodeToString(source.ReceiptID[:]), nil)
	if err != nil {
		return err
	}
	if !bytes.Equal(expected, got) {
		return errors.New("hxdb: certified container receipt does not match")
	}
	return checkCheckpointSlot(old, "Inventory", source.Slot, source.Receipt.InventoryAfter)
}

func checkCertifiedPairRecord(profile map[string]any, slot uint8, expected []byte) error {
	item, err := readCheckpointSlot(profile, "Inventory", slot)
	if err != nil {
		return err
	}
	rec, _, err := checkpointSlot(item)
	if err != nil {
		return err
	}
	got, err := nbt.MarshalEncoding(rec.Data, nbt.LittleEndian)
	if err != nil {
		return err
	}
	if rec.Empty != 0 || !bytes.Equal(got, expected) {
		return errors.New("hxdb: certified pair stack does not match the exact persisted slot")
	}
	return nil
}

func checkCertifiedPairHand(profile map[string]any, want []byte) error {
	items, ok := profile[nbtkey.Mainhand].([]any)
	if !ok || len(items) != 1 {
		return errors.New("hxdb: invalid selected slot equipment mirror")
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		return errors.New("hxdb: invalid selected item equipment mirror")
	}
	data, err := nbt.MarshalEncoding(item, nbt.LittleEndian)
	if err != nil {
		return err
	}
	if !bytes.Equal(data, want) {
		return errors.New("hxdb: selected slot equipment mirror does not match")
	}
	return nil
}
