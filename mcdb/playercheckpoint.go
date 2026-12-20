package mcdb

import "github.com/helix-bedrock/world/chunk"

type LinkedColumn struct {
	Dimension Dimension
	Pos       ChunkPos
	Column    *chunk.Column
}

type PlayerCheckpointStore interface {
	StorePlayerCheckpoint(id [16]byte, columns []LinkedColumn, players []LinkedPlayer) (PlayerPairResult, error)
	PlayerCheckpointReceipt(id [16]byte) (bool, error)
}
