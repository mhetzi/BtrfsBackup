#!/usr/bin/env bash
set -eu

if [[ "${1:-}" == "--help" ]]; then
	cat <<EOF
Usage: $0 [--install-service]

Installs btrfsBackup to /usr/local/bin and optionally installs the systemd service and timer.
Can be run as root or a regular user (sudo will be used if not root).
Creates /etc/btrfsbackup if it does not exist.
Adds the btrfsbackup system group if it does not exist.
EOF
	exit 0
fi

repo_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
build_dir=$(mktemp -d)
trap 'rm -rf "$build_dir"' 0
trap 'exit 1' HUP INT TERM

(
	printf 'Updating via git...\n'
	git pull || echo "Skipping update"

	printf 'Building btrfsBackup...\n'
	cd "$repo_dir/src"
	GO111MODULE=on GOEXPERIMENT=jsonv2 go build -buildvcs=false -o "$build_dir/btrfsBackup" .
)

if [ "$(id -u)" -eq 0 ]; then
	printf 'Ensuring btrfsbackup system group exists...\n'
	groupadd --system --force btrfsbackup
	printf 'Installing btrfsBackup...\n'
	install -m 0755 "$build_dir/btrfsBackup" /usr/local/bin/btrfsBackup
else
	printf 'Ensuring btrfsbackup system group exists (sudo)...\n'
	sudo groupadd --system --force btrfsbackup
	printf 'Installing btrfsBackup (sudo)...\n'
	sudo install -m 0755 "$build_dir/btrfsBackup" /usr/local/bin/btrfsBackup
fi

if [ ! -d /etc/btrfsbackup ]; then
	printf 'Creating /etc/btrfsBackup...\n'
	if [ "$(id -u)" -eq 0 ]; then
		mkdir -m 0750 /etc/btrfsBackup
		chown root:btrfsbackup --recursive /etc/btrfsBackup
	else
		sudo mkdir -m 0750 /etc/btrfsBackup
		sudo chown root:btrfsbackup --recursive /etc/btrfsBackup
	fi
fi

if [[ "${1:-}" == "--install-service" ]]; then
	printf 'Installing systemd service...\n'
	if [ "$(id -u)" -eq 0 ]; then
		install -m 0644 "$repo_dir/systemd/btrfsbackup.service" /etc/systemd/system/btrfsbackup.service
		install -m 0644 "$repo_dir/systemd/btrfsbackup.timer" /etc/systemd/system/btrfsbackup.timer
		systemctl daemon-reload
		systemctl enable --now btrfsbackup.timer
	else
		sudo install -m 0644 "$repo_dir/systemd/btrfsbackup.service" /etc/systemd/system/btrfsbackup.service
		sudo install -m 0644 "$repo_dir/systemd/btrfsbackup.timer" /etc/systemd/system/btrfsbackup.timer
		sudo systemctl daemon-reload
		sudo systemctl enable --now btrfsbackup.timer
	fi
fi

printf 'Installed /usr/local/bin/btrfsBackup\n'
