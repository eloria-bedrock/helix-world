package mcdb

type CheckpointSlotItem struct {
	Empty bool
	Data  map[string]any
}

type PlayerCheckpointBinding struct {
	Player          PlayerIDs
	Dimension       Dimension
	Chunk           ChunkPos
	Block           [3]int32
	PairBlock       *[3]int32
	SourceLead      bool
	SourceSlot      uint8
	InventorySlot   uint8
	SourceBefore    CheckpointSlotItem
	SourceAfter     CheckpointSlotItem
	InventoryBefore CheckpointSlotItem
	InventoryAfter  CheckpointSlotItem
}

type BoundPlayerCheckpointStore interface {
	StorePlayerCheckpointWithReceipt(id [16]byte, columns []LinkedColumn, players []LinkedPlayer, binding PlayerCheckpointBinding) (PlayerPairResult, error)
	VerifyPlayerCheckpointReceipt(id [16]byte, binding PlayerCheckpointBinding) (bool, error)
	VerifyCurrentPlayerCheckpointReceipt(id [16]byte, binding PlayerCheckpointBinding) (bool, error)
	LoadCurrentPlayerCheckpointReceipt(ids PlayerIDs) (id [16]byte, binding PlayerCheckpointBinding, found bool, err error)
}
