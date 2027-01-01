package config

import (
	"errors"
	"fmt"
	"mhetzi/btrfsBackup/sysd"
	"os"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

var VolumeNotFoundErr = errors.New("Volume not found")
var TargetNotFoundErr = errors.New("Target not found")

type ReceiveConfig struct {
	ExclusiveTargets bool    `yaml:"exclusive_targets"`
	LockPath         *string `yaml:"lock_path,omitempty"`
}

type RetainString string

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
	/* or multiple targets */
	TargetNames []string `yaml:"target_names"`
	/* btrfs send argument */
	CompressStream     bool              `yaml:"compress_stream"`
	CacheSizeDiff      bool              `yaml:"cache_size_diff"`
	RetainSnaps        RetainString      `yaml:"retain_snaps"`
	RetainSnapsMin     RetainString      `yaml:"retain_snaps_min"`
	RetainTarget       RetainString      `yaml:"retain_target"`
	RetainTargetMin    RetainString      `yaml:"retain_target_min"`
	LastPushedSnapshot map[string]string `yaml:"last_transfered_snap"`
}

func (v *Volume) GetPrefix() string {
	base := path.Base(v.SubvolPath)
	return base
}

func (v *Volume) GetLastPushedSnapshot(t TargetConfig) string {
	data, ok := v.LastPushedSnapshot[t.Name]
	if !ok {
		return ""
	}
	return data
}

func (v *Volume) Is(volumeName string) bool {
	return strings.Contains(v.SubvolPath, volumeName)
}

func (v *Volume) GetVolumeConfig() VolumeConfig {
	return VolumeConfig{
		CompressStream:   v.CompressStream,
		CacheSizeDiff:    v.CacheSizeDiff,
		ExclusiveTargets: false,
		RetainTarget:     v.RetainTarget,
		RetainTargetMin:  v.RetainTargetMin,
		Prefix:           v.GetPrefix(),
		VolumePath:       v.SubvolPath,
	}
}

// VolumeConfig holds volume-specific configuration needed for transfers
type VolumeConfig struct {
	CompressStream   bool
	CacheSizeDiff    bool
	ExclusiveTargets bool
	RetainTarget     RetainString
	RetainTargetMin  RetainString
	Prefix           string
	VolumePath       string
}

type Config struct {
	configPath string `yaml:"-"`
	/* When in background mode, an unprivileged instance can view progress of this instance */
	ProgressReportSock string `yaml:"progress_report_sock"`
	/* when Volume has undefined while loading config use global */
	RetainSnaps     RetainString `yaml:"retain_snaps"`
	RetainSnapsMin  RetainString `yaml:"retain_snaps_min"`
	RetainTarget    RetainString `yaml:"retain_target"`
	RetainTargetMin RetainString `yaml:"retain_target_min"`
	CompressStream  bool         `yaml:"compress_stream"`
	CacheSizeDiff   bool         `yaml:"cache_size_diff"`

	Targets               []TargetConfig           `yaml:"targets"`
	Volumes               []Volume                 `yaml:"volumes"`
	Receiver              *ReceiveConfig           `yaml:"receiver,omitempty"`
	SystemdUnits          []sysd.SystemdUnitConfig `yaml:"systemd_units,omitempty"`
	SaveReportPath        string                   `yaml:"save_report_path,omitempty"`
	FinishBackupOnSigterm bool                     `yaml:"finish_backup_on_sigterm,omitempty"`
}

func (c *Config) FindVolumeForPath(absPath string) (*Volume, error) {
	for _, v := range c.Volumes {
		if strings.Contains(absPath, v.SubvolPath) {
			return &v, nil
		}
	}
	return nil, fmt.Errorf("config.FindVolumeForPath(%s) failed: %w", absPath, VolumeNotFoundErr)
}

func (c *Config) GetVolumeFromName(name string) (*Volume, error) {
	for i, v := range c.Volumes {
		if strings.Contains(v.SubvolPath, name) {
			return &c.Volumes[i], nil
		}
	}
	return nil, fmt.Errorf("config.GetVolumeFromName(%s) failed: %w", name, VolumeNotFoundErr)
}

func (c *Config) GetTarget(name string) (target *TargetConfig, err error) {
	target = nil
	err = TargetNotFoundErr

	for _, t := range c.Targets {
		if t.Name == name {
			target = &t
			err = nil
			break
		}
	}
	return
}

func (c *Config) GetTargets(names []string) (targets []TargetConfig, found bool) {
	found = false
	targets = make([]TargetConfig, 0, 2)

	for _, target := range c.Targets {
		if !slices.Contains(names, target.Name) {
			continue
		}
		targets = append(targets, target)
		found = true
	}
	return
}

func (c *Config) GetRetainForVolume(vol Volume) (retainSnaps, retainSnapsMin RetainString) {
	if vol.RetainSnaps != "" {
		retainSnaps = vol.RetainSnaps
	} else {
		retainSnaps = c.RetainSnaps
	}
	if vol.RetainSnapsMin != "" {
		retainSnapsMin = vol.RetainSnapsMin
	} else {
		retainSnapsMin = c.RetainSnapsMin
	}
	return retainSnaps, retainSnapsMin
}

