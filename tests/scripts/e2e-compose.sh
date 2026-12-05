#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd -P)
for tool in docker curl jq ssh ssh-keygen go; do
	command -v "$tool" >/dev/null 2>&1 || { echo "e2e-compose requires $tool" >&2; exit 2; }
done
docker compose version >/dev/null

tmp=$(mktemp -d)
project="homelabdock-e2e-$$"
port=0
git_restore_container="homelabdock-e2e-git-restore-$$"
mkdir -p "$tmp/data"
printf 'seeded before Client startup\n' >"$tmp/cn.log"
printf 'seeded before Client startup\n' >"$tmp/us.log"
: >"$tmp/client_known_hosts"
chmod 0711 "$tmp"
export HOMELABDOCK_E2E_DATA_DIR="$tmp/data"
export COMPOSE_PROJECT_NAME=$project
export COMPOSE_FILE="$root/deploy/e2e.compose.yml:$root/deploy/e2e.backup.compose.yml"
compose() { docker compose --project-name "$project" --file "$root/deploy/e2e.compose.yml" --file "$root/deploy/e2e.backup.compose.yml" --env-file "$tmp/e2e.env" "$@"; }
refresh_server_url() {
	port=${1##*:}
	base="http://127.0.0.1:$port"
	export HOMELABDOCK_SERVER=$base
}
cleanup() {
	status=$?
	docker rm --force "$git_restore_container" >/dev/null 2>&1 || true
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
HOMELABDOCK_E2E_CN_LOG=$tmp/cn.log
HOMELABDOCK_E2E_US_LOG=$tmp/us.log
HOMELABDOCK_E2E_OPERATOR_KEY=$tmp/operator
HOMELABDOCK_E2E_CLIENT_KNOWN_HOSTS=$tmp/client_known_hosts
EOF
go build -o "$tmp/labctl" "$root/cmd/labctl"

compose up --detach --build git-remote-init server ssh-test-a ssh-test-b sample-web
ssh_test_a_key=
ssh_test_b_key=
for _ in $(seq 1 30); do
	ssh_test_a_key=$(compose exec --no-TTY ssh-test-a cat /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null | awk '{print $1 " " $2}')
	ssh_test_b_key=$(compose exec --no-TTY ssh-test-b cat /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null | awk '{print $1 " " $2}')
	[ -n "$ssh_test_a_key" ] && [ -n "$ssh_test_b_key" ] && break
	sleep 1
done
[ -n "$ssh_test_a_key" ] && [ -n "$ssh_test_b_key" ] || { echo "Compose SSH host keys were not generated" >&2; exit 1; }
printf 'ssh-test-a %s\nssh-test-b %s\n' "$ssh_test_a_key" "$ssh_test_b_key" >"$tmp/client_known_hosts"
chmod 0644 "$tmp/client_known_hosts"
mapped_port=$(compose port server 8080)
refresh_server_url "$mapped_port"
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
workspace_ssh() {
	ssh -F /dev/null -p 2222 -i "$tmp/operator" -o IdentitiesOnly=yes \
		-o "UserKnownHostsFile=$tmp/known_hosts" -o StrictHostKeyChecking=yes \
		-o HostKeyAlias=homelabdock-workspace homelabdock@127.0.0.1 "$@" || {
			status=$?
			compose exec --no-TTY server ls -ldn / /data /data/workspace /data/credentials >&2 || true
			compose exec --no-TTY server ls -ln /data/credentials >&2 || true
			compose exec --no-TTY server ssh-keygen -lf /data/credentials/admin_authorized_keys >&2 || true
			ssh-keygen -lf "$tmp/operator.pub" >&2 || true
			compose logs --no-color server >&2 || true
			return "$status"
		}
}

compose build client-cn client-us
compose up --detach client-cn client-us
node_ready() {
	curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/nodes" |
		jq -e '[.nodes[] | select(.connected)] | map(.name) | sort | . == ["e2e-cn", "e2e-us"]' >/dev/null
}
node_disconnected() {
	curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/nodes" |
		jq -e '[.nodes[] | select(.name == "e2e-cn" and .connected == false)] | length == 1' >/dev/null
}
network_log_replayed() {
	curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/logs?host=e2e-cn&q=$network_marker&limit=10" |
		jq -e --arg marker "$network_marker" '[(.logs // [])[] | select(.message == $marker)] | length == 1' >/dev/null
}
ready=0
for _ in $(seq 1 90); do
	if node_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "both Compose Clients did not connect" >&2; exit 1; }
curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/nodes" | jq -e '[.nodes[] | select(.name == "e2e-cn" or .name == "e2e-us") | select((.features // []) | index("terminal_pty_v1") != null)] | length == 2' >/dev/null || { echo "Compose Clients did not negotiate strict terminal SSH access" >&2; exit 1; }

workspace_key=$(compose exec --no-TTY server cat /data/credentials/workspace_ssh_host_ed25519_key.pub | awk '{print $1 " " $2}')
printf 'homelabdock-workspace %s\n' "$workspace_key" >>"$tmp/known_hosts"
workspace_status=$(workspace_ssh labctl status --json)
printf '%s\n' "$workspace_status" | jq -e '[.hosts[].name] | sort == ["e2e-cn", "e2e-us"]' >/dev/null || {
	echo "administrative SSH workspace could not query live HomeLabDock status" >&2
	exit 1
}
admin_token=$(curl --silent --fail -H "Authorization: Bearer $admin_token" -H "Origin: $base" -H 'Content-Type: application/json' \
	--data "{\"current_token\":\"$admin_token\"}" "$base/api/settings/admin-token" | jq -er '.token')
export HOMELABDOCK_ADMIN_TOKEN=$admin_token
workspace_ssh labctl status --json | jq -e '[.hosts[].name] | sort == ["e2e-cn", "e2e-us"]' >/dev/null || {
	echo "workspace SSH did not pick up the rotated administrator token" >&2
	exit 1
}
workspace_ssh labctl hosts --json | jq -e '[.nodes[].name] | sort == ["e2e-cn", "e2e-us"]' >/dev/null || {
	echo "labctl hosts did not show all declared hosts" >&2
	exit 1
}
workspace_ssh labctl secrets init >/dev/null
workspace_ssh 'set -eu; temp=/tmp/homelabdock-sops-e2e.yaml; target=secrets/acceptance.sops.yaml; trap '\''rm -f "$temp" "$target"'\'' EXIT; printf "token: acceptance-placeholder\n" >"$temp"; sops --encrypt --filename-override "$PWD/$target" "$temp" >"$target"; grep -q "ENC\[AES256_GCM," "$target"; sops --decrypt "$target" | grep -q "token: acceptance-placeholder"' || {
	echo "workspace SSH could not encrypt/decrypt with its private age identity" >&2
	exit 1
}

