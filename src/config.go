package main

import (
	"fmt"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/sysd"
	"os"

	"gopkg.in/yaml.v3"
)

type ReceiveConfig struct {
	ExclusiveTargets bool    `yaml:"exclusive_targets"`
	LockPath         *string `yaml:"lock_path,omitempty"`
}

/*
Snapshots and Target Snapshots are named
*/
type Volume struct {
	/* /path/to/subvolume */
	SubvolPath string `yaml:"subvol_path"`
	/*
			/path/to/subvolume/.snapshots/2006-01-02T15:04:05-070000
		or
			/path/to/mount/snapshots/2006-01-02T15:04:05-070000
			if the whole toplevel btrfs disk is mounted at /path/to/mount
	*/
	SnapshotDir string `yaml:"snapshot_dir"`
	/* needs to have matching entry in Target
	 |- This is a shortcut for only one Target
	\/
	TargetName string `yaml:"target_name"`
	/* or multiple targets */
	TargetNames []string `yaml:"target_names"`
	/* btrfs send argument */
	CompressStream     bool               `yaml:"compress_stream"`
	CacheSizeDiff      bool               `yaml:"cache_size_diff"`
	RetainSnaps        btrfs.RetainString `yaml:"retain_snaps"`
	RetainSnapsMin     btrfs.RetainString `yaml:"retain_snaps_min"`
	RetainTarget       btrfs.RetainString `yaml:"retain_target"`
	RetainTargetMin    btrfs.RetainString `yaml:"retain_target_min"`
	LastPushedSnapshot map[string]string  `yaml:"last_transfered_snap"`
}

type Config struct {
	configPath string `yaml:"-"`
	/* When in background mode, an unprivileged instance can view progress of this instance */
	ProgressReportSock string `yaml:"progress_report_sock"`
	/* when Volume has undefined while loading config use global */
	RetainSnaps     btrfs.RetainString `yaml:"retain_snaps"`
	RetainSnapsMin  btrfs.RetainString `yaml:"retain_snaps_min"`
	RetainTarget    btrfs.RetainString `yaml:"retain_target"`
	RetainTargetMin btrfs.RetainString `yaml:"retain_target_min"`
	CompressStream  bool               `yaml:"compress_stream"`
	CacheSizeDiff   bool               `yaml:"cache_size_diff"`

	Targets      []btrfs.TargetConfig     `yaml:"targets"`
	Volumes      []Volume                 `yaml:"volumes"`
	Receiver     *ReceiveConfig           `yaml:"receiver,omitempty"`
	SystemdUnits []sysd.SystemdUnitConfig `yaml:"systemd_units,omitempty"`
}

func (c *Config) exclusiveTargets() bool {
	return c != nil && c.Receiver != nil && c.Receiver.ExclusiveTargets
}

func (c *Config) SaveConfig() (err error) {
	os.Rename(c.configPath, c.configPath+".bak")
	file, err := os.OpenFile(c.configPath, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Rename(c.configPath+".bak", c.configPath)
		return fmt.Errorf("Opening config file %s failed!: %w", c.configPath, err)
	}
	defer file.Close()
	enc := yaml.NewEncoder(file)
	defer enc.Close()
	err = enc.Encode(c)
	if err != nil {
		os.Rename(c.configPath+".bak", c.configPath)
		return fmt.Errorf("Encoding config file %s failed!: %w", c.configPath, err)
	}
	return nil
}

