# Declared inventory

The Server creates a human-readable workspace at `$HOMELABDOCK_DATA_DIR/workspace`. The files under `inventory/` describe intended state; client status and metrics remain observed state and do not rewrite these declarations.

Edit the files in the Inventory view or with an editor on the workspace. Updates are parsed and validated before an atomic write. The API currently accepts only `hosts.yaml`, `services.yaml`, and `connections.yaml`; each file is limited to 1 MiB and must use schema version 1.

```yaml
# inventory/hosts.yaml
schema_version: 1
hosts:
  - id: home-nas
    name: home-nas
    hostname: synology.lan
    addresses: [192.0.2.10, 2001:db8::10]
    location: home
    os: DSM
    architecture: amd64
    ssh_user: ops
    access_routes:
      - homelabdock
      - lan
      - frp-relay
    tags: [storage, control-plane]
```

```yaml
# inventory/services.yaml
schema_version: 1
services:
  - id: photos
    name: Photos
    host_id: home-nas
    type: web
    runtime: docker-compose
    runtime_id: photos
    purpose: private photo library
    config_files:
      - hosts/home-nas/photos/compose.yaml
    endpoints:
      - https://photos.example.net
    ports: [2283]
    criticality: normal
    depends_on: [postgres-photos]
    health_check:
      type: https
      target: https://photos.example.net/health
      timeout_seconds: 5
  - id: public-dns
    name: Public DNS
    external: true
    type: dns
  - id: postgres-photos
    name: Photos database
    host_id: home-nas
    type: database
    runtime: docker-compose
  - id: queue-worker
    name: Queue worker
    host_id: home-nas
    type: process
    health_check:
      type: process
      target: queue-worker
  - id: backup-freshness
    name: Backup freshness
    external: true
    type: custom_check
    health_check:
      type: command
      command: [/usr/local/bin/check-backup-freshness, --max-age, "86400"]
      probe_host_id: home-nas
      timeout_seconds: 5
```

```yaml
# inventory/connections.yaml
schema_version: 1
connections:
  - id: photos-db
    source: photos
    destination: postgres-photos
    direction: outbound
    type: database
    protocol: tcp
    destination_port: 5432
    description: Photos application database
    criticality: high
```

Host `addresses` are explicit IP literals used to correlate recent socket observations; they are never resolved or guessed by HomeLabDock. Host and service IDs are stable references. External services use `external: true` and omit `host_id`. Connections may reference either a declared host or service; a service dependency can also be expressed with `depends_on`. Validation rejects unknown references and duplicate IDs. Docker, systemd, PM2, and FRP runtime observations are stored separately as candidates and are not linked to declared service IDs or used to rewrite inventory. FRP candidates expose only config-derived endpoint fields and do not prove a live tunnel. Optional procfs socket tuples are stored as bounded observations, not inventory edges. The topology may show a temporary unverified observed edge when a fresh established TCP socket from one managed host matches an explicit destination host IP and a unique declared service port; ambiguous matches, stale observations, and ephemeral UDP traffic do not generate edges. These edges never enter inventory or Git. An optional `health_check` on a managed or external service supports HTTP, HTTPS, TCP, ICMP, process-presence, Docker Compose, and custom command checks. HTTP, HTTPS, TCP, ICMP, process, and custom command checks run from managed Clients once per minute. By default, checks run from the service's host; use `probe_host_id` for one different vantage or `probe_host_ids` for several declared host IDs. Each Client's name must match its declared host's `name`. HTTP targets must use the declared scheme; 2xx and 3xx responses count as healthy. TCP targets use `host:port`. ICMP targets are IP literals or DNS names; the Client invokes its `ping` executable without a shell, and unavailable utility/permission reports unknown. Process targets are exact Linux `/proc/<pid>/comm` names with 1–15 safe characters; they are checked in the Client's configured procfs root (`/proc` by default, `/host/proc` in the host-mounted Compose example). Custom checks use a bounded `command` argument vector with no shell unless the operator explicitly configures one; stdout/stderr are discarded, environment is reduced to `PATH`, `LANG`, and `LC_ALL`, working directory is `/`, and the whole process group is killed on timeout. Commands run as the Client's OS user and can access its mounted files, network, and Docker socket if present, so only trusted operators should edit this inventory and command arguments must not contain secrets. Docker checks use the local Docker Engine API on the service host and a stable Compose selector such as `compose:site/api`; all replicas must be running and healthy. A missing container reports down; absent Docker health metadata, inaccessible daemon, or a starting health check reports unknown. Docker checks cannot use a remote probe host and require the optional Docker socket mount. Probe timeout defaults to five seconds and is capped at ten seconds, with at most 128 checks assigned to each probe host and at most 20 probe hosts per service. Results are stored and shown separately for each vantage point, include the probe node and timestamp, distinguish service reachability from host tunnel state, and become stale after three minutes in the UI. HTTP, TCP, and ICMP targets are operator configured and run from each Client's network, so use only destinations the Client is intended to reach and do not include credentials in URLs.

The generated `AGENTS.md` explains the workspace layout, declared-versus-observed state, SSH recovery routes, log/status entry points, and operational knowledge conventions. The workspace is a normal Git repository and may be synchronized with a private SSH remote. Use `labctl sync` or the Git view; see [Git setup and recovery](git-sync.md). While the Server is online, `labctl status [--json]` shows current observations and `labctl topology [--json]` prints declared relationships alongside the live management links. During an outage, `labctl inventory --path <repo>` validates the declared YAML offline, while `labctl status --offline --path <repo>` and `labctl topology --offline --path <repo>` display the newest exported snapshot. Offline reads do not initialize or rewrite inventory files. The repository remains usable with ordinary Git and documented direct access routes.

The interactive graph layout and its declared/observed filters are described in [Topology](topology.md).
