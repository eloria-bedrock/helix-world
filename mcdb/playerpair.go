package mcdb

type PlayerPairResult uint8

const (
	PlayerPairUnknown PlayerPairResult = iota
	PlayerPairRejected
	PlayerPairCommitted
)

type PlayerPairStore interface {
	StorePlayerPair(id [16]byte, players [2]LinkedPlayer) (PlayerPairResult, error)
	PlayerPairReceipt(id [16]byte) (bool, error)
}
