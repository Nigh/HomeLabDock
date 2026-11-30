#!/bin/sh
set -eu

if [ "$#" -ne 1 ]; then
	printf 'Usage: %s /path/to/backup.tar.gz\n' "$0" >&2
	exit 2
fi
archive=$1
[ -f "$archive" ] || { echo "backup archive not found" >&2; exit 1; }
archive=$(cd "$(dirname "$archive")" && pwd -P)/$(basename "$archive")

umask 077
data_dir=${HOMELABDOCK_BACKUP_DATA_DIR:-./data}
parent=$(dirname "$data_dir")
base=$(basename "$data_dir")
mkdir -p "$parent"
parent=$(cd "$parent" && pwd -P)
data_dir="$parent/$base"
stage=$(mktemp -d "$parent/.homelabdock-restore.XXXXXX")
data_uid=${HOMELABDOCK_DATA_UID:-10001}
data_gid=${HOMELABDOCK_DATA_GID:-10001}
was_running=0
running_services=$(docker compose ps --status running --services) || { rm -rf "$stage"; echo "could not inspect Compose service state" >&2; exit 1; }
if printf '%s\n' "$running_services" | grep -Fxq server; then was_running=1; fi
stopped=0
cleanup() {
	status=$?
	[ ! -d "$stage" ] || rm -rf "$stage"
	if [ "$stopped" -eq 1 ] && [ "$was_running" -eq 1 ]; then
		docker compose start server >/dev/null || { echo "could not restart Server" >&2; status=1; }
	fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# Only archives with paths rooted at the data directory are accepted.
tar -tzf "$archive" >/dev/null
tar -tzf "$archive" | while IFS= read -r entry; do
	case "$entry" in .|./*) ;; *) echo "unexpected archive path: $entry" >&2; exit 1 ;; esac
	case "/$entry/" in */../*) echo "unsafe archive path: $entry" >&2; exit 1 ;; esac
done
if tar -tvzf "$archive" | awk '$1 ~ /^[lhpcbs]/ {found=1} END {exit found ? 0 : 1}'; then
	echo "backup contains links or special files and cannot be restored safely" >&2
	exit 1
fi
mkdir "$stage/data"
tar -xzf "$archive" -C "$stage/data"

stopped=1
docker compose stop server
previous="$data_dir.before-restore-$(date +%Y%m%d%H%M%S)"
if [ -e "$data_dir" ]; then
	[ ! -e "$previous" ] || { echo "rollback path already exists: $previous" >&2; exit 1; }
	mv "$data_dir" "$previous"
fi
if ! mv "$stage/data" "$data_dir"; then
	[ ! -e "$previous" ] || mv "$previous" "$data_dir"
	echo "restore failed; previous data was kept" >&2
	exit 1
fi
if ! docker compose run --rm --no-deps --user 0:0 --entrypoint chown server -R "$data_uid:$data_gid" /data; then
	rm -rf "$data_dir"
	[ ! -e "$previous" ] || mv "$previous" "$data_dir"
	echo "could not set Server data ownership; previous data was restored" >&2
	exit 1
fi
printf 'Restored %s\n' "$data_dir"
if [ -e "$previous" ]; then printf 'Previous data retained at %s\n' "$previous"; fi
