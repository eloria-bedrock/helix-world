package mcdb

type ChestSourceRef struct {
	Dimension Dimension
	Chunk     ChunkPos
	Block     [3]int32
	Slot      uint8
}

type PairedChestSourceRef struct {
	Source     ChestSourceRef
	OtherBlock [3]int32
	SourceLead bool
}
