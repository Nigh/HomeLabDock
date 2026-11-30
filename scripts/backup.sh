#!/bin/sh
set -eu

if [ "$#" -ne 1 ]; then
	printf 'Usage: %s /absolute/path/backup.tar.gz\n' "$0" >&2
	exit 2
fi
case "$1" in /*) ;; *) echo "backup path must be absolute" >&2; exit 2 ;; esac

umask 077
data_dir=${HOMELABDOCK_BACKUP_DATA_DIR:-./data}
data_dir=$(cd "$data_dir" 2>/dev/null && pwd -P) || { echo "data directory not found" >&2; exit 1; }
if find "$data_dir" ! -type d ! -type f -print -quit | grep -q .; then
	echo "data directory contains links or special files; remove them before backup" >&2
	exit 1
fi
archive=$1
archive_dir=$(dirname "$archive")
mkdir -p "$archive_dir"
archive_dir=$(cd "$archive_dir" && pwd -P)
archive="$archive_dir/$(basename "$archive")"
case "$archive" in "$data_dir"/*) echo "backup archive must be outside the data directory" >&2; exit 2 ;; esac
[ ! -e "$archive" ] || { echo "backup already exists: $archive" >&2; exit 1; }
temporary="$archive.tmp.$$"
was_running=0
running_services=$(docker compose ps --status running --services) || { echo "could not inspect Compose service state" >&2; exit 1; }
if printf '%s\n' "$running_services" | grep -Fxq server; then was_running=1; fi
stopped=0
cleanup() {
	status=$?
	[ ! -e "$temporary" ] || rm -f "$temporary"
	if [ "$stopped" -eq 1 ] && [ "$was_running" -eq 1 ]; then
		docker compose start server >/dev/null || { echo "could not restart Server" >&2; status=1; }
	fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
stopped=1
docker compose stop server
tar -czf "$temporary" -C "$data_dir" .
chmod 600 "$temporary"
ln "$temporary" "$archive"
rm -f "$temporary"
printf 'Created %s\n' "$archive"
