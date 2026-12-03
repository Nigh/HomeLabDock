#!/bin/sh
set -eu

if [ "$#" -ne 3 ]; then
	echo "usage: pm2-snapshot-loop.sh HELPER CONFIG OUTPUT" >&2
	exit 2
fi
helper=$1
config=$2
output=$3

while :; do
	if ! "$helper" "$config" "$output"; then
		logger -t homelabdock-pm2-snapshot "snapshot refresh failed" || true
	fi
	sleep 60
done
