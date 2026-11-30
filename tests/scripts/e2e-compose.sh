#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd -P)
for tool in docker curl jq ssh ssh-keygen go; do
	command -v "$tool" >/dev/null 2>&1 || { echo "e2e-compose requires $tool" >&2; exit 2; }
done
docker compose version >/dev/null

tmp=$(mktemp -d)
project="homelabdock-e2e-$$"
port=$((18000 + ($$ % 2000)))
mkdir -p "$tmp/data"
chmod 0711 "$tmp"
export HOMELABDOCK_E2E_DATA_DIR="$tmp/data"
export COMPOSE_PROJECT_NAME=$project
export COMPOSE_FILE="$root/deploy/e2e.compose.yml:$root/deploy/e2e.backup.compose.yml"
compose() { docker compose --project-name "$project" --file "$root/deploy/e2e.compose.yml" --file "$root/deploy/e2e.backup.compose.yml" --env-file "$tmp/e2e.env" "$@"; }
cleanup() {
	status=$?
	compose stop server >/dev/null 2>&1 || true
	docker run --rm --user 0:0 --network none -v "$tmp:/tmpdata" --entrypoint chown homelabdock/server:e2e -R "$(id -u):$(id -g)" /tmpdata >/dev/null 2>&1 || true
	compose down --volumes --remove-orphans >/dev/null 2>&1 || true
	rm -rf "$tmp"
	exit "$status"
}
trap cleanup EXIT HUP INT TERM

ssh-keygen -q -t ed25519 -N '' -f "$tmp/operator"
admin_token=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
public_key=$(cat "$tmp/operator.pub")
cat >"$tmp/e2e.env" <<EOF
HOMELABDOCK_ADMIN_TOKEN=$admin_token
HOMELABDOCK_E2E_HTTP_PORT=$port
HOMELABDOCK_E2E_DATA_DIR=$tmp/data
HOMELABDOCK_E2E_PUBLIC_KEY='$public_key'
HOMELABDOCK_E2E_ADMIN_PUBLIC_KEY='$public_key'
EOF
go build -o "$tmp/labctl" "$root/cmd/labctl"

compose up --detach --build git-remote-init server ssh-test-a ssh-test-b sample-web
base="http://127.0.0.1:$port"
ready=0
for _ in $(seq 1 90); do
	if curl --silent --fail "$base/healthz" >/dev/null; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "Compose Server did not become healthy" >&2; exit 1; }

cat >"$tmp/hosts.yaml" <<'EOF'
schema_version: 1
hosts:
  - id: e2e-cn
    name: e2e-cn
  - id: e2e-us
    name: e2e-us
EOF
cat >"$tmp/services.yaml" <<'EOF'
schema_version: 1
services:
  - id: sample-web
    name: Compose sample web
    host_id: e2e-cn
    type: web
    runtime: docker
    ports: [80]
    health_check:
      type: http
      target: http://sample-web/
      probe_host_ids: [e2e-cn, e2e-us]
EOF
for inventory in hosts services; do
	status=$(curl --silent --output /dev/null --write-out '%{http_code}' \
		-H "Authorization: Bearer $admin_token" -H 'Content-Type: application/yaml' \
		--data-binary "@$tmp/$inventory.yaml" -X PUT "$base/api/inventory/$inventory.yaml")
	[ "$status" = 204 ] || { echo "could not write $inventory inventory (HTTP $status)" >&2; exit 1; }
done

issue_token() {
	curl --silent --fail -H "Authorization: Bearer $admin_token" -H 'Content-Type: application/json' \
		--data "{\"node_name\":\"$1\"}" "$base/api/enrollment-tokens" | jq -er '.token'
}
cn_token=$(issue_token e2e-cn)
us_token=$(issue_token e2e-us)
printf 'HOMELABDOCK_E2E_CN_TOKEN=%s\nHOMELABDOCK_E2E_US_TOKEN=%s\n' "$cn_token" "$us_token" >>"$tmp/e2e.env"
set -a
. "$tmp/e2e.env"
set +a
export HOMELABDOCK_SERVER=$base HOMELABDOCK_ADMIN_TOKEN=$admin_token