checks_ready() {
	curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/healthchecks?service_id=sample-web" |
		jq -e '[(.checks // [])[] | select(.state == "healthy") | .probe_node] | unique | sort | . == ["e2e-cn", "e2e-us"]' >/dev/null
}
ready=0
for _ in $(seq 1 90); do
	if checks_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "sample service did not pass health checks from both Clients" >&2; exit 1; }

before_refresh=$(curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/healthchecks?service_id=sample-web" |
	jq -er '[.checks[] | select(.probe_node == "e2e-cn") | .checked_at] | max')
refresh_result=$("$tmp/labctl" refresh --json e2e-cn)
printf '%s\n' "$refresh_result" | jq -e '.status == "accepted" and .node_id != ""' >/dev/null
refreshed=0
for _ in $(seq 1 30); do
	checked_at=$(curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/healthchecks?service_id=sample-web" |
		jq -er '[.checks[] | select(.probe_node == "e2e-cn") | .checked_at] | max')
	if [ "$checked_at" != "$before_refresh" ]; then refreshed=1; break; fi
	sleep 1
done
[ "$refreshed" -eq 1 ] || { echo "labctl refresh was accepted but the Client did not publish a fresh health result" >&2; exit 1; }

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

offline_marker="offline-queue-$(date +%s)-$$"
cursor_ready=0
for _ in $(seq 1 30); do
	if compose exec --no-TTY client-cn grep -F '"/e2e.log"' /data/log-cursors.json >/dev/null 2>&1; then cursor_ready=1; break; fi
	sleep 1
