#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
	echo "usage: pm2-snapshot.sh CONFIG OUTPUT" >&2
	exit 2
fi
config=$1
output=$2
if [ ! -f "$config" ] || [ -L "$config" ] || [ ! -d "$(dirname "$output")" ]; then
	echo "PM2 snapshot config or output directory is unavailable" >&2
	exit 1
fi
if [ "$(id -u)" -eq 0 ]; then
	for protected in "$config" "$(dirname "$output")"; do
		set -- $(stat -c '%u %a' "$protected")
		if [ "$1" -ne 0 ] || [ $((0$2 & 022)) -ne 0 ]; then
			echo "root-run PM2 snapshot requires root-owned config and output directory without group/world write access" >&2
			exit 1
		fi
	done
fi
umask 077
tmp=
raw=
parts=
trap 'rm -f "$tmp" "$raw" "$parts"' EXIT
trap 'exit 1' HUP INT TERM
tmp=$(mktemp "${output}.XXXXXX")
work_dir=${TMPDIR:-$(dirname "$output")}
raw=$(mktemp "$work_dir/homelabdock-pm2-raw.XXXXXX")
parts=$(mktemp "$work_dir/homelabdock-pm2-parts.XXXXXX")
queries=0

while IFS='|' read -r user home pm2_bin extra || [ -n "${user:-}${home:-}${pm2_bin:-}${extra:-}" ]; do
	case "$user" in ''|\#*) continue ;; esac
	case "$user" in *[!A-Za-z0-9_.-]*) echo "invalid PM2 user in config" >&2; exit 1 ;; esac
	case "$home:$pm2_bin" in /*:/*) ;; *) echo "PM2 config entries must contain an absolute PM2 home and binary path" >&2; exit 1 ;; esac
	case "$extra" in *[!A-Za-z0-9_/@:.-]*) echo "invalid PM2 PATH prefix in config" >&2; exit 1 ;; esac
	case "$extra" in ''|/*) ;; *) echo "PM2 PATH prefix must be absolute" >&2; exit 1 ;; esac
	queries=$((queries + 1))
	pm2_path="$(dirname "$pm2_bin"):$PATH"
	[ -z "$extra" ] || pm2_path="$extra:$pm2_path"
	if [ "$user" = "$(id -un)" ]; then
		if ! env PM2_HOME="$home" PATH="$pm2_path" "$pm2_bin" jlist >"$raw" 2>/dev/null; then
			echo "PM2 query failed for configured user" >&2
			exit 1
		fi
	elif ! runuser -u "$user" -- env PM2_HOME="$home" PATH="$pm2_path" "$pm2_bin" jlist >"$raw" 2>/dev/null; then
		echo "PM2 query failed for configured user" >&2
		exit 1
	fi
	if [ "$(wc -c <"$raw")" -gt 8388608 ]; then
		echo "PM2 response exceeds 8 MiB" >&2
		exit 1
	fi
	if ! python3 - "$home" "$raw" "$parts" 2>/dev/null <<'PY'
import json
import re
import sys

home, raw_path, parts_path = sys.argv[1:]
with open(raw_path, encoding="utf-8") as source:
	response = source.read()
escape = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07]*(?:\x07|\x1b\\)")
decoder = json.JSONDecoder()
entries = None
for start, char in enumerate(response):
	if char != "[":
		continue
	try:
		candidate, end = decoder.raw_decode(response, start)
	except json.JSONDecodeError:
		continue
	if isinstance(candidate, list) and not escape.sub("", response[end:]).strip():
		entries = candidate
		break
if not isinstance(entries, list) or len(entries) > 2048:
	raise SystemExit(1)

def object_at(value, key):
	child = value.get(key, {}) if isinstance(value, dict) else {}
	return child if isinstance(child, dict) else {}

selected = []
for entry in entries:
	if not isinstance(entry, dict):
		raise SystemExit(1)
	monit = object_at(entry, "monit")
	env = object_at(entry, "pm2_env")
	selected.append({
		"homelabdock_pm2_home": home,
		"name": entry.get("name") or "",
		"monit": {"cpu": monit.get("cpu"), "memory": monit.get("memory")},
		"pm2_env": {
			"status": env.get("status"),
			"namespace": env.get("namespace"),
			"restart_time": env.get("restart_time"),
			"pm_uptime": env.get("pm_uptime"),
			"pm_out_log_path": env.get("pm_out_log_path"),
			"pm_err_log_path": env.get("pm_err_log_path"),
		},
	})
with open(parts_path, "a", encoding="utf-8") as output_file:
	json.dump(selected, output_file, separators=(",", ":"), allow_nan=False)
	output_file.write("\n")
PY
	then
		echo "PM2 returned an invalid process list" >&2
		exit 1
	fi
done <"$config"

if [ "$queries" -eq 0 ]; then
	echo "PM2 config contains no user entries" >&2
	exit 1
fi

if ! python3 - "$parts" "$tmp" 2>/dev/null <<'PY'
import datetime
import json
import sys

parts_path, output_path = sys.argv[1:]
applications = []
with open(parts_path, encoding="utf-8") as source:
	for line in source:
		applications.extend(json.loads(line))
if len(applications) > 2048:
	raise SystemExit(1)
snapshot = {
	"schema_version": 1,
	"collected_at": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
	"applications": applications,
}
with open(output_path, "w", encoding="utf-8") as output_file:
	json.dump(snapshot, output_file, separators=(",", ":"), allow_nan=False)
PY
then
	echo "PM2 snapshot exceeds the supported application limit" >&2
	exit 1
fi
if [ "$(wc -c <"$tmp")" -gt 4194304 ]; then
	echo "PM2 snapshot exceeds 4 MiB" >&2
	exit 1
fi
chmod 0644 "$tmp"
mv -f "$tmp" "$output"
