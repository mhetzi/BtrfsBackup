package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type Mode string

const (
	ModeCounting Mode = "counting"
	ModeSnapshot Mode = "snapshot"
	ModeClean    Mode = "clean"
	ModeBackup   Mode = "backup"
	ModeAll      Mode = "all"
	ModeReceive  Mode = "receive"
)

type CLIOptions struct {
	Mode         Mode
	ConfigFile   string
	TargetName   string
	RestrictPath string
	HostSpawn    bool
	ForceCache   bool
	SendArgs     []string
}

func main() {
	options, err := parseCLIArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	switch options.Mode {
	case ModeCounting:
		changed := startCounting(options.HostSpawn, options.SendArgs)
		fmt.Printf("Changed bytes: %s\n", formatBytes(changed))
	case ModeSnapshot, ModeClean, ModeBackup, ModeAll:
		if err := runSnapshotMode(options); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case ModeReceive:
		if err := runReceiveMode(options); err != nil {
			fmt.Fprintln(os.Stderr, err)
			if errors.Is(err, errReceiveParentMissing) {
				os.Exit(receiveParentMissingExitCode)
			}
			if errors.Is(err, errReceiveSnapshotExists) {
				os.Exit(receiveSnapshotExistsExitCode)
			}
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unsupported mode %q\n", options.Mode)
		os.Exit(2)
	}
}

func parseCLIArgs(args []string) (CLIOptions, error) {
	options := CLIOptions{
		Mode:       ModeCounting,
		ConfigFile: "/etc/btrfsBackup/config.yaml",
		SendArgs:   make([]string, 0, len(args)),
	}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--host-spawn" {
			options.HostSpawn = true
			continue
		}
		switch arg {
		case "--force-cache":
			options.ForceCache = true
			continue
		case "--snapshot":
			options.Mode = ModeSnapshot
			continue
		case "--clean":
			options.Mode = ModeClean
			continue
		case "--both":
			options.Mode = ModeAll
			continue
		case "--all":
			options.Mode = ModeAll
			continue
		case "--backup":
			options.Mode = ModeBackup
			continue
		case "--receive":
			options.Mode = ModeReceive
			continue
		case "--target":
			if index+1 >= len(args) {
				return CLIOptions{}, errors.New("missing target name")
			}
			index++
			options.TargetName = args[index]
			continue
		case "--restrict":
			if index+1 >= len(args) {
				return CLIOptions{}, errors.New("missing restrict path")
			}
			index++
			options.RestrictPath = args[index]
			continue
		case "--config":
			if index+1 >= len(args) {
				return CLIOptions{}, errors.New("usage: btrfsBackup [--config file] [--snapshot|--backup|--clean|--all]")
			}
			index++
			options.ConfigFile = args[index]
			continue
		}
		options.SendArgs = append(options.SendArgs, arg)
	}
	if options.Mode == ModeReceive {
		if len(options.SendArgs) != 0 {
			return CLIOptions{}, errors.New("usage: btrfsBackup --receive [--host-spawn]")
		}
		return options, nil
	}
	if options.Mode != ModeCounting {
		if len(options.SendArgs) != 0 {
			return CLIOptions{}, errors.New("this mode does not accept btrfs send arguments")
		}
		return options, nil
	}
	if len(options.SendArgs) == 0 {
		return CLIOptions{}, errors.New("usage: btrfsBackup [--host-spawn] <send arguments>")
	}
	return options, nil
}

func runSnapshotMode(options CLIOptions) error {
	config, err := LoadConfig(options.ConfigFile)
	if err != nil {
		return err
	}
	for _, volume := range config.Volumes {
		switch options.Mode {
		case ModeSnapshot:
			_, snapshot, err := createSnapshot(volume)
			if err != nil {
				return err
			}
			if volume.CacheSizeDiff {
				if err := cacheSnapshotSizeDiff(volume, snapshot, options.HostSpawn, options.ForceCache); err != nil {
					return err
				}
			}
		case ModeBackup:
			if err := backupSnapshot(config, volume, options); err != nil {
				return err
			}
		case ModeClean:
			if err := cleanOldSnaps(volume); err != nil {
				return err
			}
		case ModeAll:
			_, snapshot, err := createSnapshot(volume)
			if err != nil {
				return err
			}
			if volume.CacheSizeDiff {
				if err := cacheSnapshotSizeDiff(volume, snapshot, options.HostSpawn, options.ForceCache); err != nil {
					return err
				}
			}
			if err := backupSnapshot(config, volume, options); err != nil {
				return err
			}
			if err := cleanOldSnaps(volume); err != nil {
				return err
			}
		}
	}
	return nil
}

func backupSnapshot(config *Config, volume Volume, options CLIOptions) error {
	snapshots, err := volumeSnapshots(volume)
	if err != nil {
		return err
	}
	if len(snapshots) == 0 {
		return fmt.Errorf("no snapshot found in %q", volume.SnapshotDir)
	} else {
		fmt.Printf("I have this snapshots: \n%v\n", snapshots)
	}

	targetName := volume.TargetName
	if options.TargetName != "" {
		targetName = options.TargetName
	}
	for _, target := range config.Targets {
		cached_snapshot_ls := new([]string)
		if target.Name == targetName {
			for idx, snapshot := range snapshots {
				exists, err := targetSnapshotExists(volume, target, filepath.Base(snapshot.path), cached_snapshot_ls)
				if err != nil {
					fmt.Printf("Asking Target for Snapshots failed %v (Skipping snapshot check)\n", err)
					// Do not return error here, continue to next snapshot
					continue
				}
				if exists {
					fmt.Printf("Target %s:%s allready has snapshot %s\n", target.Host, target.Path, snapshot.path)
					continue
				}
				fmt.Printf("Target has %v\n", *cached_snapshot_ls)
				fmt.Printf("Sending snapshot %s [created at %v]...\n", snapshot.path, snapshot.created)
				if err := sendSnapshot(volume, idx, snapshots, target); err != nil {
					if isExistingReceiveSnapshot(err) {
						fmt.Printf("ERROR: Target %s:%s allready has snapshot %s\n", target.Host, target.Path, snapshot.path)
						continue
					}
					fmt.Printf("Target %s:%s allready has snapshot %s\n", target.Host, target.Path, snapshot.path)
					return err
				}
				cached_snapshot_ls = new([]string)
			}
			return nil
		}
	}
	return fmt.Errorf("target %q not found", targetName)
}
