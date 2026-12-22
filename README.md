# btrfsBackup

`btrfsBackup` creates read-only Btrfs snapshots, transfers them to local or SSH
targets, and removes snapshots according to retention rules. SSH transfers use
the Btrfs send/receive stream and a framed binary protocol with acknowledgments.

## Requirements

- Linux with Btrfs subvolumes and `btrfs-progs`
- Go 1.25 or newer to build from source
- For SSH targets: SSH access to a compatible `btrfsBackup` receiver on the
  destination host

The sender and SSH receiver must use compatible protocol versions. Install the
same project version on both hosts.

## Build and install

Build from the repository:

```sh
cd src
go build -buildvcs=false -o btrfsBackup .
```

Or run the installation script from the repository root. It builds the program
installs it as `/usr/local/bin/btrfsBackup`, and ensures the `btrfsbackup`
system group exists (using `sudo` when needed):

```sh
./install.sh
```

The default configuration file is `/etc/btrfsBackup/config.yaml`. Create that
directory and install a configuration there, or pass another file with
`--config`.

For example, create the system configuration directory and edit the file:

```sh
sudo install -d -m 0750 /etc/btrfsBackup
sudoedit /etc/btrfsBackup/config.yaml
```

For systemd progress monitoring, set `progress_report_sock` in the
configuration:

```yaml
progress_report_sock: /run/btrfsBackup/progress.sock
```

### systemd timer

The repository includes a system-wide service and an hourly persistent timer.
The service runs `btrfsBackup --all` as root using the default configuration.
It creates the progress socket with mode `0660`, owned by root and the
`btrfsbackup` group. The installer creates this group; add the user who will
run the monitor:

```sh
sudo usermod -aG btrfsbackup "$USER"
```

Log out and back in after changing group membership. Install and enable the
units after installing the binary and creating the configuration:

```sh
sudo install -m 0644 systemd/btrfsBackup.service systemd/btrfsBackup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now btrfsBackup.timer
```

Check the timer and recent service output with:

```sh
systemctl list-timers btrfsBackup.timer
sudo journalctl -u btrfsBackup.service
```

To run a backup immediately, start the service manually:

```sh
sudo systemctl start btrfsBackup.service
```

Open the monitor in a terminal; it reconnects while the timer's oneshot service
is inactive and displays the next run when it starts:

```sh
btrfsBackup --monitor --config /etc/btrfsBackup/config.yaml
```

## Configuration

This example uses placeholder paths and host names; adjust them to your Btrfs
layout:

```yaml
progress_report_sock: /run/btrfsBackup/progress.sock
retain_snaps: 14d 4h
retain_snaps_min: 2d
retain_target: 31d 4w 2m 14d
retain_target_min: 7d
compress_stream: true
cache_size_diff: true
save_report_path: ""

targets:
  - name: backup-server
    type: ssh
    host: backup.example.net
    username: backup
    port: 22
    key: /root/.ssh/id_ed25519
    path: /srv/btrfs-backups/my-host
    buffer_size: 0

  - name: local-disk
    type: local
    path: /mnt/backup/my-host

volumes:
  - subvol_path: /btrfs/home
    snapshot_dir: /btrfs/.snapshots
    target_names:
      - backup-server
      - local-disk
    retain_snaps: 14d 4h
    retain_snaps_min: 2d
    retain_target: 31d 4w 2m 14d
    retain_target_min: 7d
    compress_stream: true
    cache_size_diff: true

receiver:
  exclusive_targets: true
```

`target_names` selects the targets for a volume. A target can be `local` or
`ssh`. Retention values are counts followed by an age unit: `h` (hours), `d`
(days), `w` (weeks), `m` (months), and `y` (years). Volume values override the
global retention and transfer defaults.

`exclusive_targets` enables a filesystem-UUID-based lock to serialize receives
and local target operations that share the same lock directory. It is disabled
when omitted. Configure it on each host that may write to the same target.

`save_report_path` saves the end report to the specified path. Setting to empty ( "" ) disables it.

## SSH receiver setup

Install the same `btrfsBackup` release on the destination host and ensure the
SSH account can run `btrfs receive` into the destination filesystem. Generate a
forced-command `authorized_keys` entry on the sender:

```sh
btrfsBackup --generate-authorized-key \
  --restrict /srv/btrfs-backups/my-host \
  --public-key /root/.ssh/id_ed25519.pub
```

Add the printed line to the destination account's `~/.ssh/authorized_keys`.
The generated key is restricted to the receiver command and destination path.
Keep the private key secure and use a dedicated SSH account where practical.

For manual receiver use:

```sh
btrfsBackup --receive --restrict /srv/btrfs-backups/my-host
```

The receiver communicates over SSH standard input/output; diagnostic output is
written to standard error. Do not configure SSH startup scripts to print to
standard output for this account.

## Common commands

```sh
# Create snapshots only
btrfsBackup --snapshot

# Add a recognizable suffix to the created snapshot name
btrfsBackup --snapshot --label before-update

# Send existing snapshots to configured targets
btrfsBackup --backup

# Clean old source and target snapshots
btrfsBackup --clean

# Create snapshots, back them up, then clean old snapshots
btrfsBackup --all

# Select a configuration file or restrict a run to a target
btrfsBackup --all --config ./config.yaml
btrfsBackup --backup --target backup-server

# Show all options
btrfsBackup --help
```

Snapshot labels may contain letters, digits, dots, hyphens, and underscores.
The timestamp remains part of the name, so labeled snapshots are still
recognized by retention cleanup.

`--skip-locked` is available for local-target `--all` and `--clean` runs. If a
local target lock is already held, the operation skips that target instead of
waiting.

## Transfer benchmark

The synthetic SSH benchmark compares block sizes from 512 bytes through 8 MiB.
It sends generated data to the selected SSH receiver, which discards the data
instead of writing a snapshot:

```sh
btrfsBackup --benchmark --target backup-server
```

The benchmark sends up to 250 blocks per tested size, capped at 2 GiB per size.
Consequently, a full run can transfer several GiB. It measures SSH framing and
receiver processing, not Btrfs disk throughput.

## Other options

- `--tui` displays transfer progress, rate, and ETA in the terminal.
- `--monitor` displays progress and logs from the systemd background service.
- `--force-cache` regenerates cached changed-byte estimates.
- `--host-spawn` runs Btrfs commands through `host-spawn`, useful in some
  container environments.
- `btrfsBackup <btrfs send arguments>` counts changed data using a no-data
  Btrfs send stream.

Run `btrfsBackup --help` for the complete option list.
