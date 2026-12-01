#!/bin/sh
set -eu

if [ "$#" -ne 1 ]; then
	echo "usage: systemd-system-snapshot.sh OUTPUT" >&2
	exit 2
fi
output=$1
directory=$(dirname "$output")
if [ "$(id -u)" -eq 0 ]; then
	if [ ! -d "$directory" ] || [ -L "$directory" ]; then
		echo "systemd snapshot output directory is unavailable" >&2
		exit 1
	fi
	set -- $(stat -c '%u %a' "$directory")
	if [ "$1" -ne 0 ] || [ $((0$2 & 022)) -ne 0 ]; then
		echo "root-run systemd snapshot requires a root-owned output directory without group/world write access" >&2
		exit 1
	fi
fi
umask 077
work=$(mktemp -d "$directory/.systemd-system-snapshot.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM
if ! timeout 10s systemctl list-units --all --type=service --no-legend --no-pager --plain --full >"$work/units" 2>/dev/null || ! timeout 10s systemctl list-unit-files --type=service --no-legend --no-pager >"$work/files" 2>/dev/null; then
	echo "systemd system manager query failed; previous snapshot retained" >&2
	exit 1
fi
if [ "$(wc -c <"$work/units")" -gt 1048576 ] || [ "$(wc -c <"$work/files")" -gt 1048576 ]; then
	echo "systemd listing exceeds 1 MiB" >&2
	exit 1
fi
count=$(awk '$1 ~ /\.service$/ { n++ } END { print n+0 }' "$work/units")
if [ "$count" -gt 2048 ]; then
	echo "systemd snapshot exceeds 2048 services" >&2
	exit 1
fi
cursor=0
cursor_file=$output.cursor
if [ -f "$cursor_file" ] && [ ! -L "$cursor_file" ]; then
	candidate=$(cat "$cursor_file")
	case "$candidate" in ''|*[!0-9]*) echo "invalid systemd metric cursor" >&2; exit 1 ;; esac
	cursor=$candidate
fi
: >"$work/metrics.jsonl"
if [ "$count" -gt 0 ]; then
	cursor=$((cursor % count))
	index=0
	queried=0
	while IFS= read -r line; do
		unit=${line%% *}
		case "$unit" in *.service) ;; *) continue ;; esac
		if [ "$index" -ge "$cursor" ] && [ "$queried" -lt 32 ]; then
			if ! timeout 10s systemctl show --no-pager --property=NRestarts,CPUUsageNSec,MemoryCurrent -- "$unit" >"$work/properties" 2>/dev/null; then
				echo "systemd metrics query failed; previous snapshot retained" >&2
				exit 1
			fi
			if [ "$(wc -c <"$work/properties")" -gt 16384 ]; then
				echo "systemd property response exceeds 16 KiB" >&2
				exit 1
			fi
			jq -Rn --arg unit "$unit" '[inputs | capture("^(?<key>[^=]+)=(?<value>.*)$")? | select(.)] | from_entries | {unit:$unit,restart_count:(.NRestarts|try tonumber catch null),cpu_usage_nsec:(.CPUUsageNSec|try tonumber catch null),memory_current:(.MemoryCurrent|try tonumber catch null)}' <"$work/properties" >>"$work/metrics.jsonl"
			queried=$((queried + 1))
		fi
		index=$((index + 1))
	done <"$work/units"
	cursor=$(((cursor + queried) % count))
fi
collected_at=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
if ! jq -s -cn --arg at "$collected_at" --argjson count "$count" --rawfile units "$work/units" --rawfile files "$work/files" --slurpfile metrics "$work/metrics.jsonl" '{schema_version:1,collected_at:$at,units:$units,unit_files:$files,metrics:$metrics,metrics_truncated:($count > ($metrics|length))}' >"$work/snapshot.json" || [ "$(wc -c <"$work/snapshot.json")" -gt 4194304 ]; then
	echo "systemd snapshot exceeds 4 MiB or is invalid" >&2
	exit 1
fi
chmod 0644 "$work/snapshot.json"
mv -f "$work/snapshot.json" "$output"
printf '%s\n' "$cursor" >"$work/cursor"
chmod 0600 "$work/cursor"
mv -f "$work/cursor" "$cursor_file"
