#!/bin/sh
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
mkdir -p "$tmp/bin" "$tmp/run"
cat >"$tmp/bin/runuser" <<'EOF'
#!/bin/sh
[ "$1" = -u ] && [ "$3" = -- ] || exit 2
shift 3
exec "$@"
EOF
cat >"$tmp/bin/pm2" <<'EOF'
#!/bin/sh
[ "$1" = jlist ] || exit 2
case "$PM2_HOME" in
  /home/alice/.pm2) name=alice-api ;;
  /home/bob/.pm2) name=bob-api ;;
  *) exit 3 ;;
esac
printf '[{"name":"%s","monit":{"cpu":1.5,"memory":2048},"pm2_env":{"status":"online","namespace":"prod","restart_time":2,"pm_uptime":1700000000000,"pm_out_log_path":"%s/logs/out.log","env":{"API_TOKEN":"must-not-be-written"}}}]\n' "$name" "$PM2_HOME"
EOF
chmod 700 "$tmp/bin/runuser" "$tmp/bin/pm2"
cat >"$tmp/pm2-homes.conf" <<EOF
alice|/home/alice/.pm2|$tmp/bin/pm2
bob|/home/bob/.pm2|$tmp/bin/pm2
EOF
PATH="$tmp/bin:$PATH" sh "$root/scripts/pm2-snapshot.sh" "$tmp/pm2-homes.conf" "$tmp/run/pm2.json"
[ "$(jq -r '.schema_version' "$tmp/run/pm2.json")" = 1 ]
[ "$(jq -r '.applications | length' "$tmp/run/pm2.json")" = 2 ]
[ "$(jq -r '[.applications[].name] | sort | join(",")' "$tmp/run/pm2.json")" = 'alice-api,bob-api' ]
[ "$(jq -r '[.applications[].homelabdock_pm2_home] | unique | length' "$tmp/run/pm2.json")" = 2 ]
[ "$(find "$tmp/run" -type f | wc -l)" = 1 ]
if grep -q 'API_TOKEN\|must-not-be-written' "$tmp/run/pm2.json"; then
	echo "PM2 snapshot contains process environment data" >&2
	exit 1
fi
cp "$tmp/run/pm2.json" "$tmp/previous.json"
cat >"$tmp/pm2-homes.conf" <<EOF
alice|/home/alice/.pm2|$tmp/bin/pm2
mallory|/home/unauthorized/.pm2|$tmp/bin/pm2
EOF
if PATH="$tmp/bin:$PATH" sh "$root/scripts/pm2-snapshot.sh" "$tmp/pm2-homes.conf" "$tmp/run/pm2.json" 2>/dev/null; then
	echo "failed PM2 query unexpectedly replaced the snapshot" >&2
	exit 1
fi
cmp "$tmp/previous.json" "$tmp/run/pm2.json"
[ "$(find "$tmp/run" -type f | wc -l)" = 1 ]

mkdir -p "$tmp/root-check"
cat >"$tmp/root-check/id" <<'EOF'
#!/bin/sh
echo 0
EOF
cat >"$tmp/root-check/stat" <<'EOF'
#!/bin/sh
echo '1234 600'
EOF
chmod 700 "$tmp/root-check/id" "$tmp/root-check/stat"
if PATH="$tmp/root-check:$tmp/bin:$PATH" sh "$root/scripts/pm2-snapshot.sh" "$tmp/pm2-homes.conf" "$tmp/run/pm2.json" 2>/dev/null; then
	echo "root-run helper accepted an unowned config" >&2
	exit 1
fi
cmp "$tmp/previous.json" "$tmp/run/pm2.json"
