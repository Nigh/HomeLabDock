#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd -P)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
project="$tmp/project"
mkdir -p "$project/data/database" "$project/data/logs" "$tmp/bin"
printf 'sqlite snapshot\n' > "$project/data/HomeLabDock.db"
printf 'compressed segment\n' > "$project/data/logs/2026-12-01.jsonl.zst"
printf 'saved settings\n' > "$project/data/config.json"
cat > "$tmp/bin/docker" <<'SH'
#!/bin/sh
printf '%s\n' "$*" >> "$DOCKER_CALLS"
case "$*" in
  'compose ps --status running --services') printf 'server\n' ;;
  'compose images --quiet server') printf 'homelabdock-test-image\n' ;;
  run*)
    if find "$HOMELABDOCK_BACKUP_DATA_DIR" ! -type d ! -type f -print -quit | grep -q .; then
      echo 'data directory contains links or special files' >&2
      exit 1
    fi
    tar -czf - -C "$HOMELABDOCK_BACKUP_DATA_DIR" .
    ;;
esac
SH
chmod +x "$tmp/bin/docker"
export PATH="$tmp/bin:$PATH"
export DOCKER_CALLS="$tmp/docker.calls"
export HOMELABDOCK_BACKUP_DATA_DIR="$project/data"

sh "$root/scripts/backup.sh" "$tmp/server-backup.tar.gz"
[ "$(stat -c '%a' "$tmp/server-backup.tar.gz")" = 600 ]
tar -tzf "$tmp/server-backup.tar.gz" | grep -Fx './HomeLabDock.db' >/dev/null
grep -Fx 'compose stop server' "$DOCKER_CALLS" >/dev/null
grep -Fx 'compose start server' "$DOCKER_CALLS" >/dev/null

printf 'newer state\n' > "$project/data/HomeLabDock.db"
sh "$root/scripts/restore.sh" "$tmp/server-backup.tar.gz"
grep -Fx 'sqlite snapshot' "$project/data/HomeLabDock.db" >/dev/null
previous=$(find "$project" -maxdepth 1 -type d -name 'data.before-restore-*' -print -quit)
[ -n "$previous" ]
grep -Fx 'newer state' "$previous/HomeLabDock.db" >/dev/null
grep -F 'compose run --rm --no-deps --user 0:0 --entrypoint chown server -R 10001:10001 /data' "$DOCKER_CALLS" >/dev/null
ln -s HomeLabDock.db "$project/data/unsafe-link"
if sh "$root/scripts/backup.sh" "$tmp/link-backup.tar.gz" >/dev/null 2>&1; then
	echo "backup accepted a symlink" >&2
	exit 1
fi
printf 'backup/restore script check passed\n'