func (c *Config) GetRetainTargetForVolume(vol Volume, targetName string) (retainTarget, retainTargetMin RetainString) {
	target, _ := c.GetTarget(targetName)
	if target != nil && target.RetainTarget != "" {
		retainTarget = target.RetainTarget
	} else if vol.RetainTarget != "" {
		retainTarget = vol.RetainTarget
	} else {
		retainTarget = c.RetainTarget
	}

	if target != nil && target.RetainTargetMin != "" {
		retainTargetMin = target.RetainTargetMin
	} else if vol.RetainTargetMin != "" {
		retainTargetMin = vol.RetainTargetMin
	} else {
		retainTargetMin = c.RetainTargetMin
	}
	return retainTarget, retainTargetMin
}

func (c *Config) ExclusiveTargets() bool {
	return c != nil && c.Receiver != nil && c.Receiver.ExclusiveTargets
}

func (c *Config) SaveConfig() (err error) {
	os.Rename(c.configPath, c.configPath+".bak")
	file, err := os.OpenFile(c.configPath, os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		// os.Rename(c.configPath+".bak", c.configPath)
		return fmt.Errorf("Opening config file %s failed!: %w", c.configPath, err)
	}
	defer file.Close()

	dumper, err := yaml.NewDumper(file, yaml.WithV4Defaults(), yaml.WithKnownFields(), yaml.WithSingleDocument())
	if err != nil {
		// os.Rename(c.configPath+".bak", c.configPath)
		return fmt.Errorf("Creating yaml dumper for config file %s failed!: %w", c.configPath, err)
	}
	defer dumper.Close()

	err = dumper.Dump(c)
	if err != nil {
		//os.Rename(c.configPath+".bak", c.configPath)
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

	loader, err := yaml.NewLoader(file, yaml.WithV4Defaults(), yaml.WithKnownFields(), yaml.WithSingleDocument())
	if err != nil {
		return nil, fmt.Errorf("create yaml loader for config %q: %w", filename, err)
	}
	err = loader.Load(&raw)
	if err != nil {
		return nil, fmt.Errorf("load config %q: %w", filename, err)
	}

	config := Config{
		ProgressReportSock:    raw.ProgressReportSock,
		RetainSnaps:           raw.RetainSnaps,
		RetainSnapsMin:        raw.RetainSnapsMin,
		RetainTarget:          raw.RetainTarget,
		RetainTargetMin:       raw.RetainTargetMin,
		CompressStream:        raw.CompressStream,
		CacheSizeDiff:         raw.CacheSizeDiff,
		Targets:               raw.Targets,
		Volumes:               make([]Volume, len(raw.Volumes)),
		Receiver:              raw.Receiver,
		configPath:            filename,
		SystemdUnits:          raw.SystemdUnits,
		SaveReportPath:        raw.SaveReportPath,
		FinishBackupOnSigterm: raw.FinishBackupOnSigterm,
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
			// stdio.ErrPrintf("Parsed Targetname: %s\n", *volume.TargetName)
			config.Volumes[index].TargetNames = []string{*volume.TargetName}
		} else if volume.TargetNames != nil {
			// stdio.ErrPrintf("Parsed Targetnames: %s\n", *volume.TargetNames)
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
	ProgressReportSock    string                   `yaml:"progress_report_sock"`
	RetainSnaps           RetainString             `yaml:"retain_snaps"`
	RetainSnapsMin        RetainString             `yaml:"retain_snaps_min"`
	RetainTarget          RetainString             `yaml:"retain_target"`
	RetainTargetMin       RetainString             `yaml:"retain_target_min"`
	CompressStream        bool                     `yaml:"compress_stream"`
	CacheSizeDiff         bool                     `yaml:"cache_size_diff"`
	Targets               []TargetConfig           `yaml:"targets"`
	Volumes               []rawVolume              `yaml:"volumes"`
	Receiver              *ReceiveConfig           `yaml:"receiver,omitempty"`
	SystemdUnits          []sysd.SystemdUnitConfig `yaml:"systemd_units,omitempty"`
	SaveReportPath        string                   `yaml:"save_report_path,omitempty"`
	FinishBackupOnSigterm bool                     `yaml:"finish_backup_on_sigterm,omitempty"`
}

type rawVolume struct {
	SubvolPath         string            `yaml:"subvol_path"`
	SnapshotDir        string            `yaml:"snapshot_dir"`
	TargetName         *string           `yaml:"target_name"`
	TargetNames        *[]string         `yaml:"target_names"`
	CompressStream     *bool             `yaml:"compress_stream"`
	CacheSizeDiff      *bool             `yaml:"cache_size_diff"`
	RetainSnaps        RetainString      `yaml:"retain_snaps"`
	RetainSnapsMin     RetainString      `yaml:"retain_snaps_min"`
	RetainTarget       RetainString      `yaml:"retain_target"`
	RetainTargetMin    RetainString      `yaml:"retain_target_min"`
	LastPushedSnapshot map[string]string `yaml:"last_transfered_snap,omitempty"`
}
