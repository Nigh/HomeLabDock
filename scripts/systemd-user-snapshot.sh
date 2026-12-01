#!/bin/sh
set -eu

if [ "$#" -ne 2 ]; then
	echo "usage: systemd-user-snapshot.sh CONFIG OUTPUT" >&2
	exit 2
fi
config=$1
output=$2
directory=$(dirname "$output")
if [ ! -f "$config" ] || [ -L "$config" ] || [ "$(wc -c <"$config")" -gt 4096 ] || [ ! -d "$directory" ]; then
	echo "systemd user snapshot config or output directory is unavailable" >&2
	exit 1
fi
if [ "$(id -u)" -eq 0 ]; then
	for protected in "$config" "$(dirname "$config")" "$directory"; do
		set -- $(stat -c '%u %a' "$protected")
		if [ "$1" -ne 0 ] || [ $((0$2 & 022)) -ne 0 ]; then
			echo "root-run systemd snapshot requires root-owned config and output directory without group/world write access" >&2
			exit 1
		fi
	done
fi
umask 077
work=$(mktemp -d "$directory/.systemd-snapshot.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
: >"$work/users.jsonl"
: >"$work/units.txt"
: >"$work/metrics.jsonl"
: >"$work/names"
users=0
total=0
listing_bytes=0
while IFS= read -r user || [ -n "$user" ]; do
	case "$user" in ''|\#*) continue ;; esac
	case "$user" in *[!A-Za-z0-9_.-]*|-*) echo "invalid systemd user in config" >&2; exit 1 ;; esac
	users=$((users + 1))
	if [ "$users" -gt 32 ] || grep -Fxq -- "$user" "$work/names"; then
		echo "systemd user config exceeds 32 users or repeats a user" >&2
		exit 1
	fi
	printf '%s\n' "$user" >>"$work/names"
	passwd=$(getent passwd "$user") || { echo "systemd user is not present in host passwd data" >&2; exit 1; }
	uid=$(printf '%s\n' "$passwd" | cut -d: -f3)
	case "$uid" in ''|*[!0-9]*) echo "invalid systemd user UID" >&2; exit 1 ;; esac
	runtime=/run/user/$uid
	query() {
		timeout 10s runuser -u "$user" -- env XDG_RUNTIME_DIR="$runtime" DBUS_SESSION_BUS_ADDRESS="unix:path=$runtime/bus" systemctl --user "$@"
	}
	if ! query list-units --all --type=service --no-legend --no-pager --plain --full >"$work/units" 2>/dev/null || ! query list-unit-files --type=service --no-legend --no-pager >"$work/files" 2>/dev/null; then
		echo "systemd user manager query failed; previous snapshot retained" >&2
		exit 1
	fi
	if [ "$(wc -c <"$work/units")" -gt 1048576 ] || [ "$(wc -c <"$work/files")" -gt 1048576 ]; then
		echo "systemd user listing exceeds 1 MiB" >&2
		exit 1
	fi
	listing_bytes=$((listing_bytes + $(wc -c <"$work/units") + $(wc -c <"$work/files")))
	if [ "$listing_bytes" -gt 3145728 ]; then
		echo "systemd user listings exceed 3 MiB in total" >&2
		exit 1
	fi
	count=$(awk '$1 ~ /\.service$/ { n++ } END { print n+0 }' "$work/units")
	total=$((total + count))
	if [ "$total" -gt 2048 ]; then
		echo "systemd user snapshot exceeds 2048 services" >&2
		exit 1
	fi
	awk -v user="$user" '$1 ~ /\.service$/ { print user "|" $1 }' "$work/units" >>"$work/units.txt"
	jq -cn --arg name "$user" --rawfile units "$work/units" --rawfile files "$work/files" '{name:$name,units:$units,unit_files:$files}' >>"$work/users.jsonl"
done <"$config"
if [ "$users" -eq 0 ]; then
	echo "systemd user config contains no users" >&2
	exit 1
fi
cursor=0
cursor_file=$output.cursor
if [ -f "$cursor_file" ] && [ ! -L "$cursor_file" ]; then
	candidate=$(cat "$cursor_file")
	case "$candidate" in ''|*[!0-9]*) echo "invalid systemd metric cursor" >&2; exit 1 ;; esac
	cursor=$candidate
fi
total=$(wc -l <"$work/units.txt" | tr -d ' ')
if [ "$total" -gt 0 ]; then
	cursor=$((cursor % total))
	index=0
	queried=0
	while IFS='|' read -r user unit; do
		if [ "$index" -ge "$cursor" ] && [ "$queried" -lt 32 ]; then
			uid=$(getent passwd "$user" | cut -d: -f3)
		runtime=/run/user/$uid
			if ! timeout 10s runuser -u "$user" -- env XDG_RUNTIME_DIR="$runtime" DBUS_SESSION_BUS_ADDRESS="unix:path=$runtime/bus" systemctl --user show --no-pager --property=NRestarts,CPUUsageNSec,MemoryCurrent -- "$unit" >"$work/properties" 2>/dev/null; then
				echo "systemd user metric query failed; previous snapshot retained" >&2
				exit 1
			fi
			if [ "$(wc -c <"$work/properties")" -gt 16384 ]; then
				echo "systemd user property response exceeds 16 KiB" >&2
				exit 1
			fi
			jq -Rn --arg user "$user" --arg unit "$unit" '[inputs | capture("^(?<key>[^=]+)=(?<value>.*)$")? | select(.)] | from_entries | {user:$user,unit:$unit,restart_count:(.NRestarts|try tonumber catch null),cpu_usage_nsec:(.CPUUsageNSec|try tonumber catch null),memory_current:(.MemoryCurrent|try tonumber catch null)}' <"$work/properties" >>"$work/metrics.jsonl"
			queried=$((queried + 1))
		fi
		index=$((index + 1))
	done <"$work/units.txt"
	cursor=$(((cursor + queried) % total))
fi
collected_at=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
if ! jq -s -cn --arg at "$collected_at" --argjson total "$total" --slurpfile users "$work/users.jsonl" --slurpfile metrics "$work/metrics.jsonl" '{schema_version:1,collected_at:$at,users:$users,metrics:$metrics,metrics_truncated:($total > ($metrics|length))}' >"$work/snapshot.json" || [ "$(wc -c <"$work/snapshot.json")" -gt 4194304 ]; then
	echo "systemd user snapshot exceeds 4 MiB or is invalid" >&2
	exit 1
fi
chmod 0644 "$work/snapshot.json"
mv -f "$work/snapshot.json" "$output"
printf '%s\n' "$cursor" >"$work/cursor"
chmod 0600 "$work/cursor"
mv -f "$work/cursor" "$cursor_file"