done
[ "$cursor_ready" -eq 1 ] || { echo "Client did not initialize the configured log cursor" >&2; exit 1; }
compose stop server
sample_id=$(compose ps -q sample-web)
[ -n "$sample_id" ] && [ "$(docker inspect --format '{{.State.Running}}' "$sample_id")" = true ] || {
	echo "managed sample service stopped with the HomeLabDock Server" >&2
	exit 1
}
compose exec --no-TTY client-us wget -qO- http://sample-web/ | grep -q '<title>Welcome to nginx!</title>' || {
	echo "managed sample service was unavailable while the HomeLabDock Server was offline" >&2
	exit 1
}
printf '%s\n' "$offline_marker" >>"$tmp/cn.log"
compose restart client-cn
queued=0
for _ in $(seq 1 30); do
	if compose exec --no-TTY client-cn grep -F "$offline_marker" /data/logs.queue.jsonl >/dev/null 2>&1; then queued=1; break; fi
	sleep 1
done
[ "$queued" -eq 1 ] || {
	echo "Client did not buffer logs while the Server was offline" >&2
	compose exec --no-TTY client-cn sh -c 'env | grep HOMELABDOCK_LOG_FILES; ls -la /data; ls -l /e2e.log; cat /e2e.log; cat /data/log-cursors.json 2>/dev/null; tail -n 5 /data/logs.queue.jsonl 2>/dev/null' >&2 || true
	compose logs --no-color client-cn server >&2 || true
	exit 1
}
compose start server
refresh_server_url "$(compose port server 8080)"
ready=0
for _ in $(seq 1 90); do
	if curl --silent --fail "$base/healthz" >/dev/null && node_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || {
	echo "Client did not reconnect after short Server outage" >&2
	curl --silent -H "Authorization: Bearer $admin_token" "$base/api/nodes" >&2 || true
	compose logs --no-color client-cn server >&2 || true
	exit 1
}
logs_replayed() {
	curl --silent --fail -H "Authorization: Bearer $admin_token" "$base/api/logs?host=e2e-cn&q=$offline_marker&limit=10" |
		jq -e --arg marker "$offline_marker" '[(.logs // [])[] | select(.message == $marker)] | length == 1' >/dev/null
}
ready=0
for _ in $(seq 1 90); do
	if logs_replayed; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "offline Client log was not durably replayed after reconnect" >&2; exit 1; }
workspace_logs=$(workspace_ssh labctl logs --host e2e-cn --q "$offline_marker" --since 1h --json)
printf '%s\n' "$workspace_logs" | jq -e --arg marker "$offline_marker" '[(.logs // [])[] | select(.message == $marker)] | length == 1' >/dev/null || {
	echo "administrative SSH workspace could not query historical HomeLabDock logs" >&2
	exit 1
}

network_marker="network-queue-$(date +%s)-$$"
client_cn_container=$(compose ps -q client-cn)
client_network=$(docker inspect --format '{{range $name, $network := .NetworkSettings.Networks}}{{$name}}{{end}}' "$client_cn_container")
[ -n "$client_network" ] || { echo "could not identify the Client's Compose network" >&2; exit 1; }
docker network disconnect "$client_network" "$client_cn_container"
printf '%s\n' "$network_marker" >>"$tmp/cn.log"
ready=0
for _ in $(seq 1 120); do
	if node_disconnected; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || {
	echo "isolated Client was not represented as disconnected" >&2
	compose logs --no-color client-cn server >&2 || true
	exit 1
}
[ "$(docker inspect --format '{{.State.Running}}' "$client_cn_container")" = true ] || {
	echo "network isolation unexpectedly stopped the Client process" >&2
	exit 1
}
compose exec --no-TTY client-us wget -qO- http://sample-web/ | grep -q '<title>Welcome to nginx!</title>' || {
	echo "managed service was unavailable to the connected Client during peer isolation" >&2
	exit 1
}
queued=0
for _ in $(seq 1 30); do
	if compose exec --no-TTY client-cn grep -F "$network_marker" /data/logs.queue.jsonl >/dev/null 2>&1; then queued=1; break; fi
	sleep 1
