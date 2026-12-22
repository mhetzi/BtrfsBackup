package btrfs

import (
	"time"
)

/*
 retain_string
 1y 2m 4w 7d 2h
 how much based on year, months, weeks, days, hours
 this example should hold 1 yearly snapshot
                the last 2 montly snapshots
				the last 4 weekly snapshots
				the last 7 daily snaphots
			and the last 2 hourly snapshots
*/

type RetainString string
type CleanedSnapshots struct {
	GarbledSnapshots []string
	DeletedSnapshots []string
}

// MaxEnvelopeMetadataSize limits the serialized metadata portion of a transfer frame.
const MaxEnvelopeMetadataSize = 3 << 30
const MaxBenchmarkTransferSize = 2 << 30

type TargetType string

const (
	TARGET_LOCAL TargetType = "local"
	TARGET_SSH   TargetType = "ssh"
)

type TargetConfig struct {
	Path string `yaml:"path"`
	/* true == ssh | false == another local disk but not the same btrfs volume */
	Type       TargetType `yaml:"type"`
	Name       string     `yaml:"name"`
	Username   string     `yaml:"username"`
	Host       string     `yaml:"host"`
	Port       uint16     `yaml:"port"`
	Key        string     `yaml:"key"`
	Buffersize uint64     `yaml:"buffer_size"`

	RetainTarget    RetainString `yaml:"retain_target"`
	RetainTargetMin RetainString `yaml:"retain_target_min"`
}

type TransferCallbacks struct {
	CurrentAction func(string)
	Progress      []SendProgressCallback
}

type snapshotEntry struct {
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
	Clean(retain, retain_min string) (CleanedSnapshots, error)
	EndSession() error
	GetVersion() (uint32, error)
}

type TransferBenchmarker interface {
	BenchmarkTransfer(size uint64, blockSize int, payload []byte) (time.Duration, error)
}
