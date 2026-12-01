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
raw=$(mktemp "${output}.raw.XXXXXX")
parts=$(mktemp "${output}.parts.XXXXXX")
queries=0

while IFS='|' read -r user home pm2_bin extra || [ -n "${user:-}${home:-}${pm2_bin:-}${extra:-}" ]; do
	case "$user" in ''|\#*) continue ;; esac
	case "$user" in *[!A-Za-z0-9_.-]*) echo "invalid PM2 user in config" >&2; exit 1 ;; esac
	case "$home:$pm2_bin:$extra" in /*:/*:) ;; *) echo "PM2 config entries must be user|absolute-home|absolute-pm2-binary" >&2; exit 1 ;; esac
	queries=$((queries + 1))
	if ! runuser -u "$user" -- env PM2_HOME="$home" PATH="$(dirname "$pm2_bin"):$PATH" "$pm2_bin" jlist >"$raw" 2>/dev/null; then
		echo "PM2 query failed for configured user" >&2
		exit 1
	fi
	if [ "$(wc -c <"$raw")" -gt 8388608 ]; then
		echo "PM2 response exceeds 8 MiB" >&2
		exit 1
	fi
	if ! jq -ce --arg home "$home" '
		if type != "array" or length > 2048 then error("invalid PM2 list") else
			map({homelabdock_pm2_home:$home,name:(.name // ""),monit:{cpu:.monit.cpu,memory:.monit.memory},pm2_env:{status:.pm2_env.status,namespace:.pm2_env.namespace,restart_time:.pm2_env.restart_time,pm_uptime:.pm2_env.pm_uptime,pm_out_log_path:.pm2_env.pm_out_log_path,pm_err_log_path:.pm2_env.pm_err_log_path}})
		end
	' "$raw" >>"$parts" 2>/dev/null; then
		echo "PM2 returned an invalid process list" >&2
		exit 1
	fi
done <"$config"

if [ "$queries" -eq 0 ]; then
	echo "PM2 config contains no user entries" >&2
	exit 1
fi

collected_at=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
if ! jq -s -ce --arg at "$collected_at" 'add // [] | if length > 2048 then error("too many PM2 applications") else {schema_version:1,collected_at:$at,applications:.} end' "$parts" >"$tmp" 2>/dev/null; then
	echo "PM2 snapshot exceeds the supported application limit" >&2
	exit 1
fi
if [ "$(wc -c <"$tmp")" -gt 4194304 ]; then
	echo "PM2 snapshot exceeds 4 MiB" >&2
	exit 1
fi
chmod 0644 "$tmp"
mv -f "$tmp" "$output"
