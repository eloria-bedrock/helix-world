package mcdb

type CertifiedPairOffer struct {
	BaselineRound uint64
	Slot          uint8
	Record        []byte
	ReceiptID     [16]byte
	Receipt       *PlayerCheckpointBinding
}
