package main

import (
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	stdio "mhetzi/btrfsBackup/StdIo"
	"mhetzi/btrfsBackup/anzeiger"
	"mhetzi/btrfsBackup/btrfs"
	"mhetzi/btrfsBackup/config"
	"mhetzi/btrfsBackup/filehistory"
	"mhetzi/btrfsBackup/report"
	"mhetzi/btrfsBackup/sysd"
	"mhetzi/btrfsBackup/utils"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"
)

var tuiAppState *anzeiger.TuiAppState = nil
var unixState *anzeiger.UnixServer = nil
var end_report *report.Report = nil
var plymouth *anzeiger.Plymouth = nil
var systemdUnits *sysd.SystemdUnits = nil
var termOscProgress *anzeiger.TerminalProgressBar = nil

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
	if plymouth != nil {
		plymouth.SetAction(name)
		updated = true
	}
	if termOscProgress != nil {
		termOscProgress.SetAction(name)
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
	options, err := config.ParseCLIArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if options.Help {
		if err := config.PrintUsage(os.Stdout, btrfs.PROTO_VER); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if options.Mode == config.ModeAuthKey {
		line, err := generateAuthorizedKeyLine(options.RestrictPath, options.PublicKeyFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Fprintln(os.Stdout, line)
		return 0
	}
	if options.Mode == config.ModeMonitor {
		cfg, err := config.LoadConfig(options.ConfigFile)
		if err != nil {
			fmt.Fprintf(stderr, "Loading Config %s failed: %v\n", options.ConfigFile, err)
			return 1
		}
		if err := anzeiger.RunMonitor(cfg.ProgressReportSock); err != nil {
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

	cfg, err := config.LoadConfig(options.ConfigFile)
	if err != nil {
		fmt.Fprintf(stderr, "Loading Config %s failed! Err: %v", options.ConfigFile, err)
	}

	systemdUnits, err = sysd.NewSystemdUnits(cfg.SystemdUnits, updateSnapshotName)
	if err != nil {
		fmt.Fprintf(stderr, "Loading Systemd Units failed! Err: %v", err)
	}

	if options.Mode != config.ModeReceive && options.Mode != config.ModeBenchmark {
		end_report = report.NewReport()
		defer end_report.PrintReport(stdout)
		if cfg != nil && cfg.SaveReportPath != "" {
			defer end_report.ExportReport(cfg.SaveReportPath)
		}
	}

	if options.Mode != config.ModeReceive && options.RunTUI == config.TuiSame {
		tuiAppState = anzeiger.CreateAppState(&Btrfs_send_progress_callbacks)
		if tuiAppState != nil {
			go tuiAppState.Loop()
		}
	} else if options.Mode != config.ModeReceive && cfg != nil && cfg.ProgressReportSock != "" {
		options.RunTUI = config.TuiRemote
		us, err := anzeiger.NewUnixServer(cfg.ProgressReportSock, &Btrfs_send_progress_callbacks)
		if err != nil {
			fmt.Fprintf(stderr, "Creating UnixSocketServer failed! Err: %v\n", err)
			return 1
		}
		unixState = us
	}

	btrfs_context, btrfs_cancel := context.WithCancel(context.Background())
	btrfs_done := make(chan int, 1)

	if cfg.FinishBackupOnSigterm {
		stdio.OutPrintf("Building plymouth notifier...\nIgnoring SIGTERM to finish backup...\n")
		signal.Ignore(syscall.SIGTERM)
		plymouth = anzeiger.NewPlymouth(btrfs_context, &Btrfs_send_progress_callbacks)
	}

	switch options.Mode {
	case config.ModeSnapshot, config.ModeBackup, config.ModeAll, config.ModeReceive:
		err := systemdUnits.StartingBackup()
		if err != nil {
			fmt.Fprintf(stdio.GetStderr(), "Systemd Units: Starting backup failed! Err: %v", err)
		}
	default:
		systemdUnits = nil
	}

	if term.IsTerminal(int(os.Stdout.Fd())) {
		termOscProgress = anzeiger.NewTerminalProgressBar(&Btrfs_send_progress_callbacks)
		stdio.OutPrintf("Terminal Progress Bar enabled\n")
	}

	go runMode(options, cfg, btrfs_context, btrfs_done)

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
		if end_report != nil {
			end_report.PrintReport(stdio.GetStdout())
		}
		unixState.Stop(exitCode)
	}
	if plymouth != nil {
		plymouth.HideText()
	}

	if systemdUnits != nil {
		err = systemdUnits.FinishedBackup()
		if err != nil {
			fmt.Fprintf(stderr, "Systemd Units: Restarting backup failed! Err: %v", err)
		}
	}
	if termOscProgress != nil {
		termOscProgress.Finish()
		termOscProgress.SetAction("")
	}

	return exitCode
}

func runMode(options config.CLIOptions, cfg *config.Config, ctx context.Context, finished chan<- int) {
	stderr := stdio.GetStderr()
	stdout := stdio.GetStdout()

	switch options.Mode {
	case config.ModeCounting:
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
		fmt.Fprintf(stdout, "Changed bytes: %s\n", utils.FormatBytes(changed))
	case config.ModeSnapshot, config.ModeClean, config.ModeBackup, config.ModeAll:
		if err := runSnapshotMode(options, cfg, ctx); err != nil {
			fmt.Fprintln(stderr, err)
			finished <- 1
			return
		}
	case config.ModeReceive:
		if err := runReceiveMode(options, cfg); err != nil {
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
	case config.ModeBenchmark:
		if err := runTransferBenchmark(options, cfg, ctx); err != nil {
			fmt.Fprintln(stderr, err)
			finished <- 1
			return
		}
	case config.ModeTuiTest:
		anzeiger.DoTuiTest()
		finished <- 0
		return
	case config.ModeFindFile:
		absPath, err := filepath.Abs(options.FindFile)

		if err != nil {
			stdio.ErrPrintf("--find %s cant find abs path! Err: %v\n", options.FindFile, err)
			finished <- 100
			return
		}

		stdio.OutPrintf("Try to list historys for %s\n", absPath)
		hist := filehistory.NewHistory(cfg, true)
		l, err := hist.GetAllHistoryForFile(absPath)
		if l != nil {
			stdio.OutPrintf("\n\n\n\n======== History for %s ========\n", absPath)
			for _, file := range l {
				file.ToStdout()
			}
			stdio.OutPrintf("==========   History    ========\n")
		}
		if err != nil {
			finished <- 100
			stdio.ErrPrintf("\n--find \"%s\" !!! Err: %v !!!\n", options.FindFile, err)
			return
		}
	case config.ModeFindDeleted:
		stdio.OutPrintf("Getting Deleted Files...\n")

		history := filehistory.NewHistory(cfg, false)
		l, err := history.GetDeletedFiles(options.VolumeName, options.DeletedIndex, options.Exclude, options.TargetName)
		if err != nil {
			finished <- 100
			stdio.ErrPrintf("--deleted \"%d\" --target \"%s\" ! Err: %v\n", options.DeletedIndex, options.VolumeName, err)
			return
		}
		for _, file := range l {
			file.ToStdout()
		}
	case config.ModeListSnapshots:
		history := filehistory.NewHistory(cfg, false)
		history.ListSnapshots(options.VolumeName, options.TargetName)
	default:
		fmt.Fprintf(stderr, "unsupported mode %q\n", options.Mode)
		finished <- 2
		return
	}
	finished <- 0
}

func runTransferBenchmark(options config.CLIOptions, c *config.Config, ctx context.Context) (resultErr error) {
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
		end_report,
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
		fmt.Fprintf(stdout, "Benchmarking SSH target %s with %s per block size\n", target.Name, utils.FormatBytes(uint64(real_size)))
		if err := ctx.Err(); err != nil {
			return err
		}
		elapsed, err := benchmarker.BenchmarkTransfer(real_size, blockSize, payload)
		if err != nil {
			return fmt.Errorf("benchmark block size %s: %w", utils.FormatBytes(uint64(blockSize)), err)
		}
		if elapsed <= 0 {
			return fmt.Errorf("benchmark block size %s (%d) returned invalid duration %s", utils.FormatBytes(uint64(blockSize)), blockSize, elapsed)
		}
		bytesPerSecond := float64(real_size) / elapsed.Seconds()
		megabitsPerSecond := bytesPerSecond * 8 / 1_000_000
		fmt.Fprintf(
			stdout,
			"  %s (%d): %.1f Mbit/s (%s/s, %s)\n",
			utils.FormatBytes(uint64(blockSize)),
			uint64(blockSize),
			megabitsPerSecond,
			utils.FormatBytes(uint64(bytesPerSecond)),
			elapsed.Round(time.Millisecond),
		)
	}
	return nil
}

func runSnapshotMode(options config.CLIOptions, cfg *config.Config, ctx context.Context) error {
	stderr := stdio.GetStderr()

	if ctx.Err() != nil {
		return ctx.Err()
	}
	for idx, volume := range cfg.Volumes {
		if options.VolumeName != "" && !strings.Contains(volume.SubvolPath, options.VolumeName) {
			continue
		}
		switch options.Mode {
		case config.ModeSnapshot:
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
		case config.ModeBackup:
			if err := backupSnapshot(cfg, &cfg.Volumes[idx], options, ctx); err != nil {
				return err
			}
		case config.ModeClean:
			if err := btrfs.CleanOldSnaps(cfg, volume, updateSnapshotName, end_report); err != nil {
				return err
			}
			if err := cleanVolumeTargets(cfg, volume, options, ctx, updateSnapshotName); err != nil {
				return err
			}
		case config.ModeAll:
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
	for idx, volume := range cfg.Volumes {
		switch options.Mode {
		case config.ModeAll:
			if err := backupSnapshot(cfg, &cfg.Volumes[idx], options, ctx); err != nil {
				fmt.Fprintf(stderr, "ERR in ModeAll %v, exit early!", err)
				return err
			}
			if err := btrfs.CleanOldSnaps(cfg, volume, updateSnapshotName, end_report); err != nil {
				fmt.Fprintf(stderr, "ERR in ModeAll %v, exit early!", err)
				return err
			}
			if err := cleanVolumeTargets(cfg, volume, options, ctx, updateSnapshotName); err != nil {
				fmt.Fprintf(stderr, "ERR in ModeAll %v, exit early!", err)
				return err
			}
		}
	}
	return nil
}

func cleanVolumeTargets(config *config.Config, volume config.Volume, options config.CLIOptions, ctx context.Context, updateSnapshotName func(string) bool) error {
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
		if updateSnapshotName != nil {
			updateSnapshotName(fmt.Sprintf("Cleaning Target %s for Volume %s", target.Name, volume.SubvolPath))
		}
		sender, err := NewSnapshotSender(volume, nil, target, config.ExclusiveTargets(), ctx, options.SkipLocked, end_report)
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

func backupSnapshot(config *config.Config, volume *config.Volume, options config.CLIOptions, ctx context.Context) error {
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
			sender, err := NewSnapshotSender(*volume, snapshots, target, config.ExclusiveTargets(), ctx, options.SkipLocked, end_report)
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

			defer func() {
				if sender == nil {
					return
				}
				if err := sender.Close(); err != nil {
					fmt.Fprintf(stderr, "close transfer backend for target %q: %v\n", target.Name, err)
				}
			}()

			_, err = sender.CheckVersion()
			if err != nil {
				return fmt.Errorf("check backend version for target %q: %w\n", target.Name, err)
			}

			if !options.FullBackup {
				skippy(&skipTo)
			}
			if skipTo == nil {
				stdio.OutPrintf("Not skipping snapshots!")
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
					fmt.Fprintf(stderr, "ERROR Target: (%v)\n", err)
					return err
				} else {
					volume.LastPushedSnapshot[target.Name] = snapshot.Path
					//if end_report != nil {
					//	end_report.Transmitted[target.Name] = append(end_report.Transmitted[target.Name], report.TransmittedReportEntry{
					//		Snap:  snapshot.Path,
					//		Bytes: sender.backend.,
					//	})
					//}
				}
				cachedSnapshotList = nil
			}
		} else {
			fmt.Fprintf(stderr, "backupSnapshot: Target %v not found!\n", target.Name)
		}
	}
	return nil
}
