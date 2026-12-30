package btrfs

import (
	"mhetzi/btrfsBackup/config"
	"os"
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

type FileEntry struct {
	FullPath string
	Created  time.Time
	SnapTime time.Time
	Hash     string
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
	GetFileHistories(target_path, prefix, relativPath string, doHashFiles bool) ([]FileEntry, error)
	GetFile(abs_path string, copyFile *os.File) error
	GetDeleted(parent string, child string) ([]FileEntry, error)
	GetSnapshotsFiltered(prefix string) (entries []string, err error)
}

type TransferBenchmarker interface {
	BenchmarkTransfer(size uint64, blockSize int, payload []byte) (time.Duration, error)
}
