# HomeLabDock

Map, monitor, and manage your distributed homelab. Built for humans and AI agents.

HomeLabDock is a self-hosted connectivity and operations workspace for small homelabs. It keeps production services under their existing managers and exposes each host's normal OpenSSH endpoint through a Client-initiated, authenticated reverse tunnel.

> HomeLabDock includes reverse SSH access, observability, a Git-backed workspace, an authenticated browser terminal, and an optional OpenSSH service for the administrative workspace. See [runtime discovery](docs/discovery.md) for supported collectors and their limits.

## What works today

- Go Server, Client, and `labctl` binaries.
- Svelte 5 and TypeScript UI embedded into the Server binary.
- SQLite with WAL and numbered schema migrations.
- Administrator login with HTTP-only, SameSite session cookies.
- Per-host, name-scoped, single-use enrollment token with a 30-minute expiry; persistent Client token is stored as a hash by the Server and saved with mode `0600` by the Client.
- Authenticated in-place Client credential rotation. A requested Client stages its replacement locally and retries safely if the Server's acknowledgement is lost; revocation remains available for immediate access removal.
- Outbound Client WebSocket with protocol negotiation, yamux stream multiplexing, reconnect backoff, and bounded concurrency.
- HTTP(S) telemetry collection runs independently of the WebSocket; existing enrolled Clients can upload observations, discovery, health checks, and queued logs while persistent WebSocket transport is unavailable. SSH still requires WebSocket.
- Standard SSH byte-stream relay to the Client's configured endpoint and port only. SSH encryption and host keys remain end-to-end.
- `labctl` commands for SSH, hosts, services, status, topology, inventory, logs, sync, and enrollment tokens. During a Server outage, `labctl hosts --offline --path <repo>` reads the most recent committed host snapshot.
- Optional Docker Engine API, systemd unit, and PM2 process discovery can run together; observations remain separate candidates and do not rewrite declared inventory. The Docker socket is required for Docker discovery; systemd and PM2 work through native Client access or sanitized host snapshots. PM2 reports restart/start metadata and bounded CPU/memory samples when `jlist` provides them; systemd reports restart counts and bounded cgroup CPU/memory samples when properties are available. Partial observations remain available when another configured collector fails. See [discovery details](docs/discovery.md).
- Optional FRP client/server config candidates from explicitly mounted TOML, YAML, or JSON files. Proxy metadata is extracted without persisting auth fields; a config candidate does not imply an active tunnel. See [discovery details](docs/discovery.md).
- Optional aggregated Linux `/proc/net` TCP/UDP socket observations in host details and runtime `connections.json`, with bounded best-effort process-name attribution from socket inodes; the topology can correlate fresh TCP sockets to unique declared service ports when destination host IPs are explicitly inventoried. These edges are unverified, ephemeral, bounded, and never written to inventory or Git. See [discovery details](docs/discovery.md).
- Host CPU, memory, load, uptime, network counters, and Linux `/proc/diskstats` read/write counters uploaded over authenticated HTTPS; minute-bucket SQLite history with configurable retention (30 days by default). The UI derives disk throughput only from valid adjacent samples. The first CPU sample is correctly unknown until a second counter sample. Optional filesystem capacity metrics use an explicitly configured mount root. See [host metrics](docs/metrics.md) for counter and device-layer limits.
- Persistent offline queues for host metrics, Docker/systemd/PM2/process service metrics, and logs; each defaults to 8 MiB, drops oldest complete records at its bound, and reports drops after reconnect.
- Optional incremental collection of explicitly mounted files, PM2 output/error files, Docker stdout/stderr, and systemd journal entries; bounded offline queue, authenticated HTTPS batches, durable daily JSONL segments, SQLite offset index, Zstandard compression for closed segments, configurable retention (30 days by default), searchable log view, and filtered time-range JSONL export streamed from disk.
- Declared hosts, services, and connections in validated YAML workspace files; atomic inventory editing in the UI with explicit separation from observed Client connections and metrics.
- Authenticated HTTP/HTTPS/TCP/ICMP, exact process-presence, local Docker Compose, and operator-configured command health checks; per-probe results distinguish service reachability from host tunnel status. ICMP requires the Client's `ping` utility and permitted ping sockets; unavailable probes report unknown. Custom commands run as the Client OS user with a sanitized environment, bounded timeout, and no output capture.
- Operations view for maintaining `active/`, `runbooks/`, and `decisions/` Markdown in the Git-backed infrastructure workspace. Documents with an explicit `Affected:` line link from host and service details by stable ID or declared name. See [operational knowledge](docs/operations.md).
- Local Git workspace, optional private SSH remote sync, safe fast-forward import, divergence reporting, staged secret scanning, and a Git status/sync UI with `labctl sync status|run`.
- Live connection inventory with accurate offline / unknown state and an interactive Svelte Flow topology using the MIT-licensed [xianii-theme](https://github.com/Nigh/xianii-theme). The graph supports pan, zoom, minimap, host groups, declared/observed filters, Docker candidate discovery (up to 100), relationship type filters, node/edge details, and browser-local manual layout.
- Topology semantics and current discovery limits are documented in [docs/topology.md](docs/topology.md).
- Docker build targets for Server, Client, and `labctl`; Compose examples; multi-architecture release workflow.

## Architecture

```mermaid
flowchart LR
  Ops[Operator or AI agent] -->|HTTPS / WSS + admin auth| Edge[Cloudflare Tunnel]
  Edge --> Server[HomeLabDock Server\nGo · SQLite · embedded Svelte]
  Server <-->|Client-initiated WSS\nyamux streams| Client[HomeLabDock Client]
  Client -->|Configured SSH endpoint only| SSH[Host OpenSSH server]
  Ops -->|labctl ProxyCommand\nend-to-end SSH| Server
```

The tunnel forwards encrypted SSH bytes. HomeLabDock does not receive the SSH private key, SSH password, or plaintext shell traffic. A broken Server or tunnel closes active SSH sessions; use `tmux` on hosts when a task must survive operator-network interruption. Existing services continue running when HomeLabDock is unavailable.

## Quick start: local development

Requirements: Go 1.25+, Node.js 24+, npm, and an OpenSSH server reachable from the Client.

For a local two-Client Docker environment with isolated SSH endpoints, a sample HTTP service, and a local Git remote, see [the Docker acceptance guide](docs/e2e.md).

```sh
# Build the UI first; the static bundle is embedded in the Server binary.
cd web && npm ci && npm run build && cd ..

# Generate a 256-bit administrator token, then set it in your shell.
go run ./cmd/labctl generate-token
export HOMELABDOCK_ADMIN_TOKEN='paste-the-generated-token-here'
export HOMELABDOCK_ADDR='127.0.0.1:8080'
export HOMELABDOCK_DATA_DIR='./data'
export HOMELABDOCK_COOKIE_SECURE='false' # local HTTP only

go run ./cmd/server
```

Open `http://127.0.0.1:8080`, sign in with the administrator token, and choose **Enroll host**. The returned token is scoped to that host name and can be consumed once within 30 minutes. Start a Client in another terminal:

```sh
export HOMELABDOCK_SERVER='http://127.0.0.1:8080'
export HOMELABDOCK_NODE_NAME='lab-host'
export HOMELABDOCK_ENROLLMENT_TOKEN='paste-the-one-time-host-token-here'
export HOMELABDOCK_SSH_TARGET='127.0.0.1:22'
export HOMELABDOCK_DATA_DIR='./client-data'
go run ./cmd/client
```

When the Client connects, it replaces its enrollment token with an independent persistent credential in `client-data/identity.json`. Keep this directory private and persistent. Configure OpenSSH to use the reverse stream:

```sh
export HOMELABDOCK_ADMIN_TOKEN='paste-the-generated-token-here'
go run ./cmd/labctl ssh-config --user ops >> ~/.ssh/config
ssh lab-host
```

`ssh-config` emits `StrictHostKeyChecking yes` and `HostKeyAlias <node>`. Add each destination's verified host key to `known_hosts` through a trusted path before first use. The relay does not disable host-key verification. `scp` and SFTP-based `rsync` use the same OpenSSH ProxyCommand.

## Docker deployment

For production deployments, use the image-only manifests `deploy/server.host.compose.yml` and `deploy/client.host.compose.yml`. Prefer pulling a fixed image tag from Docker Hub when reachable; otherwise build for the target architecture on a workstation/build host and transfer with `docker save`/`docker load`. Never build on a deployment host. Runtime configuration is supplied through private environment files, not baked into images.

See the [deployment guide](docs/deployment.md) for image tags and transfers, private environment files, per-host enrollment, Cloudflare Access, updates, and recovery. The image-only Compose files accept repository names through `HOMELABDOCK_SERVER_IMAGE` and `HOMELABDOCK_CLIENT_IMAGE` and a fixed tag through `HOMELABDOCK_VERSION`.

The root `docker-compose.yml` and `deploy/client.compose.yml` remain source-build examples for development and constrained deployments. They persist data under `./data` and do not publish the Server port. Do not expose Server port 8080 directly to the public Internet.

For DSM-specific Container Manager availability, ACL permissions, and collector limitations, see the [Synology notes](docs/synology.md). Compose CLI versions and SSH listener ports are covered in the common [deployment guide](docs/deployment.md). The standard Client uses host networking and mounts `/proc` read-only; it does not mount the Docker socket, host PID namespace, or host root. Docker socket access is highly privileged even when its filesystem mount is read-only.

### Cloudflare Access

The Client and `labctl` can send Cloudflare Access service-token headers when both `HOMELABDOCK_ACCESS_CLIENT_ID` and `HOMELABDOCK_ACCESS_CLIENT_SECRET` are set. Keep these credentials outside Git. The operator still authenticates separately with the HomeLabDock administrator token or session cookie. Cloudflare Tunnel proxies HTTPS/WSS; it does not create a raw public TCP/22 endpoint. Configure Cloudflare Access policies for both the browser and service-token Client/CLI traffic.

The optional administrative workspace SSH listener uses a separate OpenSSH host key and `authorized_keys` file; it never reuses managed-host credentials. Its trusted shell can run `labctl` against the local Server for live status, historical logs, and managed-host SSH aliases. See [workspace SSH](docs/ssh-workspace.md) for Cloudflare Access and direct LAN setup.

## Client and Server configuration

| Variable | Component | Required | Purpose |
| --- | --- | --- | --- |
| `HOMELABDOCK_ADDR` | Server | no | Listen address; default `:8080`. |
| `HOMELABDOCK_DATA_DIR` | Server | no | Persistent directory; default `./data`. |
| `HOMELABDOCK_ADMIN_TOKEN` | Server initial setup, `labctl` | Server only before first start | Initial administrator token, at least 32 characters. The Server persists its active token in `/data/config/admin-token.json`; after initialization this file takes precedence and must be included in Server data backups. `labctl` still needs the active token in its environment. |
| `HOMELABDOCK_COOKIE_SECURE` | Server | no | Secure cookie flag; default `true`, set `false` only for local HTTP development. |
| `HOMELABDOCK_LOG_QUOTA_BYTES` | Server | no | Maximum log segment storage, including compressed files; default 10 GiB, minimum 1 MiB. |
| `HOMELABDOCK_LOG_RETENTION_DAYS` | Server | no | Log retention; default 30 days, allowed range 1–3650 days. |
| `HOMELABDOCK_LOG_MAINTENANCE_INTERVAL` | Server | no | Log segment compaction and retention interval; default `1h`, allowed range `1m`–`24h`. |
| `HOMELABDOCK_METRIC_RETENTION_DAYS` | Server | no | Metric retention; default 30 days, allowed range 1–3650 days. |
| `HOMELABDOCK_GIT_REMOTE` | Server | no | Optional infrastructure Git SSH remote. Use a repository-scoped Deploy Key; leave empty to keep a local-only Git workspace. A saved Settings value overrides this at startup. |
| `HOMELABDOCK_GIT_BRANCH` | Server | no | Workspace branch; default `main`. A saved Settings value overrides this at startup. |
| `HOMELABDOCK_GIT_SSH_KEY` | Server | no | Deploy Key private-key path; default `/data/credentials/github_deploy_key`; mode must be `0600` or stricter. |
| `HOMELABDOCK_GIT_KNOWN_HOSTS` | Server | no | Pre-verified Git SSH host keys; default `/data/credentials/github_known_hosts`. Host keys are checked strictly. |
| `HOMELABDOCK_SERVER` | Client, `labctl` | yes | Server base URL using `https://` in production or `http://` locally. |
| `HOMELABDOCK_NODE_NAME` | Client | yes | Stable enrolled display name. |
| `HOMELABDOCK_ENROLLMENT_TOKEN` | Client first start | first start only | One-time, host-scoped credential from the UI. |
| `HOMELABDOCK_NODE_TOKEN` | Client | no | Bootstrap credential override, used only before `/data/identity.json` exists. The persisted identity takes precedence so a rotated token survives restarts. |
| `HOMELABDOCK_SSH_TARGET` | Client | no | Fixed TCP endpoint; default `127.0.0.1:22`. Requested ports must match this configured port. |
| `HOMELABDOCK_TERMINAL_IDENTITY` | Server | no | Optional SSH private key for browser terminal sessions; file must be outside Git and mode `0600` or stricter. Interactive password auth also works when enabled on the host. |
| `HOMELABDOCK_TERMINAL_KNOWN_HOSTS` | Server | no | Verified OpenSSH known_hosts file; default `/data/workspace/access/known_hosts`. Strict checking stays enabled. |
| `HOMELABDOCK_ADMIN_SSH_KEYS` | Server | no | Authorized public key file for the optional workspace SSH service; default `/data/credentials/admin_authorized_keys`. Missing or empty disables the listener. |
| `HOMELABDOCK_ADMIN_SSH_PORT` | Server | no | Workspace SSH port; default `2222`, allowed range `1024`–`65535`. |
| `HOMELABDOCK_ACCESS_CLIENT_ID` | Client, `labctl` | no | Cloudflare Access service-token ID. |
| `HOMELABDOCK_ACCESS_CLIENT_SECRET` | Client, `labctl` | no | Cloudflare Access service-token secret. |
| `HOMELABDOCK_PROC_ROOT` | Client | no | Procfs root to sample; default `/proc`, use `/host/proc` for the Compose host mount. |
| `HOMELABDOCK_METRICS_INTERVAL` | Client | no | Upload period (minimum 1s); default `30s`. The Server stores one sample per minute for its configured metric retention period. |
| `HOMELABDOCK_MAX_STREAMS` | Client | no | Maximum concurrent SSH streams per node; default `32`, allowed range `1`–`256`. Server admission also permits up to 256 streams per node. |
| `HOMELABDOCK_RECONNECT_MIN` | Client | no | Initial reconnect delay; default `1s`, minimum `1s`. |
| `HOMELABDOCK_RECONNECT_MAX` | Client | no | Maximum exponential reconnect delay; default `30s`, maximum `5m`, and not below the minimum. Jitter adds up to 25%. |
| `HOMELABDOCK_HEARTBEAT_INTERVAL` | Client | no | yamux liveness probe interval; default `30s`, allowed range `5s`–`2m`. |
| `HOMELABDOCK_OFFLINE_QUEUE_MB` | Client | no | Per-queue disk limit for host metrics, service metrics, and logs; each defaults to `8 MiB`, allowed range `1`–`64 MiB`. Oldest records are dropped and reported after reconnect. |
| `HOMELABDOCK_UPLOAD_BATCH_SIZE` | Client | no | Maximum host-metric, service-metric, and log records per HTTP upload; default `128`, allowed range `1`–`128` (the Server protocol limit). |
| `HOMELABDOCK_LOG_FILES` | Client | no | Comma-separated file paths visible inside the container. The first scan begins at EOF; only later appended lines are collected. |
| `HOMELABDOCK_JOURNAL_LOGS` | Client | no | Set to `true` to collect incremental systemd journal entries with `journalctl`; intended for a native Linux Client with journal access. |
| `HOMELABDOCK_FILESYSTEM_ROOT` | Client | no | Mount root used for disk capacity metrics. Empty disables disk metrics; set to `/` for a native Client or to a narrow host mount path in Docker. |
| `HOMELABDOCK_DOCKER_SOCKET` | Client | no | Optional Unix socket path for container discovery and metrics; empty disables Docker discovery. Mounting the socket grants powerful access to the host Docker daemon. |
| `HOMELABDOCK_DOCKER_LOGS` | Client | no | Set to `false` to disable Docker stdout/stderr log uploads while retaining container discovery and metrics; defaults to `true` for compatibility when a Docker socket is configured. |
| `HOMELABDOCK_DOCKER_CONTROL` | Client | no | Explicitly set `true` with a configured Docker socket to let administrators start, stop and restart observed containers on this Client. Off by default. |
| `HOMELABDOCK_CADDYFILE` | Client | no | Absolute path to a readable Caddyfile for static `reverse_proxy` discovery. In Compose, mount only that file read-only and use the container path. |
| `HOMELABDOCK_SYSTEMD_DISCOVERY` | Client | no | Set to `true` to collect system service units. Requires `systemctl` and access to the host system bus; disabled by default. |
| `HOMELABDOCK_SYSTEMD_USER_DISCOVERY` | Client | no | Set to `true` to also collect the Client process user's systemd units with `systemctl --user`. Requires that user's system bus. For other users, use the root-owned host snapshot helper and `HOMELABDOCK_SYSTEMD_USER_SNAPSHOT`. |
| `HOMELABDOCK_SYSTEMD_SNAPSHOT` | Client | no | Read a fresh sanitized system-unit snapshot written by `scripts/systemd-system-snapshot.sh`; use this for Docker Clients without host system-bus access. |
| `HOMELABDOCK_SYSTEMD_USER_SNAPSHOT` | Client | no | Read a fresh sanitized snapshot written by `scripts/systemd-user-snapshot.sh` for explicitly configured host accounts; alternative for Docker Clients that cannot access other user managers directly. |
| `HOMELABDOCK_PM2_HOMES` | Client | no | Comma-separated PM2_HOME paths to query with `pm2 jlist`; enables PM2 discovery. Requires `pm2` on PATH and access to each PM2 daemon socket. Set `HOMELABDOCK_PM2_LOGS=true` to also read each home's output/error logs. |
| `HOMELABDOCK_PM2_SNAPSHOT` | Client | no | Read a fresh sanitized PM2 snapshot written by `scripts/pm2-snapshot.sh`; alternative for the Docker Client or multiple PM2 users. Do not set together with `HOMELABDOCK_PM2_HOMES`; set `HOMELABDOCK_PM2_LOGS=true` to read reported PM2 logs. |
| `HOMELABDOCK_PM2_LOGS` | Client | no | Set to `false` to disable PM2 stdout/stderr log uploads while retaining PM2 service discovery; defaults to `true` for compatibility when PM2 discovery is configured. |
| `HOMELABDOCK_PROCESS_NAMES` | Client | no | Comma-separated exact Linux process `comm` names (up to 32, each 1–15 safe ASCII characters) for optional standalone-process candidates, aggregate RSS samples, and process start times. |
| `HOMELABDOCK_FRP_CONFIGS` | Client | no | Comma-separated, explicitly mounted FRP INI, TOML, YAML, or JSON config paths; can run alongside Docker/systemd/PM2 discovery. Credentials are ignored. INI is deprecated upstream; include expansion is not supported. |
| `HOMELABDOCK_NETWORK_DISCOVERY` | Client | no | Set to `true` to collect aggregated TCP/UDP observations from the configured procfs root; disabled by default because destination IPs are sensitive. |

### Discovery

**Hosts:** The dashboard groups services and resource samples by server. Filter by Docker or PM2, or switch to Domains to trace a declared endpoint, reverse proxy, FRP rule, Docker label or Caddyfile upstream. Configuration is not a reachability check. Ambiguous backends remain unresolved. Use Topology for dependencies. Upgrade the Server before Clients: older Servers reject unknown discovery fields.

**Container controls:** Enable only on trusted Clients. Administrators can interrupt any discovered container there, including the Client itself. Stop and restart require confirmation in the UI. Check Operations for the audit trail. See [security](docs/security.md) and [discovery](docs/discovery.md).

**Docker:** Mount `/var/run/docker.sock:/var/run/docker.sock` into the Client and set `HOMELABDOCK_DOCKER_SOCKET=/var/run/docker.sock`. The Client runs as UID 10001. If the socket is restricted to a host group, add its numeric GID as a supplementary group on the Client service: run `stat -c '%g' /var/run/docker.sock`, then set `group_add: ["<that-gid>"]`. Socket paths and permissions vary on Synology DSM.

Docker socket access effectively grants root-equivalent daemon control. A read-only filesystem mount does not make the Docker API read-only. Compose containers are matched from Compose labels and stable service/replica identity; standalone containers use a name-based candidate ID. The Client sends a fresh snapshot once per minute over authenticated HTTPS. Set `HOMELABDOCK_DOCKER_LOGS=false` to avoid uploading container logs; when enabled, Docker log collection starts from first observation and does not backfill old container logs.

**systemd:** Set `HOMELABDOCK_SYSTEMD_DISCOVERY=true` on a native Linux Client with `systemctl` and host system-bus access. For a Docker Client, use the read-only host snapshot helper in [systemd discovery](docs/discovery.md).

**PM2:** The stock Docker Client image has no Node.js/PM2 runtime or user PM2 sockets. Use the sanitized host-side snapshot helper in [PM2 discovery](docs/discovery.md). A native Client can set `HOMELABDOCK_PM2_HOMES=/home/alice/.pm2,/home/bob/.pm2` to query several PM2 daemons. Only names, namespaces, state, restart/start metadata, and PM2-reported CPU/memory are persisted, never process environment data.

PM2 output/error logs start at EOF on first observation and are collected incrementally afterward. Only paths resolving to regular files inside each configured `PM2_HOME/logs` are accepted. The standard Docker Compose Client does not mount the host system bus or PM2 sockets.

**Processes:** Set `HOMELABDOCK_PROCESS_NAMES=nginx,my-worker` to observe standalone Linux processes by exact `/proc/<pid>/comm` name. The Client aggregates RSS across matching PIDs, reports the earliest live PID start time, and samples CPU from process tick deltas after the first observation. It does not read command lines, environment, or executable paths. Linux truncates `comm` to 15 bytes, so selectors are limited to that length.

**FRP:** Set `HOMELABDOCK_FRP_CONFIGS=/host/etc/frp/frpc.toml,/host/etc/frp/frps.toml` and add read-only mounts for the exact paths you use. FRP proxy candidates show local and server endpoints as configuration evidence, not measured connectivity.

**Host sockets:** In the default host-network Client, set `HOMELABDOCK_NETWORK_DISCOVERY=true`. The Client reads the already mounted `/host/proc/net` tables and exposes remote IPs to authenticated administrators.

### Filesystem metrics and logs

To collect host filesystem metrics, mount a host filesystem read-only (for example `- /:/host/root:ro`) and set `HOMELABDOCK_FILESYSTEM_ROOT=/host/root`. This gives the Client read access to the mounted tree, so only enable it when appropriate.

To collect a host file, mount only that path read-only into the Client container and set `HOMELABDOCK_LOG_FILES` to its container path. For example, add `- /var/log/my-app/app.log:/host/logs/app.log:ro` under Client volumes and set `HOMELABDOCK_LOG_FILES=/host/logs/app.log`. Each complete line is limited to 64 KiB. The cursor is persisted under the Client data volume and tracks file identity to detect replacement.

For new systemd journal entries, set `HOMELABDOCK_JOURNAL_LOGS=true` on a native Client with `journalctl` and journal read access. Collection starts at the current head, and the journal cursor is persisted only after records enter the durable offline queue. The standard Alpine Docker Client image has neither `journalctl` nor host journal mounts. Use a native deployment or build an image with compatible tooling and explicitly provide journal access.

The offline log queue is capped at 8 MiB and drops oldest complete records when full. The Client reports dropped counts after successful reconnection. See [log collection details](docs/logs.md).

### CLI operations

`labctl` diagnostics go to stderr. `labctl dial <node> <port>` reserves stdout for the SSH byte stream and is intended for OpenSSH `ProxyCommand`. If the Server or Client disconnects, the SSH stream ends; it is not replayed.

Query logs from the terminal with `labctl logs --host cn-vps --service app --since 1h --q timeout --json`; use `--limit` and `--offset` for pagination. Text mode quotes messages so terminal control characters are not emitted raw.

Use `labctl status` for current host, service, discovery, and per-probe health state; `labctl topology` prints declared dependencies and live management links. Both commands support `--json` for automation. The live workspace also atomically exports recent audit events to `runtime/audit/events.json` for shell tools and AI agents; runtime data stays out of Git. During an outage, run `labctl status --offline --path <repo>` or `labctl topology --offline --path <repo>` against the latest committed snapshot; `labctl inventory --path <repo>` validates and prints declared YAML without requiring a Server or writing to the repository.

Use `labctl services [--host <name-or-id>]` to list declared services and observed runtime candidates, or `labctl service <stable-id>` to inspect one declared service, its health observations, and any matching runtime observation. Both commands accept `--json`; discovered candidates remain separate from declared inventory. Add `--offline --path <repo>` to read these views from the latest committed status snapshot while the Server is unavailable.

Run `labctl refresh cn-vps` to request an immediate host metrics, service discovery, and health-check cycle from an online Client. The command returns when the authenticated Client accepts the request; inspect `labctl status` for the resulting observations. It does not execute an arbitrary remote command.

## Storage and recovery

Create a consistent Server data backup and restore it with the scripts documented in [recovery](docs/recovery.md).

- Server database: `$HOMELABDOCK_DATA_DIR/HomeLabDock.db` (SQLite WAL).
- Server log segments and their SQLite index: `$HOMELABDOCK_DATA_DIR/logs/` (active daily JSONL, closed Zstandard-compressed segments, configurable retention, 10 GiB default quota).
- Declared workspace: `$HOMELABDOCK_DATA_DIR/workspace/` (`inventory/*.yaml`, generated `AGENTS.md`, host/config and operations directories). Current machine-readable state is atomically exported to `runtime/status/`; a compact daily snapshot is written under `snapshots/`.
- Age private identity: `$HOMELABDOCK_DATA_DIR/credentials/age-identity.txt` (outside Git, mode `0600`). Back it up separately and verify recovery.
- Client identity: `$HOMELABDOCK_DATA_DIR/identity.json` (atomic write, file mode `0600`).
- Back up the complete Server data directory while the Server is stopped or with a SQLite-aware backup process. Do not copy only the main `.db` file while WAL is active.
- Keep administrator, Cloudflare Access, and Client data-volume credentials out of Git.
- A Client disconnection marks its connection state offline/unknown; it does not prove the host or its services are down.

Git synchronization uses a local working tree as declared-state storage; SQLite is not the source of truth for declared inventory. When a remote is configured, the Server attempts sync at startup and every five minutes. Use the UI or `labctl sync run` for manual sync. See [Git setup and recovery](docs/git-sync.md).

Initialize an age identity and SOPS creation rule with `docker compose exec server labctl secrets init`. Status checks do not reveal the private identity. The Server image includes the maintained `sops` and `age` CLIs for use from the administrative SSH workspace.

The identity is stored at `$HOMELABDOCK_DATA_DIR/credentials/age-identity.txt`, outside Git. Use `labctl secrets export --output /recovery/age-identity.txt` to create a separate protected backup copy. The staged-file scanner allows SOPS ciphertext and blocks common plaintext credentials, but is heuristic and not exhaustive.

## Development and checks

```sh
make test       # Go unit/integration tests, backup/restore script check, and Svelte diagnostics
make vet        # go vet
make build      # frontend build + all Go binaries in bin/
make e2e-compose # two Client Compose acceptance: health checks, SSH, and SCP

docker build --target server -t homelabdock/server:dev .
docker build --target client -t homelabdock/client:dev .
```

The Go integration suite verifies authenticated registration, inventory authorization, half-close behavior, and restricted-port handling.

When Docker and OpenSSH client tools are available, it builds a temporary OpenSSH server, starts two independent Clients, and pins the SSH host key. It verifies both node aliases, browser terminal interaction and resize, rejection of an unknown host key, and SCP upload/download through `labctl dial`. If local `rsync` is installed, it also checks rsync in both directions. The test skips when Docker is unavailable.

`make e2e-compose` builds a Docker Compose stack with two Clients, two SSH endpoints, and an Nginx sample service. It checks:

- Client connections, health probes from both Clients, strict known-host SSH commands, and SCP transfers.
- Disconnect state, durable log queueing, reconnect, and log replay after isolating one Client.
- Service availability during a Server outage, followed by backup, a post-backup sentinel, restore, Client reconnect, health probes, and SSH recovery.

The command requires Docker Compose, Go, curl, jq, and OpenSSH client tools. It removes all containers, temporary keys, data, and project volumes on exit. Neither test replaces real cross-border network or Cloudflare Tunnel acceptance testing.

## Known limitations

- Topology shows declared host/service/connection relationships, observed Client-to-Server management links, and explicitly matched unverified TCP service paths. It supports browser-local manual layout, filtering, host groups, detail inspection, and up to 100 explicitly requested Docker, systemd, PM2, process, or FRP candidates. FRP candidates are configuration observations only.
- Host and Docker/systemd/PM2/process service charts cover one hour through one year, with at most 500 points per series. Docker resource history requires Engine socket access and samples at most 128 running containers per cycle with rotation. PM2 and systemd each sample at most 32 eligible services per manager per cycle with rotation.
- Declared service and connection health checks run from managed Clients every minute. Connection checks support HTTP, HTTPS, TCP, ICMP, and custom commands; service checks also support process-presence and Docker Compose. Custom commands run with the Client OS user’s permissions and access to its mounts. ICMP requires `ping` and permission to open ping sockets; unavailable probes report unknown. Docker Compose health checks run only on the service host through its local Engine socket. Results show probe host and freshness independently from Client tunnel state.
- Runtime status JSON refreshes every 30 seconds. One compact snapshot per UTC day is written, and inventory edits refresh that day’s snapshot. Daily Git snapshots omit ephemeral socket tuples; live runtime status includes them when enabled.
- Docker discovery requires access to the Docker socket. systemd discovery uses direct system-bus access or the validated read-only host snapshot; the optional current-user manager needs its own D-Bus session. PM2 discovery and log collection require explicit PM2_HOME paths and access to each daemon. PM2 homes are queried independently: an inaccessible daemon produces a partial collector error while reachable homes continue to provide observations and logs. Disk metrics require an explicit mount root.
- Log collection supports explicitly configured files, PM2 output/error files, Docker stdout/stderr through the Engine API, and opt-in incremental systemd journal reads. File, Docker, and PM2 sources start at their first cursor without backfilling history; journal collection starts at the current journal head.
- Docker log collection checks at most 32 containers and 128 records per pass, rotates through larger container lists, and rejects responses above 4 MiB without advancing that container’s cursor. Log maintenance runs hourly by default and can be configured from one minute to one day. Closed segments use independent Zstandard frames, so indexed records do not require decompression of a full day.
- The Logs view can tail records through an authenticated resumable Server-Sent Events stream and export matching host, service, text, and time-range records as streamed JSONL.
- The Git workspace and basic synchronization/conflict status are implemented. `labctl secrets init|status` provisions an age X25519 identity and SOPS creation rule; standard SOPS encryption/decryption is available in the administrative SSH workspace. An in-app secret editor is not implemented. Git scanning is heuristic and cannot detect arbitrary secret formats.
- Service history records first sightings, changes, and removals only after the matching runtime collector reports a complete successful scan. Legacy, failed, disabled, or truncated scans cannot infer absence. Docker, PM2, systemd, and explicitly configured native process candidates have separate CPU/memory history. Native process candidates require an exact configured `comm` selector and have no restart count.
- Operational Markdown editing is plain text and single-level under the three allowlisted directories; Markdown preview is not implemented. The Operations view shows a bounded audit trail of accepted/rejected logins, node lifecycle/credential actions, SSH tunnel lifecycle metadata, inventory and operational-file edits, settings changes, and Git sync requests.
- Settings shows effective retention, authentication, Git, workspace, and SOPS status. It can stage log/metric retention, log quota, and maintenance interval changes for the next restart. The saved policy is a private file under the Server data directory; reset returns to environment values. See [Settings](docs/settings.md).
- Browser sessions are in-memory and expire on Server restart. The initial administrator credential is supplied through the environment; use a secret manager or a permission-protected env file.
- The Client reconnects its control connection with exponential backoff, but active SSH streams terminate when their transport drops.
- Browser SSH terminal uses the Server's OpenSSH client and a verified `known_hosts` file, plus an optional server-side identity or interactive account password. It is limited to eight concurrent sessions; session metadata is audited, terminal bytes are not. Password authentication may be disabled by the host, and unknown host keys are rejected until verified keys are added to the workspace.
- The Client currently supports one SSH target per host, with a fixed port, and does not provide general TCP forwarding.
- Docker images can be built for amd64 and arm64. Actual NAS CPU/filesystem behavior and Cloudflare cross-border stability require deployment acceptance testing.

## License

HomeLabDock is MIT licensed. The vendored xianii theme tokens are under the separate MIT license in [`web/XIANII-THEME-LICENSE`](web/XIANII-THEME-LICENSE).