done
[ "$queued" -eq 1 ] || { echo "network-isolated Client did not buffer logs" >&2; exit 1; }
[ "$(docker inspect --format '{{.State.Running}}' "$client_cn_container")" = true ] || {
	echo "offline log buffering unexpectedly stopped the Client process" >&2
	exit 1
}
docker network connect "$client_network" "$client_cn_container"
ready=0
for _ in $(seq 1 90); do
	if node_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "network-isolated Client did not reconnect" >&2; exit 1; }
ready=0
for _ in $(seq 1 90); do
	if network_log_replayed; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "network-isolated Client log was not replayed" >&2; exit 1; }

compose stop client-cn
ready=0
for _ in $(seq 1 30); do
	if node_disconnected; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "disconnected Client was not represented as disconnected" >&2; exit 1; }
compose start client-cn
ready=0
for _ in $(seq 1 90); do
	if node_ready; then ready=1; break; fi
	sleep 1
done
[ "$ready" -eq 1 ] || { echo "restarted Client did not reconnect" >&2; exit 1; }

HOMELABDOCK_BACKUP_DATA_DIR="$tmp/data" sh "$root/scripts/backup.sh" "$tmp/server-backup.tar.gz"
docker run --rm --user 0:0 --network none -v "$tmp/data:/data" --entrypoint sh homelabdock/server:e2e \
	-ec 'printf "created after backup\n" > /data/restore-sentinel'
HOMELABDOCK_BACKUP_DATA_DIR="$tmp/data" sh "$root/scripts/restore.sh" "$tmp/server-backup.tar.gz"
refresh_server_url "$(compose port server 8080)"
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

workspace_ssh labctl sync run >/dev/null
git_synced=0
for _ in $(seq 1 90); do
	if workspace_ssh labctl sync status --json 2>/dev/null | jq -e '.local_revision != "" and .local_revision == .remote_revision and .pending_changes == false and .conflict == false and .syncing == false and (.error // "") == ""' >/dev/null; then
		git_synced=1
		break
	fi
	sleep 1
done
[ "$git_synced" -eq 1 ] || {
	echo "declared workspace did not synchronize to the independent Git remote" >&2
	workspace_ssh labctl sync status --json >&2 || true
	compose logs --no-color server >&2 || true
	exit 1
}

git_restore_data="$tmp/git-only-restore-data"
mkdir "$git_restore_data"
docker run --rm --user 0:0 --network none -v "$git_restore_data:/data" --entrypoint chown homelabdock/server:e2e -R 10001:10001 /data
restore_admin_token=$(od -An -N32 -tx1 /dev/urandom | tr -d '[:space:]')
docker run --detach --name "$git_restore_container" --network "$client_network" \
	--mount "type=bind,src=$git_restore_data,dst=/data" \
	--mount "type=volume,src=${project}_e2e-git-remote,dst=/git,readonly" \
	-e HOMELABDOCK_ADDR=:8080 -e HOMELABDOCK_DATA_DIR=/data \
	-e HOMELABDOCK_ADMIN_TOKEN="$restore_admin_token" -e HOMELABDOCK_COOKIE_SECURE=false \
	-e HOMELABDOCK_GIT_REMOTE=file:///git/e2e-git-remote.git -e HOMELABDOCK_GIT_BRANCH=main \
	homelabdock/server:e2e >/dev/null
restored_from_git=0
for _ in $(seq 1 90); do
	if docker exec "$git_restore_container" labctl inventory --path /data/workspace --json 2>/dev/null |
		jq -e '([.hosts[].id] | sort == ["e2e-cn", "e2e-us"]) and ([.services[].id] == ["sample-web"])' >/dev/null; then
		restored_from_git=1
		break
	fi
	sleep 1
done
[ "$restored_from_git" -eq 1 ] || {
	echo "fresh Server did not restore declared inventory from the independent Git remote" >&2
	docker logs "$git_restore_container" >&2 || true
	exit 1
}
docker rm --force "$git_restore_container" >/dev/null
git_restore_container=""

echo "Compose e2e passed: two Clients online, health checks healthy from both vantage points, admin SSH queried live status and historical logs, labctl triggered and verified an immediate health refresh, SSH/SCP verified through both reverse streams, a managed service remained available during Server and Client network outages, offline logs were buffered and replayed after reconnection, Client disconnection and recovery were visible, full Server backup/restore recovered the workspace and Client connections, and an empty fresh Server restored declared inventory from an independent Git remote."
