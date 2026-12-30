package config

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
)

type Mode string

const (
	ModeCounting      Mode = "counting"
	ModeSnapshot      Mode = "snapshot"
	ModeClean         Mode = "clean"
	ModeBackup        Mode = "backup"
	ModeAll           Mode = "all"
	ModeReceive       Mode = "receive"
	ModeBenchmark     Mode = "benchmark"
	ModeTuiTest       Mode = "tui-test"
	ModeAuthKey       Mode = "auth-key"
	ModeMonitor       Mode = "monitor"
	ModeFindFile      Mode = "findFile"
	ModeFindDeleted   Mode = "deletedFiles"
	ModeListSnapshots Mode = "lsSnaps"
)

type TuiMode uint8

const (
	TuiNone TuiMode = iota
	TuiSame
	TuiTest
	TuiRemote
)

type CLIOptions struct {
	Mode          Mode
	ConfigFile    string
	TargetName    string
	VolumeName    string
	SnapshotLabel string
	RestrictPath  string
	PublicKeyFile string
	HostSpawn     bool
	ForceCache    bool
	Help          bool
	SendArgs      []string
	SkipLocked    bool
	RunTUI        TuiMode
	FullBackup    bool
	FindFile      string
	DeletedIndex  int
	Exclude       []string
}

const cliUsage = `Usage:
  btrfsBackup [options] <btrfs send arguments>
  btrfsBackup [--config file] [--snapshot|--backup|--clean|--all]
  btrfsBackup --snapshot --label name [--config file]
  btrfsBackup --benchmark --target name [--config file]
  btrfsBackup --receive [--host-spawn] [--restrict path]
  btrfsBackup --monitor [--config file]
  btrfsBackup --generate-authorized-key --restrict path --public-key file
  btrfsBackup --tui-test

Options:
  --help, -h       Show this help
  --config file    Use the specified configuration file
  --snapshot       Create snapshots
  --label text     Append a filename-safe label to snapshots created by --snapshot or --all
  --backup         Send snapshots to configured targets
  --clean          Remove old snapshots
  --all, --both    Create snapshots, back them up, and clean old snapshots
  --skip-locked    Skip locked snapshots when --all or --clean is used [only local targets]
  --full		   Dont Skip to latest Snapshot pair when --all or --backup is used
  --receive        Receive a snapshot stream
  --monitor        Show progress from a configured background backup
  --benchmark      Benchmark SSH block sizes (up to 2 GiB per size)
  --target name    Select the target for backup or benchmark
  --volume name    Select the volume for --deleted
  --restrict path  Restrict the receive destination path
  --generate-authorized-key
                   Generate a forced-command authorized_keys line
  --public-key file
                   Public SSH key file (.pub) used by the generator
  --host-spawn     Run btrfs commands through host spawning
  --force-cache    Regenerate snapshot size caches
  --tui            Show the terminal UI
  --tui-test       Run the terminal UI test
  --find		   Find [FILE] in Snapshots and Backups
  --deleted index  Get Files that where deleted betwenn snapshot [index] and snapshot [index - 1]
  --ls-snaps       List Snapshots

  --exclude str    Exclude this from --find and --delete

When counting changes, remaining arguments are passed to ` + "`btrfs send`" + `.
PROTO_VERSION: %d
`

