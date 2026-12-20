package hx

import (
	"errors"

	"github.com/helix-bedrock/world/chunk"
	"github.com/helix-bedrock/world/hx/store"
)

const (
	maxAuditedTerrain = 8 << 20
	maxAuditedObjects = 2 << 20
	maxAuditedSlot    = 256 << 10
)

var ErrOutsideAuditCutoff = errors.New("hx: record outside trusted audit cutoff")

type AuditedChunk struct {
	s      *Snapshot
	dim    Dimension
	pos    ChunkPos
	file   store.FileID
	cutoff uint64
}

func (s *Snapshot) AuditedChunk(dim Dimension, pos ChunkPos, cutoff uint64) (*AuditedChunk, error) {
	if cutoff == 0 || cutoff > s.Round() {
		return nil, ErrOutsideAuditCutoff
	}
	f, err := s.w.region(dim, pos)
	if err != nil {
		return nil, err
	}
	return &AuditedChunk{s: s, dim: dim, pos: pos, file: f, cutoff: cutoff}, nil
}

func (a *AuditedChunk) Terrain() (*chunk.Chunk, error) {
	k := chunkKey(a.pos, partTerrain)
	if err := a.check(k[:], KindTerrain, maxAuditedTerrain); err != nil {
		return nil, err
	}
	var terrain Terrain
	c, _, err := a.s.LoadChunk(a.dim, a.pos, nil, &terrain)
	return c, err
}

func (a *AuditedChunk) Objects() (*Objects, error) {
	k := chunkKey(a.pos, partObjects)
	if err := a.check(k[:], KindObjects, maxAuditedObjects); err != nil {
		return nil, err
	}
	raw, err := a.s.ObjectsRecord(a.dim, a.pos, nil)
	if err != nil {
		return nil, err
	}
	o := &Objects{}
	return o, DecodeObjects(raw, o)
}

func (a *AuditedChunk) ExpandBlockShell(s Shell) ([]byte, error) {
	if s.Size() <= 0 || s.Size() > maxAuditedSlot {
		return nil, ErrOutsideAuditCutoff
	}
	var err error
	s.EachCut(func(_, _ int, payload uint32) {
		if err == nil {
			key := payloadKey(a.pos, payload)
			err = a.check(key[:], KindPayload, maxAuditedSlot)
		}
	})
	if err != nil {
		return nil, err
	}
	return a.s.ExpandShell(a.dim, a.pos, s, nil)
}

func (a *AuditedChunk) ContainerSlot(at LocalPos, slot uint8) (item []byte, split bool, err error) {
	k := containerKey(a.pos, at, partSummary)
	key := slotKey(a.pos, at, slot)
	switch err := a.check(k[:], KindSummary, maxAuditedSlot); {
	case errors.Is(err, ErrNotFound):
		if _, err := a.s.sn.Stat(a.file, key[:]); !errors.Is(err, ErrNotFound) {
			return nil, false, ErrOutsideAuditCutoff
		}
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	raw, err := a.s.Summary(a.dim, a.pos, at, nil)
	if err != nil {
		return nil, true, err
	}
	numbers, err := SummarySlots(raw)
	if err != nil || len(numbers) > 27 {
		return nil, true, ErrOutsideAuditCutoff
	}
	var seen [27]bool
	for _, n := range numbers {
		if n >= uint8(len(seen)) || seen[n] {
			return nil, true, ErrOutsideAuditCutoff
		}
		seen[n] = true
	}
	if slot >= uint8(len(seen)) {
		return nil, true, ErrOutsideAuditCutoff
	}
	if !seen[slot] {
		if _, err := a.s.sn.Stat(a.file, key[:]); !errors.Is(err, ErrNotFound) {
			return nil, true, ErrOutsideAuditCutoff
		}
		return nil, true, nil
	}
	if err := a.check(key[:], KindSlot, maxAuditedSlot); err != nil {
		return nil, true, err
	}
	item, err = a.s.Slot(a.dim, a.pos, at, slot, nil)
	return item, true, err
}

func (a *AuditedChunk) check(key []byte, kind byte, limit int64) error {
	st, err := a.s.sn.Stat(a.file, key)
	if err != nil {
		return err
	}
	if st.Kind != kind || st.Round == 0 || st.Round > a.cutoff || st.Size <= 0 || st.Size > limit {
		return ErrOutsideAuditCutoff
	}
	return nil
}
