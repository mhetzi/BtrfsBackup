package btrfs

import (
	"mhetzi/btrfsBackup/config"
	"time"
)

type CleanedSnapshots struct {
	GarbledSnapshots []string
	DeletedSnapshots []string
}

type TransferCallbacks struct {
	CurrentAction func(string)
	Progress      []SendProgressCallback
}

type SnapshotEntry struct {
	Path    string
	Created time.Time
}

type SnapshotTransfer struct {
	Snapshot   string
	Parent     string
	SkipLocked bool

	IncerementalSize uint64
}

// TransferBackend provides snapshot operations for a target transport.
type TransferBackend interface {
	GetSnapshots() ([]string, error)
	TransferSnapshot(snap SnapshotTransfer) error
	Clean(retain, retain_min config.RetainString, keep string) (CleanedSnapshots, error)
	EndSession() error
	GetVersion() (uint32, error)
}

type TransferBenchmarker interface {
	BenchmarkTransfer(size uint64, blockSize int, payload []byte) (time.Duration, error)
}