func ParseCLIArgs(args []string) (CLIOptions, error) {
	options := CLIOptions{
		Mode:       ModeCounting,
		ConfigFile: "/etc/btrfsBackup/config.yaml",
		SendArgs:   make([]string, 0, len(args)),
		RunTUI:     TuiNone,
		TargetName: "",
		VolumeName: "",
		Exclude:    make([]string, 0),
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
		case "--help", "-h":
			options.Help = true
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
		case "--all", "-a":
			options.Mode = ModeAll
			continue
		case "--backup", "-b":
			options.Mode = ModeBackup
			continue
		case "--receive":
			options.Mode = ModeReceive
			continue
		case "--benchmark":
			options.Mode = ModeBenchmark
			continue
		case "--monitor":
			options.Mode = ModeMonitor
			continue
		case "--generate-authorized-key":
			options.Mode = ModeAuthKey
			continue
		case "--public-key":
			if index+1 >= len(args) {
				return CLIOptions{}, errors.New("missing public key file")
			}
			index++
			options.PublicKeyFile = args[index]
			continue
		case "--target", "-t":
			if index+1 >= len(args) {
				return CLIOptions{}, errors.New("missing target name")
			}
			index++
			options.TargetName = args[index]
			continue
		case "--volume":
			if index+1 >= len(args) {
				return CLIOptions{}, errors.New("missing target name")
			}
			index++
			options.VolumeName = args[index]
			continue
		case "--label", "-l":
			if index+1 >= len(args) {
				return CLIOptions{}, errors.New("missing snapshot label")
			}
			index++
			if err := ValidateSnapshotLabel(args[index]); err != nil {
				return CLIOptions{}, err
			}
			options.SnapshotLabel = args[index]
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
				return CLIOptions{Help: true}, errors.New("usage: btrfsBackup [--config file] [--snapshot|--backup|--clean|--all]")
			}
			index++
			options.ConfigFile = args[index]
			continue
		case "--tui":
			options.RunTUI = TuiSame
			continue
		case "--tui-test":
			options.RunTUI = TuiTest
			options.Mode = ModeTuiTest
			continue
		case "--skip-locked":
			options.SkipLocked = true
			continue
		case "--full", "-f":
			options.FullBackup = true
			continue
		case "--find":
			if index+1 >= len(args) {
				return CLIOptions{Help: true}, errors.New("usage: btrfsBackup --find file")
			}
			index++
			options.FindFile = args[index]
			options.Mode = ModeFindFile
			continue
		case "--deleted":
			if index+1 >= len(args) {
				return CLIOptions{Help: true}, errors.New("usage: btrfsBackup --deleted index")
			}
			index++
			res, err := strconv.ParseInt(args[index], 10, 32)
			if err != nil {
				return CLIOptions{Help: true}, err
			}
			options.DeletedIndex = int(res)
			options.Mode = ModeFindDeleted
			continue
		case "--exclude":
			if index+1 >= len(args) {
				return CLIOptions{Help: true}, errors.New("usage: btrfsBackup --exclude something-to-exclude")
			}
			index++
			options.Exclude = append(options.Exclude, args[index])
			continue
		case "--list-snaps":
			options.Mode = ModeListSnapshots
			continue
		}
	}

	if options.Help {
		return options, nil
	}

	if options.Mode == ModeReceive {
		if len(options.SendArgs) != 0 {
			return CLIOptions{Help: true}, errors.New("usage: btrfsBackup --receive [--host-spawn]")
		}
		return options, nil
	}
	if options.Mode == ModeAuthKey {
		if options.RestrictPath == "" {
			return CLIOptions{Help: true}, errors.New("--generate-authorized-key requires --restrict path")
		}
		if options.PublicKeyFile == "" {
			return CLIOptions{Help: true}, errors.New("--generate-authorized-key requires --public-key file")
		}
		if len(options.SendArgs) != 0 {
			return CLIOptions{Help: true}, errors.New("--generate-authorized-key does not accept positional arguments")
		}
		return options, nil
	}
	if options.Mode == ModeMonitor {
		if len(options.SendArgs) != 0 {
			return CLIOptions{Help: true}, errors.New("--monitor does not accept positional arguments")
		}
		return options, nil
	}
	if options.Mode == ModeBenchmark && options.TargetName == "" {
		return CLIOptions{Help: true}, errors.New("--benchmark requires --target name")
	}
	if options.SnapshotLabel != "" && options.Mode != ModeSnapshot && options.Mode != ModeAll {
		return CLIOptions{Help: true}, errors.New("--label requires --snapshot or --all")
	}
	if options.Mode != ModeCounting {
		if len(options.SendArgs) != 0 {
			return CLIOptions{Help: true}, errors.New("this mode does not accept btrfs send arguments")
		}
		return options, nil
	}
	if len(options.SendArgs) == 0 {
		return CLIOptions{Help: true}, errors.New("usage: btrfsBackup [--host-spawn] <send arguments>")
	}
	return options, nil
}

func PrintUsage(w io.Writer, protover uint8) error {
	_, err := fmt.Fprintf(w, cliUsage, protover)
	return err
}

func ValidateSnapshotLabel(label string) error {
	if label == "" {
		return fmt.Errorf("snapshot label must not be empty")
	}
	if label == "." || label == ".." || strings.HasPrefix(label, ".") || strings.HasSuffix(label, ".") ||
		strings.IndexFunc(label, func(character rune) bool {
			return !unicode.IsLetter(character) &&
				!unicode.IsDigit(character) &&
				character != '.' &&
				character != '-' &&
				character != '_'
		}) >= 0 {
		return fmt.Errorf("invalid snapshot label %q: use letters, digits, dots, hyphens, and underscores", label)
	}
	return nil
}

func YesNoFromBool(b bool) string {
	if b {
		return "Yes"
	}
	return "No"
}

func BoolFromYesNo(str string) (answer, valid bool) {
	valid = false
	answer = false

	if strings.Contains(str, "Yes") {
		valid = true
		answer = true
	} else if strings.Contains(str, "No") {
		valid = true
		answer = false
	}
	return
}

func SimpleBoolFromYesNo(str string) (answer bool) {
	answer, _ = BoolFromYesNo(str)
	return
}
