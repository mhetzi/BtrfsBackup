#!/bin/sh
set -eu

repo_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
build_dir=$(mktemp -d)
trap 'rm -rf "$build_dir"' 0
trap 'exit 1' HUP INT TERM

(
	printf 'Building btrfsBackup...\n'
	cd "$repo_dir/src"
	GO111MODULE=on go build -buildvcs=false -o "$build_dir/btrfsBackup" .
)

if [ "$(id -u)" -eq 0 ]; then
	printf 'Installing btrfsBackup...\n'
	install -m 0755 "$build_dir/btrfsBackup" /usr/local/bin/btrfsBackup
else
	printf 'Installing btrfsBackup (sudo)...\n'
	sudo install -m 0755 "$build_dir/btrfsBackup" /usr/local/bin/btrfsBackup
fi

printf 'Installed /usr/local/bin/btrfsBackup\n'