// LoadConfig loads a YAML configuration and applies global defaults to volumes
// where the corresponding volume setting was omitted.
func LoadConfig(filename string) (*Config, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, fmt.Errorf("open config %q: %w", filename, err)
	}
	defer file.Close()

	var raw rawConfig
	if err := yaml.NewDecoder(file).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode config %q: %w", filename, err)
	}

	config := Config{
		ProgressReportSock: raw.ProgressReportSock,
		RetainSnaps:        raw.RetainSnaps,
		RetainSnapsMin:     raw.RetainSnapsMin,
		RetainTarget:       raw.RetainTarget,
		RetainTargetMin:    raw.RetainTargetMin,
		CompressStream:     raw.CompressStream,
		CacheSizeDiff:      raw.CacheSizeDiff,
		Targets:            raw.Targets,
		Volumes:            make([]Volume, len(raw.Volumes)),
		Receiver:           raw.Receiver,
		configPath:         filename,
	}
	for index, volume := range raw.Volumes {
		config.Volumes[index] = Volume{
			SubvolPath:         volume.SubvolPath,
			SnapshotDir:        volume.SnapshotDir,
			CompressStream:     config.CompressStream,
			CacheSizeDiff:      config.CacheSizeDiff,
			RetainSnaps:        config.RetainSnaps,
			RetainSnapsMin:     config.RetainSnapsMin,
			RetainTarget:       config.RetainTarget,
			RetainTargetMin:    config.RetainTargetMin,
			LastPushedSnapshot: make(map[string]string, 1),
		}
		if volume.TargetName != nil {
			fmt.Fprintf(stderr, "Parsed Targetname: %s\n", *volume.TargetName)
			config.Volumes[index].TargetNames = []string{*volume.TargetName}
		} else if volume.TargetNames != nil {
			fmt.Fprintf(stderr, "Parsed Targetnames: %s\n", *volume.TargetNames)
			config.Volumes[index].TargetNames = *volume.TargetNames
		}
		if volume.CompressStream != nil {
			config.Volumes[index].CompressStream = *volume.CompressStream
		}
		if volume.CacheSizeDiff != nil {
			config.Volumes[index].CacheSizeDiff = *volume.CacheSizeDiff
		}
		if volume.RetainSnaps != "" {
			config.Volumes[index].RetainSnaps = volume.RetainSnaps
		}
		if volume.RetainSnapsMin != "" {
			config.Volumes[index].RetainSnapsMin = volume.RetainSnapsMin
		}
		if volume.RetainTarget != "" {
			config.Volumes[index].RetainTarget = volume.RetainTarget
		}
		if volume.RetainTargetMin != "" {
			config.Volumes[index].RetainTargetMin = volume.RetainTargetMin
		}
		if volume.LastPushedSnapshot != nil {
			config.Volumes[index].LastPushedSnapshot = volume.LastPushedSnapshot
		}
	}
	return &config, nil
}

type rawConfig struct {
	ProgressReportSock string               `yaml:"progress_report_sock"`
	RetainSnaps        btrfs.RetainString   `yaml:"retain_snaps"`
	RetainSnapsMin     btrfs.RetainString   `yaml:"retain_snaps_min"`
	RetainTarget       btrfs.RetainString   `yaml:"retain_target"`
	RetainTargetMin    btrfs.RetainString   `yaml:"retain_target_min"`
	CompressStream     bool                 `yaml:"compress_stream"`
	CacheSizeDiff      bool                 `yaml:"cache_size_diff"`
	Targets            []btrfs.TargetConfig `yaml:"targets"`
	Volumes            []rawVolume          `yaml:"volumes"`
	Receiver           *ReceiveConfig       `yaml:"receiver,omitempty"`
}

type rawVolume struct {
	SubvolPath         string             `yaml:"subvol_path"`
	SnapshotDir        string             `yaml:"snapshot_dir"`
	TargetName         *string            `yaml:"target_name"`
	TargetNames        *[]string          `yaml:"target_names"`
	CompressStream     *bool              `yaml:"compress_stream"`
	CacheSizeDiff      *bool              `yaml:"cache_size_diff"`
	RetainSnaps        btrfs.RetainString `yaml:"retain_snaps"`
	RetainSnapsMin     btrfs.RetainString `yaml:"retain_snaps_min"`
	RetainTarget       btrfs.RetainString `yaml:"retain_target"`
	RetainTargetMin    btrfs.RetainString `yaml:"retain_target_min"`
	LastPushedSnapshot map[string]string  `yaml:"last_transfered_snap,omitempty"`
}