ssh_node() {
	node=$1
	shift
	ssh -F /dev/null -i "$tmp/operator" -o IdentitiesOnly=yes \
		-o "UserKnownHostsFile=$tmp/known_hosts" -o StrictHostKeyChecking=yes \
		-o "HostKeyAlias=$node" -o "ProxyCommand=$tmp/labctl dial %h %p" "ops@$node" "$@"
}
scp_node() {
	node=$1 src=$2 dst=$3
	scp -F /dev/null -i "$tmp/operator" -o IdentitiesOnly=yes \
		-o "UserKnownHostsFile=$tmp/known_hosts" -o StrictHostKeyChecking=yes \
		-o "HostKeyAlias=$node" -o "ProxyCommand=$tmp/labctl dial %h %p" "$src" "$dst"
}

compose up --detach client-cn client-us
node_ready() {
	curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/nodes" |
		jq -e '[.nodes[] | select(.connected)] | map(.name) | sort | . == ["e2e-cn", "e2e-us"]' >/dev/null
}
ready=0
for _ in $(seq 1 90); do
	if node_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "both Compose Clients did not connect" >&2; exit 1; }

checks_ready() {
	curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/healthchecks?service_id=sample-web" |
		jq -e '[.checks[] | select(.state == "healthy") | .probe_node] | unique | sort | . == ["e2e-cn", "e2e-us"]' >/dev/null
}
ready=0
for _ in $(seq 1 90); do
	if checks_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "sample service did not pass health checks from both Clients" >&2; exit 1; }

for node in e2e-cn e2e-us; do
	service=ssh-test-a
	[ "$node" = e2e-cn ] || service=ssh-test-b
	key=$(compose exec --no-TTY "$service" cat /etc/ssh/ssh_host_ed25519_key.pub | awk '{print $1 " " $2}')
	printf '%s %s\n' "$node" "$key" >>"$tmp/known_hosts"
	ssh_node "$node" 'printf homelabdock-ssh-ok' | grep -Fx 'homelabdock-ssh-ok' >/dev/null
	printf 'file-transfer-%s\n' "$node" >"$tmp/$node.txt"
	scp_node "$node" "$tmp/$node.txt" "ops@$node:/tmp/$node.txt"
	ssh_node "$node" "cat /tmp/$node.txt" | grep -Fx "file-transfer-$node" >/dev/null
done

HOMELABDOCK_BACKUP_DATA_DIR="$tmp/data" sh "$root/scripts/backup.sh" "$tmp/server-backup.tar.gz"
docker run --rm --user 0:0 --network none -v "$tmp/data:/data" --entrypoint sh homelabdock/server:e2e \
	-ec 'printf "created after backup\n" > /data/restore-sentinel'
HOMELABDOCK_BACKUP_DATA_DIR="$tmp/data" sh "$root/scripts/restore.sh" "$tmp/server-backup.tar.gz"
[ ! -e "$tmp/data/restore-sentinel" ] || { echo "restore did not replace newer data" >&2; exit 1; }

ready=0
for _ in $(seq 1 90); do
	if curl --silent --fail "$base/healthz" >/dev/null && node_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "Clients did not reconnect after Server restore" >&2; exit 1; }
ready=0
for _ in $(seq 1 90); do
	if checks_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "health checks did not recover after Server restore" >&2; exit 1; }
ssh_node e2e-cn 'printf restored-ssh-ok' | grep -Fx 'restored-ssh-ok' >/dev/null

echo "Compose e2e passed: two Clients online, health checks healthy from both vantage points, SSH/SCP verified through both reverse streams, and Server backup/restore recovered the workspace and Client connections."
