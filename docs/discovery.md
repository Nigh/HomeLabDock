# Service discovery

Docker discovery is an optional Client collector. It reads Docker Engine API `/version` and negotiates an API version from v1.40 through v1.44, then uses the Unix socket for container, inspect, and stats requests. This supports older daemons down to API v1.40 and Docker Engine 29 daemons whose minimum API version is v1.44, according to the [Docker API version matrix](https://docs.docker.com/reference/api/engine/). It does not inspect environment variables, enter containers, or execute commands. It reports container name, image, state, health from Docker's status string, exposed private ports, Compose project/service labels, restart count, and start time; exited containers also report their exit code. Inspect metadata is fetched for at most 128 containers per cycle with at most eight concurrent requests, rotating through larger inventories. The snapshot marks this metadata as truncated while some containers remain outside the current batch. Inspect responses are bounded to 1 MiB and only the lifecycle fields are retained. For running containers it samples CPU and memory from the Engine stats API once per discovery cycle (normally one minute), with the same eight-worker, 30-second, and 128-container limits. If more containers are running, it rotates the sample window and marks resource metrics as truncated. A first CPU sample may be unavailable until Docker provides a prior CPU counter. Engine errors preserve service discovery while surfacing partial collector status.

Enable it by mounting the Docker socket into the Client and setting `HOMELABDOCK_DOCKER_SOCKET` to that in-container path:

```yaml
services:
  homelabdock-client:
    environment:
      HOMELABDOCK_DOCKER_SOCKET: /var/run/docker.sock
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
```

Docker stdout/stderr log collection also uses the Engine logs API and is controlled independently by `HOMELABDOCK_DOCKER_LOGS` (default `true` for compatibility; set `false` to keep container discovery and metrics while disabling log uploads). When enabled, the Client saves per-container timestamp cursors and recent record IDs in its data volume, and queues records before advancing cursors. First observation starts at the current time, so existing container log history is not imported. Each pass handles up to 32 containers and 128 records, rotating through larger lists; responses over 4 MiB are rejected without advancing that container. Unsupported log drivers report collection errors.

The socket provides powerful control of the Docker daemon even when mounted with a filesystem `:ro` flag. Only enable these collectors when that trust boundary is acceptable. Clients without the socket report `disabled`; an inaccessible socket reports an error. The UI retains and labels the last successful snapshot when a later collection fails. Snapshots upload once per minute over the authenticated HTTPS channel and replace the previous snapshot per host.

Docker, systemd, PM2, and configured process CPU/memory samples are stored separately from service state changes in minute buckets. A discovery snapshot contains at most 128 service metric samples; when collectors together observe more, a Client-side rotating cursor selects successive windows across the merged samples so a full Docker batch cannot permanently starve PM2, systemd, or process metrics. Individual collectors also rotate when their own runtime-specific sample limit is exceeded. The Client writes selected samples to a durable JSONL queue before upload and batches them over the authenticated `POST /api/node/service-metrics` endpoint. `HOMELABDOCK_UPLOAD_BATCH_SIZE` controls the maximum host-metric, service-metric, and log records per HTTP upload (default 128, allowed 1–128); the upper bound matches the Server protocol limit. Acknowledged rows are removed only after the Server commits them. Each queue uses the configured disk bound and drops the oldest complete records at capacity, reporting the count after reconnect; malformed JSONL rows are also counted and skipped to keep later rows moving. Server writes are idempotent per node, service, and minute; the shared metric retention period and bounded history queries control long-term storage. The authenticated `GET /api/service-metrics` endpoint requires `node_id`, `service_id`, and `from`, and accepts an optional `until` and `max_points` (1–1000). Host detail shows the latest sample and selectable history for one service at a time. Container memory usage subtracts the inactive file cache reported by Docker when available; CPU may exceed 100% on multi-core workloads.

Compose containers get a stable candidate identity from project, service, and replica labels. Standalone containers use a stable name identity; containers without names fall back to the Docker runtime ID. A redeploy of an unnamed standalone container can therefore appear as a new candidate. Observations are not silently converted into declared services or connections. Operators can compare them with `inventory/services.yaml` and add explicit declarations when appropriate.

## Guarded Docker and PM2 actions

The Host detail panel offers `start`, `stop`, and `restart` only for Docker containers or processes from configured direct PM2 homes, and only when the Client negotiated the matching capability. The Server and Client each require a fresh, healthy collector observation that uniquely identifies the service and confirms its current state. `start` is allowed for created, exited, or dead services; `stop` and `restart` are allowed only while running. Docker requests target the exact observed container ID; PM2 invokes the fixed `pm2` executable with the observed numeric process ID and configured `PM2_HOME`. PM2 snapshot mode, systemd, and native-process candidates are read-only. Actions do not edit declared inventory or accept arbitrary commands, and another action stays disabled until a later discovery observation arrives.

## Optional systemd discovery

Set `HOMELABDOCK_SYSTEMD_DISCOVERY=true` on a Linux Client to collect system service units from `systemctl list-units` and unit-file enablement from `systemctl list-unit-files`. Candidates include unit name, active/substate, description, and unit-file state (`enabled`, `disabled`, `static`, `masked`, and other systemd states) with a stable ID derived from the unit name. Set `HOMELABDOCK_SYSTEMD_USER_DISCOVERY=true` to also query the Client process user's manager; user services are labelled `user/<unit>` to distinguish them from system units. This requires an available D-Bus session for the Client's effective user. To observe other accounts while keeping the Docker Client unprivileged, use the root-owned host snapshot helper below. For up to 32 sampled units per manager each minute, HomeLabDock reads systemd's `NRestarts` property; for running units it also reads `CPUUsageNSec` and `MemoryCurrent`. Larger sets rotate between samples. CPU is the change in cumulative cgroup CPU time since the prior observation, expressed as percent of one logical CPU. CPU history starts after the second sample, and memory/CPU values can be unavailable on systems without the corresponding cgroup accounting. HomeLabDock reads unit metadata only and never reads unit file contents or runs service actions. Docker, systemd, and PM2 collectors can be enabled together; each configured collector contributes observations to the same bounded snapshot.

The Client must have `systemctl` installed and access to the host system bus for direct discovery. For Docker Clients, use the host-side read-only snapshot helper below. The default Docker Compose Client does not mount the host D-Bus socket; do not add that socket casually because it crosses a host control boundary. An inaccessible bus or missing `systemctl` is reported as a collector error rather than an empty successful inventory. The direct user collector only queries the Client process user's manager. It performs at most eight concurrent, five-second-bounded property queries and reports a partial collector error if sampled units cannot be inspected. Optional host socket observations are described below.

### System services with a Docker Client

The system snapshot helper performs only bounded, read-only queries against the host system manager and writes a sanitized snapshot. It requires `systemctl`, `timeout`, `jq`, and a root-owned timer; it never starts or changes a unit. The snapshot contains unit listing text and up to 32 rotating `NRestarts`, `CPUUsageNSec`, and `MemoryCurrent` samples. Failed queries preserve the last good file, which the Client treats as stale after three minutes.

```sh
install -o root -g root -m 0755 scripts/systemd-system-snapshot.sh /usr/local/sbin/homelabdock-systemd-system-snapshot
install -d -o root -g root -m 0755 /run/homelabdock-systemd
/usr/local/sbin/homelabdock-systemd-system-snapshot /run/homelabdock-systemd/systemd.json
```

Schedule the command once per minute with a root-owned service and timer:

```ini
# /etc/systemd/system/homelabdock-systemd-system-snapshot.service
[Unit]
Description=Write sanitized HomeLabDock systemd observations

[Service]
Type=oneshot
User=root
RuntimeDirectory=homelabdock-systemd
RuntimeDirectoryMode=0755
RuntimeDirectoryPreserve=yes
ProtectSystem=strict
ProtectHome=read-only
ReadWritePaths=/run/homelabdock-systemd
TimeoutStartSec=60s
ExecStart=/usr/local/sbin/homelabdock-systemd-system-snapshot /run/homelabdock-systemd/systemd.json
```

```ini
# /etc/systemd/system/homelabdock-systemd-system-snapshot.timer
[Unit]
Description=Refresh HomeLabDock systemd observations

[Timer]
OnBootSec=30s
OnUnitActiveSec=1min
AccuracySec=5s

[Install]
WantedBy=timers.target
```

Run `systemctl enable --now homelabdock-systemd-system-snapshot.timer`, mount `/run/homelabdock-systemd:/run/homelabdock-systemd:ro` into the Client, and set `HOMELABDOCK_SYSTEMD_SNAPSHOT=/run/homelabdock-systemd/systemd.json`. Do not also enable direct `HOMELABDOCK_SYSTEMD_DISCOVERY` for the same host.

### Other users with a Docker Client

On the managed host, install `jq`, `timeout`, `runuser`, and `getent`. Keep an explicit root-owned list of accounts whose user managers HomeLabDock may inspect:

```text
alice
bob
```

Install and run the helper as root once per minute. It executes only fixed `systemctl --user` list/show queries as the named accounts, reads each account's existing `/run/user/UID/bus`, and never starts a manager or changes a service. A user manager must already be running; `loginctl enable-linger USER` makes it persist outside login sessions and is an explicit host policy choice. One inaccessible manager fails the refresh and preserves the prior snapshot, which the Client marks stale after three minutes.

```sh
install -o root -g root -m 0755 scripts/systemd-user-snapshot.sh /usr/local/sbin/homelabdock-systemd-user-snapshot
install -d -o root -g root -m 0700 /etc/homelabdock
install -o root -g root -m 0600 deploy/systemd-users.conf.example /etc/homelabdock/systemd-users.conf
install -d -o root -g root -m 0755 /run/homelabdock-systemd-users
/usr/local/sbin/homelabdock-systemd-user-snapshot /etc/homelabdock/systemd-users.conf /run/homelabdock-systemd-users/systemd-users.json
```

Schedule the command with these root-owned units:

```ini
# /etc/systemd/system/homelabdock-systemd-user-snapshot.service
[Unit]
Description=Write sanitized HomeLabDock systemd user observations

[Service]
Type=oneshot
User=root
RuntimeDirectory=homelabdock-systemd-users
RuntimeDirectoryMode=0755
RuntimeDirectoryPreserve=yes
ProtectSystem=strict
ProtectHome=read-only
ReadWritePaths=/run/homelabdock-systemd-users
TimeoutStartSec=60s
ExecStart=/usr/local/sbin/homelabdock-systemd-user-snapshot /etc/homelabdock/systemd-users.conf /run/homelabdock-systemd-users/systemd-users.json
```

```ini
# /etc/systemd/system/homelabdock-systemd-user-snapshot.timer
[Unit]
Description=Refresh HomeLabDock systemd user observations

[Timer]
OnBootSec=30s
OnUnitActiveSec=1min
AccuracySec=5s

[Install]
WantedBy=timers.target
```

Enable it with `systemctl enable --now homelabdock-systemd-user-snapshot.timer`. Its config is a root-to-user execution boundary: only list approved accounts. The script caps the snapshot at 32 users, 2,048 services, 32 metric queries per refresh, and 4 MiB; it stores only service metadata and sampled resource counters. Mount `/run/homelabdock-systemd-users:/run/homelabdock-systemd-users:ro` into the Client and set `HOMELABDOCK_SYSTEMD_USER_SNAPSHOT=/run/homelabdock-systemd-users/systemd-users.json`. Do not include the same account in this snapshot and `HOMELABDOCK_SYSTEMD_USER_DISCOVERY`, which already queries the Client process user's manager.

Docker socket collection is opt-in. Combine `deploy/client.collectors.compose.yml` with the base Client Compose file and set `HOMELABDOCK_DOCKER_GID` to the numeric group owning `/var/run/docker.sock`. The Client runs as UID 10001 and joins that supplementary group. This grants near-root Docker daemon control; only use the overlay when that access is intentional. A read-only bind mount does not restrict Docker API operations. Hosts with different socket paths or permission models need a matching overlay.

## Optional PM2 discovery

Set `HOMELABDOCK_PM2_HOMES` to a comma-separated list of PM2 home directories on a Linux Client with `pm2` on `PATH`. The Client runs the fixed `pm2 jlist` query separately with each `PM2_HOME`, so multiple user daemons can be inspected when the Client can access their control sockets. It records the application name, namespace, state, restart count, and PM2-reported start time; process environment variables, arguments, and executable paths are not stored. When `monit.cpu` or `monit.memory` is present for a running process, the Client stores point-in-time CPU/memory samples in the existing service metrics history. It samples up to 32 PM2 processes per collection and rotates through larger sets. Stable candidate IDs include the configured PM2 home path, namespace, and app name.

Each configured home is queried independently. An inaccessible daemon or malformed response marks the PM2 collector as partial/error while preserving services and log sources from the other homes. PM2 runs locally on the Client host; querying the same host over SSH would add another key, host-key, and network dependency, so it is not the default collection path. Use SSH only when the Client intentionally cannot access a PM2 control socket and the operator has separately configured a verified SSH route and identity.

PM2 collection can run alongside systemd and Docker. A native Client can query its configured PM2 homes directly; the stock Docker Client can read a sanitized host-side snapshot for multi-user PM2 state. Docker and PM2 share the Client's bounded 128-sample upload limit. A failed collector reports an error while retaining successful observations from other configured collectors. If every configured collector fails, the Server retains the last successful snapshot and marks the latest attempt as failed. The PM2 collector only observes existing processes and never restarts, installs, or changes applications.

PM2 stdout/stderr log collection is controlled independently by `HOMELABDOCK_PM2_LOGS` (default `true` for compatibility; set `false` to keep service discovery while disabling log uploads). When enabled, the Client accepts only regular log files resolving under that home's `logs/` directory, starts at EOF, and uses independent durable cursors. See [log collection](logs.md).

### Docker Client and multiple PM2 users

The stock Client image intentionally contains no Node.js or PM2 CLI. For a Docker Client, run the host helper `scripts/pm2-snapshot.sh` as a root-owned timer or cron job every minute. It executes only `pm2 jlist` as the configured users, filters the response to application name, namespace, state, restart/start metadata, CPU/memory, and log paths, then atomically replaces the snapshot. Process environment, arguments, and executable paths never enter the snapshot. The raw PM2 response is held briefly in a mode-`0600` temporary file that is removed on exit; keep the output directory under `/run` (normally tmpfs). A failed query leaves the previous file intact; the Client reports it stale after three minutes.

Install Python 3 on the managed host. `runuser` is needed when the helper account differs from a configured PM2 account; running it as one PM2 account can query that account without `runuser`. Install the helper and create its config directory with restrictive ownership; for a root-run multi-user helper, keep the config root-owned and mode `0600`. Each line is `user|PM2_HOME|absolute-path-to-that-user's-pm2-binary|optional-PATH-prefix`:

```text
alice|/home/alice/.pm2|/home/alice/.nvm/versions/node/v22.0.0/bin/pm2
bob|/home/bob/.pm2|/home/bob/.local/bin/pm2
```

```sh
install -o root -g root -m 0755 scripts/pm2-snapshot.sh /usr/local/sbin/homelabdock-pm2-snapshot
install -d -o root -g root -m 0700 /etc/homelabdock
install -o root -g root -m 0600 pm2-homes.conf /etc/homelabdock/pm2-homes.conf
```

Create a root-owned output directory and run:

```sh
install -d -o root -g root -m 0755 /run/homelabdock
scripts/pm2-snapshot.sh /etc/homelabdock/pm2-homes.conf /run/homelabdock/pm2.json
```

For automatic refresh on a systemd host, install the script as `/usr/local/sbin/homelabdock-pm2-snapshot` and install `deploy/homelabdock-pm2-snapshot.service` and `deploy/homelabdock-pm2-snapshot.timer` into `/etc/systemd/system/`:

Then enable the timer with `systemctl enable --now homelabdock-pm2-snapshot.timer` and run `systemctl start homelabdock-pm2-snapshot.service` once to create the first snapshot. Keep the helper and config root-owned. The helper's config is an explicit root-to-user execution boundary; use only approved host accounts and their PM2 binary paths.

On a host without a usable systemd timer, run the helper as the PM2 account and schedule `scripts/pm2-snapshot-loop.sh` to start at boot. The loop refreshes once per minute and can query only the account it runs as unless `runuser` and the required privileges are available. Set `TMPDIR` to a temporary filesystem such as `/tmp`; the published snapshot can live in the Client deployment directory. This is suitable for a single-account PM2 setup.

Set `HOMELABDOCK_PM2_SNAPSHOT=/run/homelabdock/pm2.json` and mount the directory read-only into the Client:

```yaml
environment:
  HOMELABDOCK_PM2_SNAPSHOT: /run/homelabdock/pm2.json
volumes:
  - /run/homelabdock:/run/homelabdock:ro
```

This helper runs a fixed read-only PM2 query as each listed account, but its root-owned config controls which user and binary are queried; protect it accordingly. To collect PM2 log files too, mount each configured home's `logs/` directory read-only at the same absolute path inside the Client. Snapshot metadata collection does not need those mounts. `HOMELABDOCK_PM2_SNAPSHOT` and `HOMELABDOCK_PM2_HOMES` are mutually exclusive.

## Optional standalone process candidates

Set `HOMELABDOCK_PROCESS_NAMES=nginx,my-worker` to observe exact Linux `/proc/<pid>/comm` names. The Client scans the configured proc root (normally `/proc`; the Docker example mounts the host proc tree at `/host/proc`) and reports one stable candidate per selector, including an `exited` candidate when no matching PID is visible. For running names, it sums resident pages from `statm` into a memory sample, reports the earliest start time among matching live PIDs using procfs `btime` and start ticks, and derives CPU from process tick deltas normalized against aggregate `/proc/stat` ticks; CPU is expressed as percent of one logical CPU and begins after a second successful sample. PID start time prevents PID reuse from creating a false delta. It does not read process command lines, environment, executable paths, or restart counts. Linux limits `comm` to 15 bytes; up to 32 unique safe ASCII selectors are accepted. A procfs access error fails this collector so an incomplete scan cannot be mistaken for absence. This is a lightweight evidence source, not a replacement for systemd or PM2 lifecycle metadata.

## Optional FRP configuration candidates

Set `HOMELABDOCK_FRP_CONFIGS` to a comma-separated list of explicitly mounted FRP INI, TOML, YAML, or JSON files. Mount only the files needed for discovery read-only; for example:

```yaml
environment:
  HOMELABDOCK_FRP_CONFIGS: /host/etc/frp/frpc.toml,/host/etc/frp/frps.toml
volumes:
  - /etc/frp/frpc.toml:/host/etc/frp/frpc.toml:ro
  - /etc/frp/frps.toml:/host/etc/frp/frps.toml:ro
```

The collector accepts at most 16 regular files of at most 1 MiB each. It reads common client `serverAddr`, `serverPort`, and `proxies` fields and server bind/vhost ports (including frps's default control port 7000). Legacy INI files support the common server fields and proxy sections, including `user` name prefixes. INI is deprecated by upstream FRP; use TOML, YAML, or JSON for new configurations. The collector does not expand INI includes or TOML `includes` globs. It records proxy type, local endpoint, configured remote port, and configured domains as separate `configured` candidates. Authentication fields and unrelated config values are not copied into discovery snapshots. A candidate describes configuration only; it does not verify that `frpc` or `frps` is running, that a tunnel is active, or that a forwarded endpoint is reachable.

The collector does not inspect FRP process state. When Runtime discovery is enabled, the topology may draw a dashed configuration-evidence edge from an FRP client candidate directly to a uniquely matched enrolled Client using the target Client's name, hostname, or address. Unmatched or ambiguous targets appear as external endpoints. The edge includes configured remote and local ports where available, but does not prove that the target runs FRPS, that a tunnel is active, or that forwarded traffic works. Declare verified client-to-server and forwarding relationships in `connections.yaml` when they should persist independently of discovery. The supported fields follow the upstream [configuration format guide](https://gofrp.org/en/docs/features/common/configure/) and [proxy reference](https://gofrp.org/en/docs/reference/proxy/).

## Optional Docker Caddy route discovery

`HOMELABDOCK_CADDY_ADMIN_URL` is empty by default. Set it to `unix:///run/caddy-admin/caddy.sock` to enable the built-in collector for Docker-hosted Caddy. Configure Caddy's Admin API to use a Unix socket:

```caddyfile
{
    admin unix//run/caddy-admin/caddy.sock
}
```

Share the socket directory between the Caddy and Client containers:

```yaml
# Caddy service
volumes:
  - /run/homelabdock/caddy-admin:/run/caddy-admin
```

```yaml
# HomeLabDock Client service
environment:
  HOMELABDOCK_CADDY_ADMIN_URL: unix:///run/caddy-admin/caddy.sock
volumes:
  - /run/homelabdock/caddy-admin:/run/caddy-admin:ro
```

Make the directory writable by the Caddy process and the socket connectable by the Client. The Client sends only `GET /config/`, uses a five-second timeout, rejects redirects, and reads at most 4 MiB. The socket itself grants full Caddy Admin API authority: a read-only bind mount does not restrict API methods, and a compromised Client could change Caddy configuration. Only share it with a trusted Client; do not expose an Admin TCP port or share the socket with untrusted containers. This collector does not scan host-installed Caddy, read the Caddyfile, or execute Caddy lifecycle/configuration actions.

The collector reports active HTTP `reverse_proxy` routes with explicit DNS host matchers, listener ports, and static upstream addresses. A single simple upstream hostname is treated as a possible Docker Compose service alias; the topology links it only when Docker discovery finds exactly one matching service on the same Client. Multiple or unresolved upstreams remain unlinked and are shown as upstream targets. Dynamic upstreams are reported without a Docker mapping. At most 100 route candidates and 64 nested route levels are processed; larger results set the service-details-truncated flag. Only extracted route evidence is uploaded; the raw Caddy config is not retained. Caddy routes older than three minutes are marked stale. These are configuration observations, not proof of route traffic, container health, or successful forwarding.

Other custom `DiscoveryPlugin` implementations remain available through `client.Config.Plugins`.

## Optional network socket observations

Set `HOMELABDOCK_NETWORK_DISCOVERY=true` to read `/proc/net/tcp`, `tcp6`, `udp`, and `udp6` from the configured procfs root (`HOMELABDOCK_PROC_ROOT`, `/proc` by default). The standard Docker Compose Client already mounts host procfs at `/host/proc` and configures that root. The collector groups identical protocol, endpoint, and state tuples, reports TCP states plus UDP bound/connected endpoints, caps each proc table at 4096 rows and the snapshot at 512 groups, and marks when the group cap truncates results. It best-effort matches socket inodes to process names through procfs file descriptors, scanning at most 4096 PIDs and 8192 descriptors per cycle and reporting up to eight names per group. Permission limits, short-lived processes, and the scan bounds can leave process names empty; names are clues only and do not establish service ownership. Disabled by default. Remote IP addresses are stored in SQLite and exposed to authenticated administrators because they are useful network evidence and sensitive metadata.

These are current-state observations, not a replayable event history. A reconnect triggers fresh collection; short-lived sockets may disappear before then. Process names are best-effort clues and may be unavailable or incomplete. The topology can correlate a fresh established TCP socket to a declared destination service only when its remote IP matches an explicit `addresses` entry on a different host and its remote port matches exactly one declared service port there. If exactly one declared `runtime: process` service on the source host has a matching `runtime_id`, that service becomes the edge source; otherwise the host remains the source. The result is an unverified grouped edge, not a discovered dependency. Daily Git snapshots omit socket tuples.

## Service state history

The Server records a service observation when a runtime service is first seen or its discovered state or configuration metadata changes. It records a removal only when that service's matching runtime collector reports a complete successful scan and omits the previous service. Disabled collectors, failed scans, legacy Clients without per-collector status, and snapshots truncated at the combined 2048-service cap never imply removal. Each event includes `event_type` (`added`, `changed`, or `removed`); removal entries preserve the last known service metadata. The authenticated `GET /api/discoveries/history?node_id=<id>&limit=100` endpoint and host detail view return at most 500 recent records. Entries use the configured metrics retention period and are capped at 10,000 records per Client. These are change observations, not a complete per-sample time series; partial successful service observations may still add positive history entries.

Host details and live `runtime/status/connections.json` show these records; daily Git snapshots omit them because short-lived socket tuples are operationally noisy. Matching is bounded to 256 grouped links, ignores stale/error snapshots and UDP, and requires an unambiguous host/IP/port match. Socket state is evidence at one collection time and does not establish a declared dependency or service health.
