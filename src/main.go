package main

import (
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"io"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/anzeiger"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/config"
	filehistory "mhetzi/btrfsBackup/fileHistory"
	"mhetzi/btrfsBackup/report"
	"mhetzi/btrfsBackup/sysd"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"
)

type Mode string

const (
	ModeCounting  Mode = "counting"
	ModeSnapshot  Mode = "snapshot"
	ModeClean     Mode = "clean"
	ModeBackup    Mode = "backup"
	ModeAll       Mode = "all"
	ModeReceive   Mode = "receive"
	ModeBenchmark Mode = "benchmark"
	ModeTuiTest   Mode = "tui-test"
	ModeAuthKey   Mode = "auth-key"
	ModeMonitor   Mode = "monitor"
	ModeFindFile  Mode = "findFile"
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
	SnapshotLabel string
	RestrictPath  string
	PublicKeyFile string
	HostSpawn     bool
	ForceCache    bool
	Help          bool
	SendArgs      []string
	SkipLocked    bool
	runTUI        TuiMode
	FullBackup    bool
	FindFile      string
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

When counting changes, remaining arguments are passed to ` + "`btrfs send`" + `.
PROTO_VERSION: %d
`

var tuiAppState *anzeiger.TuiAppState = nil
var unixState *anzeiger.UnixServer = nil
var end_report *report.Report = nil

func updateSnapshotName(name string) bool {
	updated := false
	if tuiAppState != nil {
		tuiAppState.TuiSetSnapshotName(name)
		updated = true
	}
	if unixState != nil {
		unixState.TuiSetSnapshotName(name)
		updated = true
	}
	return updated
}

func main() {
	os.Exit(runMain())
}

func runMain() int {
	stdout := stdio.GetStdout()
	stderr := stdio.GetStderr()
	options, err := parseCLIArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if options.Help {
		if err := printUsage(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if options.Mode == ModeAuthKey {
		line, err := generateAuthorizedKeyLine(options.RestrictPath, options.PublicKeyFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintln(os.Stdout, line)
		return 0
	}
	if options.Mode == ModeMonitor {
		config, err := config.LoadConfig(options.ConfigFile)
		if err != nil {
			fmt.Fprintf(stderr, "Loading Config %s failed: %v\n", options.ConfigFile, err)
			return 1
		}
		if err := anzeiger.RunMonitor(config.ProgressReportSock); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}

	Btrfs_send_progress_callbacks = append(Btrfs_send_progress_callbacks, printSendProgress)

	LogindInhibitor, err := sysd.CreateLogindInhibitor()
	if err != nil {
		fmt.Fprintln(stderr, err)
	} else {
		defer LogindInhibitor.Close()
	}

	config, err := config.LoadConfig(options.ConfigFile)
	if err != nil {
		fmt.Fprintf(stderr, "Loading Config %s failed! Err: %v", options.ConfigFile, err)
	}

	if options.Mode != ModeReceive && options.Mode != ModeBenchmark {
		end_report = report.NewReport()
		defer end_report.PrintReport(stdout)
		if config != nil && config.SaveReportPath != "" {
			defer end_report.ExportReport(config.SaveReportPath)
		}
	}

	if options.Mode != ModeReceive && options.runTUI == TuiSame {
		tuiAppState = anzeiger.CreateAppState(&Btrfs_send_progress_callbacks)
		if tuiAppState != nil {
			go tuiAppState.Loop()
		}
	} else if options.Mode != ModeReceive && config != nil && config.ProgressReportSock != "" {
		options.runTUI = TuiRemote
		us, err := anzeiger.NewUnixServer(config.ProgressReportSock, &Btrfs_send_progress_callbacks)
		if err != nil {
			fmt.Fprintf(stderr, "Creating UnixSocketServer failed! Err: %v\n", err)
			return 1
		}
		unixState = us
	}

	btrfs_context, btrfs_cancel := context.WithCancel(context.Background())
	btrfs_done := make(chan int, 1)

	go runMode(options, config, btrfs_context, btrfs_done)

	exitCode := 0
exit_loop:
	for {
		if tuiAppState == nil {
			exitCode = <-btrfs_done
			break
		}
		select {
		case exitCode = <-btrfs_done:
			tuiAppState.Stop()
			<-tuiAppState.StoppedChan
			break exit_loop
		case done := <-tuiAppState.StoppedChan:
			if done {
				tuiAppState.Stop()
				btrfs_cancel()
				fmt.Fprintln(stderr, "TUI closed; stopping transfer...")
				exitCode = <-btrfs_done
				break exit_loop
			}
		}
	}

	if tuiAppState != nil {
		tuiAppState.Stop()
	}
	if unixState != nil {
		unixState.Stop(exitCode)
	}
	return exitCode
}

func runMode(options CLIOptions, config *config.Config, ctx context.Context, finished chan<- int) {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()

	switch options.Mode {
	case ModeCounting:
		_, err := btrfs.UUIDForPath("")
		if err != nil {
			finished <- 3
			return
		}
		counter := btrfs.NewCounter(stdout, stderr, options.HostSpawn, ctx)
		changed, err := counter.StartCounting(options.SendArgs)
		if err != nil {
			fmt.Fprintln(stderr, err)
			finished <- 1
			return
		}
		fmt.Fprintf(stdout, "Changed bytes: %s\n", btrfs.FormatBytes(changed))
	case ModeSnapshot, ModeClean, ModeBackup, ModeAll:
		if err := runSnapshotMode(options, config, ctx); err != nil {
			fmt.Fprintln(stderr, err)
			finished <- 1
			return
		}
	case ModeReceive:
		if err := runReceiveMode(options, config); err != nil {
			fmt.Fprintln(stderr, err)
			if errors.Is(err, btrfs.ErrReceiveParentMissing) {
				finished <- btrfs.ReceiveParentMissingExitCode
				return
			}
			if errors.Is(err, btrfs.ErrReceiveSnapshotExists) {
				finished <- btrfs.ReceiveSnapshotExistsExitCode
				return
			}
			finished <- 100
			return
		} else {
			finished <- 0
			return
		}
	case ModeBenchmark:
		if err := runTransferBenchmark(options, config, ctx); err != nil {
			fmt.Fprintln(stderr, err)
			finished <- 1
			return
		}
	case ModeTuiTest:
		anzeiger.DoTuiTest()
		finished <- 0
		return
	case ModeFindFile:
		absPath, err := filepath.Abs(options.FindFile)

		if err != nil {
			stdio.ErrPrintf("--find %s cant find abs path! Err: %v\n", options.FindFile, err)
			finished <- 100
			return
		}

		stdio.OutPrintf("Try to list historys for %s\n", absPath)
		hist := filehistory.NewHistory(config)
		l, err := hist.GetAllHistoryForFile(absPath)
		if err != nil {
			finished <- 100
			stdio.ErrPrintf("--find \"%s\" ! Err: %v\n", options.FindFile, err)
			return
		}
		for _, file := range l {
			stdio.OutPrintf(
				`
  - Path:       %s
    Full Path:  %s
    IsTarget:   %v
    IsSnapshot: %v
    Created:    %v
`, file.GetSpecialPath(), file.Path, file.IsBackup, file.IsSnap, file.Created)
		}
	default:
		fmt.Fprintf(stderr, "unsupported mode %q\n", options.Mode)
		finished <- 2
		return
	}
	finished <- 0
}

func printUsage(w io.Writer) error {
	_, err := fmt.Fprintf(w, cliUsage, btrfs.PROTO_VER)
	return err
}

func parseCLIArgs(args []string) (CLIOptions, error) {
	options := CLIOptions{
		Mode:       ModeCounting,
		ConfigFile: "/etc/btrfsBackup/config.yaml",
		SendArgs:   make([]string, 0, len(args)),
		runTUI:     TuiNone,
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
		case "--label", "-l":
			if index+1 >= len(args) {
				return CLIOptions{}, errors.New("missing snapshot label")
			}
			index++
			if err := validateSnapshotLabel(args[index]); err != nil {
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
			options.runTUI = TuiSame
			continue
		case "--tui-test":
			options.runTUI = TuiTest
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
		}
		options.SendArgs = append(options.SendArgs, arg)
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

func runTransferBenchmark(options CLIOptions, c *config.Config, ctx context.Context) (resultErr error) {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()

	if c == nil {
		return fmt.Errorf("benchmark requires a loaded configuration")
	}
	var target config.TargetConfig
	found := false
	for _, configuredTarget := range c.Targets {
		if configuredTarget.Name == options.TargetName {
			target = configuredTarget
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("benchmark target %q is not configured", options.TargetName)
	}
	if target.Type != config.TARGET_SSH {
		return fmt.Errorf("benchmark target %q must use SSH", target.Name)
	}

	backend, err := btrfs.NewTransferBackend(
		target,
		config.VolumeConfig{},
		stdout,
		stderr,
		ctx,
		btrfs.TransferCallbacks{},
		false,
	)
	if err != nil {
		return fmt.Errorf("create benchmark backend: %w", err)
	}
	defer func() {
		if err := backend.EndSession(); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("close benchmark backend: %w", err))
		}
	}()

	version, err := backend.GetVersion()
	if err != nil {
		return fmt.Errorf("check benchmark server version: %w", err)
	}
	if version != btrfs.PROTO_VER {
		return fmt.Errorf("benchmark server protocol version %d does not match client version %d", version, btrfs.PROTO_VER)
	}
	benchmarker, ok := backend.(btrfs.TransferBenchmarker)
	if !ok {
		return fmt.Errorf("target %q does not support transfer benchmarking", target.Name)
	}

	const benchmarkSize = config.MaxBenchmarkTransferSize
	const maxBlockSize = 8 << 20
	payload := make([]byte, maxBlockSize)
	if _, err := cryptorand.Read(payload); err != nil {
		return fmt.Errorf("generate benchmark payload: %w", err)
	}

	var test_sizes = make([]int, 0, 20)
	var last_ts = int(512)

	for {
		test_sizes = append(test_sizes, last_ts)
		last_ts = last_ts * 2
		if last_ts > maxBlockSize {
			break
		}
	}

	for index, blockSize := range test_sizes {
		var real_size = benchmarkSize * (uint64(index) / uint64(len(test_sizes)))
		if real_size < uint64(blockSize) {
			real_size = uint64(blockSize * 250)
		}
		if real_size > benchmarkSize {
			real_size = benchmarkSize
		}
		fmt.Fprintf(stdout, "Benchmarking SSH target %s with %s per block size\n", target.Name, btrfs.FormatBytes(uint64(real_size)))
		if err := ctx.Err(); err != nil {
			return err
		}
		elapsed, err := benchmarker.BenchmarkTransfer(real_size, blockSize, payload)
		if err != nil {
			return fmt.Errorf("benchmark block size %s: %w", btrfs.FormatBytes(uint64(blockSize)), err)
		}
		if elapsed <= 0 {
			return fmt.Errorf("benchmark block size %s (%d) returned invalid duration %s", btrfs.FormatBytes(uint64(blockSize)), blockSize, elapsed)
		}
		bytesPerSecond := float64(real_size) / elapsed.Seconds()
		megabitsPerSecond := bytesPerSecond * 8 / 1_000_000
		fmt.Fprintf(
			stdout,
			"  %s (%d): %.1f Mbit/s (%s/s, %s)\n",
			btrfs.FormatBytes(uint64(blockSize)),
			uint64(blockSize),
			megabitsPerSecond,
			btrfs.FormatBytes(uint64(bytesPerSecond)),
			elapsed.Round(time.Millisecond),
		)
	}
	return nil
}

func runSnapshotMode(options CLIOptions, config *config.Config, ctx context.Context) error {
	stderr := stdio.GetStderr()

	if ctx.Err() != nil {
		return ctx.Err()
	}
	for idx, volume := range config.Volumes {
		switch options.Mode {
		case ModeSnapshot:
			updateSnapshotName(fmt.Sprintf("Create Snapshot for :%s", volume.SubvolPath))
			_, snapshot, err := createSnapshot(volume, options.SnapshotLabel)
			if err != nil {
				return err
			}
			if end_report != nil {
				end_report.Created[volume.SubvolPath] = append(end_report.Created[volume.SubvolPath], snapshot)
			}
			if !options.ForceCache && !volume.CacheSizeDiff {
				fmt.Fprintf(stderr, "--force-cache specified but volume has cache_size_diff disabled!")
			}
			if volume.CacheSizeDiff {
				updateSnapshotName(fmt.Sprintf("Generating Size Diff for :%s", volume.SubvolPath))
				if err := cacheSnapshotSizeDiff(volume, snapshot, options.HostSpawn, options.ForceCache, ctx); err != nil {
					return err
				}
			}
		case ModeBackup:
			if err := backupSnapshot(config, &config.Volumes[idx], options, ctx); err != nil {
				return err
			}
		case ModeClean:
			if err := btrfs.CleanOldSnaps(config, volume, updateSnapshotName, end_report); err != nil {
				return err
			}
			if err := cleanVolumeTargets(config, volume, options, ctx); err != nil {
				return err
			}
		case ModeAll:
			updateSnapshotName(fmt.Sprintf("Create Snapshot for :%s", volume.SubvolPath))
			_, snapshot, err := createSnapshot(volume, options.SnapshotLabel)
			if err != nil {
				fmt.Fprintf(stderr, "ERR in ModeAll %v, exit early!", err)
				return err
			}
			if end_report != nil {
				end_report.Created[volume.SubvolPath] = append(end_report.Created[volume.SubvolPath], snapshot)
			}
			if volume.CacheSizeDiff {
				updateSnapshotName(fmt.Sprintf("Generating Size Diff for :%s", volume.SubvolPath))
				if err := cacheSnapshotSizeDiff(volume, snapshot, options.HostSpawn, options.ForceCache, ctx); err != nil {
					fmt.Fprintf(stderr, "ERR in ModeAll %v, exit early!", err)
					return err
				}
			}
		}
	}
	for idx, volume := range config.Volumes {
		switch options.Mode {
		case ModeAll:
			if err := backupSnapshot(config, &config.Volumes[idx], options, ctx); err != nil {
				fmt.Fprintf(stderr, "ERR in ModeAll %v, exit early!", err)
				return err
			}
			if err := btrfs.CleanOldSnaps(config, volume, updateSnapshotName, end_report); err != nil {
				fmt.Fprintf(stderr, "ERR in ModeAll %v, exit early!", err)
				return err
			}
			if err := cleanVolumeTargets(config, volume, options, ctx); err != nil {
				fmt.Fprintf(stderr, "ERR in ModeAll %v, exit early!", err)
				return err
			}
		}
	}
	return nil
}

func cleanVolumeTargets(config *config.Config, volume config.Volume, options CLIOptions, ctx context.Context) error {
	stdout := stdio.GetStdout()
	fmt.Fprintf(stdout, "cleanVolumeTarget(): \n")

	if volume.RetainTarget == "" {
		return nil
	}
	targetNames := volume.TargetNames
	if options.TargetName != "" {
		targetNames = []string{options.TargetName}
	}
	targets, found := config.GetTargets(targetNames)
	for _, target := range targets {
		sender, err := NewSnapshotSender(volume, nil, target, config.ExclusiveTargets(), ctx, options.SkipLocked)
		if err != nil {
			return fmt.Errorf("create cleaner for target %q: %w", target.Name, err)
		}
		if _, err := sender.CheckVersion(); err != nil {
			_ = sender.Close()
			return fmt.Errorf("check backend version for target %q: %w", target.Name, err)
		}
		rt, rtm := config.GetRetainTargetForVolume(volume, target.Name)
		cleaned, cleanErr := sender.backend.Clean(rt, rtm, volume.GetLastPushedSnapshot(target))
		closeErr := sender.Close()
		for _, snapshot := range cleaned.DeletedSnapshots {
			fmt.Fprintf(stdout, "Deleted target snapshot on %s: %s\n", target.Name, snapshot)
			if end_report != nil {
				end_report.TargetDeleted[target.Name] = append(end_report.TargetDeleted[target.Name], snapshot)
			}
		}
		for _, snapshot := range cleaned.GarbledSnapshots {
			fmt.Fprintf(stdout, "Deleted incomplete target snapshot on %s: %s\n", target.Name, snapshot)
			if end_report != nil {
				end_report.TargetDeleted[target.Name] = append(end_report.TargetDeleted[target.Name], snapshot)
			}
		}
		if cleanErr != nil {
			return fmt.Errorf("clean target %q: %w", target.Name, cleanErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close cleaner for target %q: %w", target.Name, closeErr)
		}
	}
	if !found {
		return fmt.Errorf("no configured target matches volume target names %v", targetNames)
	}
	return nil
}

func backupSnapshot(config *config.Config, volume *config.Volume, options CLIOptions, ctx context.Context) error {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()
	defer func() {
		err := config.SaveConfig()
		if err != nil {
			stderr := stdio.GetStderr()
			fmt.Fprintf(stderr, "backupSnapshot: %v\n", err)
		}
	}()
	fmt.Fprintf(stdout, "backupSnapshot(%s): %v\n", volume.SnapshotDir, volume.TargetNames)
	snapshots, err := btrfs.VolumeSnapshots(*volume)
	if err != nil {
		return err
	}
	if len(snapshots) == 0 {
		return fmt.Errorf("no snapshot found in %q", volume.SnapshotDir)
	} else {
		// fmt.Fprintf(stdout, "I have this snapshots: \n%v\n", snapshots)
	}

	targetNames := volume.TargetNames
	if options.TargetName != "" {
		fmt.Fprintf(stdout, "backupSnapshot: using cmdline target %q\n", options.TargetName)
		targetNames = []string{options.TargetName}
	}
	for _, target := range config.Targets {
		fmt.Fprintf(stdout, "backupSnapshot(%s, %s) \n", volume.SnapshotDir, target.Name)
		if slices.Contains(targetNames, target.Name) {
			sender, err := NewSnapshotSender(*volume, snapshots, target, config.ExclusiveTargets(), ctx, options.SkipLocked)
			if err != nil {
				return fmt.Errorf("create transfer backend for target %q: %w\n", target.Name, err)
			}

			var skipTo *btrfs.SnapshotEntry = nil
			skippy := func(st **btrfs.SnapshotEntry) {
				targetSnapshots, err := sender.backend.GetSnapshots()
				if err != nil {
					fmt.Fprintf(stdout, "GetSnapshots on backend failed %v\n", err)
					return
				}
				localSnapshosts, err := btrfs.LsSnapshots(volume.SnapshotDir)
				if err != nil {
					fmt.Fprintf(stdout, "btrfs.LsSnapshots failed %v\n", err)
					return
				}
				common := btrfs.FindCommonLatestSnapshot(localSnapshosts, targetSnapshots, filepath.Base(volume.SubvolPath))
				*st = common
				if common != nil {
					stdio.OutPrintf("Found %s common Snapshot\n", common.Path)
				}
			}
			if !options.FullBackup {
				skippy(&skipTo)
			}
			if skipTo == nil {
				stdio.OutPrintf("Not skipping snapshots!")
			}

			defer func() {
				if err := sender.Close(); err != nil {
					fmt.Fprintf(stderr, "close transfer backend for target %q: %v\n", target.Name, err)
				}
			}()

			_, err = sender.CheckVersion()
			if err != nil {
				return fmt.Errorf("check backend version for target %q: %w\n", target.Name, err)
			}

			var cachedSnapshotList []string
			for idx, snapshot := range snapshots {
				if skipTo != nil && path.Base(snapshot.Path) != path.Base(skipTo.Path) {
					fmt.Fprintf(stdout, "Skipped %s until %s\n", path.Base(snapshot.Path), skipTo)
					continue
				}
				skipTo = nil
				exists, err := sender.TargetSnapshotExists(filepath.Base(snapshot.Path), &cachedSnapshotList)
				if err != nil {
					return fmt.Errorf("check snapshots on target %q: %w", target.Name, err)
				}
				if exists {
					fmt.Fprintf(stdout, "Target %s:%s allready has snapshot %s\n", target.Host, target.Path, snapshot.Path)
					volume.LastPushedSnapshot[target.Name] = snapshot.Path
					//fmt.Fprintf(stdout, "Updated volume info: %v\n", config)
					continue
				}
				fmt.Fprintf(stdout, "Sending snapshot %s [created at %v]...\n", snapshot.Path, snapshot.Created)
				if err := sender.SendSnapshot(idx); err != nil {
					if isExistingReceiveSnapshot(err) {
						fmt.Fprintf(stderr, "Target %s:%s allready has snapshot %s\n", target.Host, target.Path, snapshot.Path)
						continue
					} else if errors.Is(err, &btrfs.TryLockError{}) {
						fmt.Fprintf(stderr, "Target %s:%s is locked by another process; skipping target %s\n", target.Host, target.Path, snapshot.Path)
						break
					}
					fmt.Fprintf(stderr, "ERROR (%v): Target %s:%s allready has snapshot %s\n", err, target.Host, target.Path, snapshot.Path)
					return err
				} else {
					volume.LastPushedSnapshot[target.Name] = snapshot.Path
					if end_report != nil {
						end_report.Transmitted[target.Name] = append(end_report.Transmitted[target.Name], snapshot.Path)
					}
				}
				cachedSnapshotList = nil
			}
		} else {
			fmt.Fprintf(stderr, "backupSnapshot: Target %v not found!\n", target.Name)
		}
	}
	return nil
}
