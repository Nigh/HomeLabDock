#!/bin/sh
set -eu
repo=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/out"
cat >"$tmp/bin/getent" <<'EOF'
#!/bin/sh
[ "$1" = passwd ] || exit 1
case "$2" in alice) printf 'alice:x:1001:1001::/home/alice:/bin/sh\n' ;; bob) printf 'bob:x:1002:1002::/home/bob:/bin/sh\n' ;; *) exit 2 ;; esac
EOF
cat >"$tmp/bin/runuser" <<'EOF'
#!/bin/sh
[ "$1" = -u ] || exit 2
shift 2
[ "$1" = -- ] || exit 2
shift
exec "$@"
EOF
cat >"$tmp/bin/systemctl" <<'EOF'
#!/bin/sh
[ "${FAIL_QUERY:-}" != true ] || exit 1
[ "$1" = --user ] || exit 2
shift
case "$1" in
  list-units)
    if [ "${MANY_UNITS:-}" = true ]; then
      i=0; while [ "$i" -lt 40 ]; do printf 'unit-%s.service loaded active running Test unit\n' "$i"; i=$((i + 1)); done
    else printf '%s\n' 'api.service loaded active running API service' 'worker.service loaded inactive dead Background worker'; fi ;;
  list-unit-files)
    if [ "${MANY_UNITS:-}" = true ]; then
      i=0; while [ "$i" -lt 40 ]; do printf 'unit-%s.service enabled enabled\n' "$i"; i=$((i + 1)); done
    else printf '%s\n' 'api.service enabled enabled' 'worker.service disabled disabled'; fi ;;
  show) printf '%s\n' 'NRestarts=3' 'CPUUsageNSec=1000000000' 'MemoryCurrent=4096' ;;
  *) exit 3 ;;
esac
EOF
chmod 0755 "$tmp/bin/getent" "$tmp/bin/runuser" "$tmp/bin/systemctl"
printf 'alice\nbob\n' >"$tmp/users.conf"
PATH="$tmp/bin:$PATH" sh "$repo/scripts/systemd-user-snapshot.sh" "$tmp/users.conf" "$tmp/out/systemd-users.json"
jq -e '.schema_version == 1 and (.users|length) == 2 and .users[0].name == "alice" and (.users[0].units|contains("api.service")) and (.metrics|length) == 4 and .metrics[0].restart_count == 3' "$tmp/out/systemd-users.json" >/dev/null
before=$(cksum "$tmp/out/systemd-users.json")
if PATH="$tmp/bin:$PATH" FAIL_QUERY=true sh "$repo/scripts/systemd-user-snapshot.sh" "$tmp/users.conf" "$tmp/out/systemd-users.json" 2>/dev/null; then
	echo "failing user query replaced the previous systemd snapshot" >&2
	exit 1
fi
[ "$before" = "$(cksum "$tmp/out/systemd-users.json")" ]

printf 'alice\n' >"$tmp/users-one.conf"
PATH="$tmp/bin:$PATH" MANY_UNITS=true sh "$repo/scripts/systemd-user-snapshot.sh" "$tmp/users-one.conf" "$tmp/out/systemd-users.json"
jq -e '(.metrics|length) == 32 and .metrics_truncated == true' "$tmp/out/systemd-users.json" >/dev/null
[ "$(cat "$tmp/out/systemd-users.json.cursor")" = 32 ]
PATH="$tmp/bin:$PATH" MANY_UNITS=true sh "$repo/scripts/systemd-user-snapshot.sh" "$tmp/users-one.conf" "$tmp/out/systemd-users.json"
jq -e '(.metrics|length) == 8 and .metrics_truncated == true' "$tmp/out/systemd-users.json" >/dev/null
[ "$(cat "$tmp/out/systemd-users.json.cursor")" = 0 ]
before=$(cksum "$tmp/out/systemd-users.json")
if PATH="$tmp/bin:$PATH" FAIL_QUERY=true sh "$repo/scripts/systemd-user-snapshot.sh" "$tmp/users-one.conf" "$tmp/out/systemd-users.json" 2>/dev/null; then
	echo "failing user query replaced the previous systemd snapshot" >&2
	exit 1
fi
[ "$before" = "$(cksum "$tmp/out/systemd-users.json")" ]

printf 'alice\nalice\n' >"$tmp/duplicate-users.conf"
if PATH="$tmp/bin:$PATH" sh "$repo/scripts/systemd-user-snapshot.sh" "$tmp/duplicate-users.conf" "$tmp/out/systemd-users.json" 2>/dev/null; then
	echo "duplicate systemd user accepted" >&2
	exit 1
fi
[ "$before" = "$(cksum "$tmp/out/systemd-users.json")" ]
[ -z "$(find "$tmp/out" -name '.systemd-snapshot.*' -print -quit)" ]
echo "systemd user snapshot helper passed"
