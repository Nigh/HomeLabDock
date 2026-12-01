#!/bin/sh
set -eu
repo=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/out"
cat >"$tmp/bin/systemctl" <<'EOF'
#!/bin/sh
[ "${FAIL_QUERY:-}" != true ] || exit 1
case "$1" in
	list-units)
		if [ "${MANY_UNITS:-}" = true ]; then
			i=0; while [ "$i" -lt 40 ]; do printf 'unit-%s.service loaded active running Test unit\n' "$i"; i=$((i + 1)); done
		else printf '%s\n' 'ssh.service loaded active running OpenSSH server' 'backup.service loaded inactive dead Backup job'; fi ;;
	list-unit-files)
		if [ "${MANY_UNITS:-}" = true ]; then
			i=0; while [ "$i" -lt 40 ]; do printf 'unit-%s.service enabled enabled\n' "$i"; i=$((i + 1)); done
		else printf '%s\n' 'ssh.service enabled enabled' 'backup.service static -'; fi ;;
	show) printf '%s\n' 'NRestarts=3' 'CPUUsageNSec=1000000000' 'MemoryCurrent=4096' ;;
	*) exit 3 ;;
esac
EOF
chmod 0755 "$tmp/bin/systemctl"
PATH="$tmp/bin:$PATH" sh "$repo/scripts/systemd-system-snapshot.sh" "$tmp/out/systemd.json"
jq -e '.schema_version == 1 and (.units|contains("ssh.service")) and (.metrics|length) == 2 and .metrics[0].restart_count == 3' "$tmp/out/systemd.json" >/dev/null
before=$(cksum "$tmp/out/systemd.json")
if PATH="$tmp/bin:$PATH" FAIL_QUERY=true sh "$repo/scripts/systemd-system-snapshot.sh" "$tmp/out/systemd.json" 2>/dev/null; then
	echo "failing systemd query replaced the previous snapshot" >&2
	exit 1
fi
[ "$before" = "$(cksum "$tmp/out/systemd.json")" ]

PATH="$tmp/bin:$PATH" MANY_UNITS=true sh "$repo/scripts/systemd-system-snapshot.sh" "$tmp/out/systemd.json"
jq -e '(.metrics|length) == 32 and .metrics_truncated == true' "$tmp/out/systemd.json" >/dev/null
[ "$(cat "$tmp/out/systemd.json.cursor")" = 32 ]
PATH="$tmp/bin:$PATH" MANY_UNITS=true sh "$repo/scripts/systemd-system-snapshot.sh" "$tmp/out/systemd.json"
jq -e '(.metrics|length) == 8 and .metrics_truncated == true' "$tmp/out/systemd.json" >/dev/null
[ "$(cat "$tmp/out/systemd.json.cursor")" = 0 ]
[ -z "$(find "$tmp/out" -name '.systemd-system-snapshot.*' -print -quit)" ]
echo "systemd system snapshot helper passed"
