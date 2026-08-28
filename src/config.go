package main

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

type Target struct {
	Path string `yaml:"path"`
	/* true == ssh | false == another local disk but not the same btrfs volume */
	Remote     bool   `yaml:"remote"`
	Name       string `yaml:"name"`
	Username   string `yaml:"username"`
	Host       string `yaml:"host"`
	Port       uint16 `yaml:"port"`
	Key        string `yaml:"key"`
	Buffersize uint64 `yaml:"buffer_size"`
}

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

type retain_string string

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
	/* needs to have matching entry in Target */
	TargetName string `yaml:"target_name"`
	/* btrfs send argument */
	CompressStream  bool          `yaml:"compress_stream"`
	CacheSizeDiff   bool          `yaml:"cache_size_diff"`
	RetainSnaps     retain_string `yaml:"retain_snaps"`
	RetainSnapsMin  retain_string `yaml:"retain_snaps_min"`
	RetainTarget    retain_string `yaml:"retain_target"`
	RetainTargetMin retain_string `yaml:"retain_target_min"`
}

type Config struct {
	/* When in background mode, an unprivileged instance can view progress of this instance */
	ProgressReportSock string `yaml:"progress_report_sock"`
	/* when Volume has undefined while loading config use global */
	RetainSnaps     retain_string `yaml:"retain_snaps"`
	RetainSnapsMin  retain_string `yaml:"retain_snaps_min"`
	RetainTarget    retain_string `yaml:"retain_target"`
	RetainTargetMin retain_string `yaml:"retain_target_min"`
	CompressStream  bool          `yaml:"compress_stream"`
	CacheSizeDiff   bool          `yaml:"cache_size_diff"`

	Targets []Target `yaml:"targets"`
	Volumes []Volume `yaml:"volumes"`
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
	}
	for index, volume := range raw.Volumes {
		config.Volumes[index] = Volume{
			SubvolPath:      volume.SubvolPath,
			SnapshotDir:     volume.SnapshotDir,
			TargetName:      volume.TargetName,
			CompressStream:  config.CompressStream,
			CacheSizeDiff:   config.CacheSizeDiff,
			RetainSnaps:     config.RetainSnaps,
			RetainSnapsMin:  config.RetainSnapsMin,
			RetainTarget:    config.RetainTarget,
			RetainTargetMin: config.RetainTargetMin,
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
	}
	return &config, nil
}

type rawConfig struct {
	ProgressReportSock string        `yaml:"progress_report_sock"`
	RetainSnaps        retain_string `yaml:"retain_snaps"`
	RetainSnapsMin     retain_string `yaml:"retain_snaps_min"`
	RetainTarget       retain_string `yaml:"retain_target"`
	RetainTargetMin    retain_string `yaml:"retain_target_min"`
	CompressStream     bool          `yaml:"compress_stream"`
	CacheSizeDiff      bool          `yaml:"cache_size_diff"`
	Targets            []Target      `yaml:"targets"`
	Volumes            []rawVolume   `yaml:"volumes"`
}

type rawVolume struct {
	SubvolPath      string        `yaml:"subvol_path"`
	SnapshotDir     string        `yaml:"snapshot_dir"`
	TargetName      string        `yaml:"target_name"`
	CompressStream  *bool         `yaml:"compress_stream"`
	CacheSizeDiff   *bool         `yaml:"cache_size_diff"`
	RetainSnaps     retain_string `yaml:"retain_snaps"`
	RetainSnapsMin  retain_string `yaml:"retain_snaps_min"`
	RetainTarget    retain_string `yaml:"retain_target"`
	RetainTargetMin retain_string `yaml:"retain_target_min"`
}
