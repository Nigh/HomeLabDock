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
    runtime_id: photos/web # Compose project/service identity; stable across container replacement.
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
    logical_dependency: true
    protocol: tcp
    destination_port: 5432
    description: Photos application database
    criticality: high
```

Host `addresses` are explicit IP literals used to correlate recent socket observations; they are never resolved or guessed by HomeLabDock. Host and service IDs are stable references. Runtime candidates link to declared services only when both the declared host and runtime identity match uniquely. Use the exact systemd unit, PM2 `namespace/name`, or process name as `runtime_id`; use Docker Compose `project/service`, with project-only matching allowed only when it currently identifies one unique Compose service; use a stable container name for standalone Docker. Ambiguous candidates remain separate and Docker container IDs are not stable declaration identities. External services use `external: true` and omit `host_id`. Connections may reference either a declared host or service; a service dependency can also be expressed with `depends_on`. Optional intermediary connection IDs must refer to other declared connections. `underlying_transport` records the transport carrying the logical connection; `logical_dependency` distinguishes a dependency from a transport-only link. Connection IDs are unique among connections; an ID that collides with a service ID is rejected when that connection has a health check, so persisted probe results remain unambiguous.

An optional connection `health_check` supports HTTP, HTTPS, TCP, ICMP, and custom command checks. It runs once per minute from the source host (or the host that owns the source service) by default; use `probe_host_id` or `probe_host_ids` for other managed vantage points. A connection whose source is external must explicitly name a managed probe host. Process-presence and Docker Compose checks apply to services, not connections. Probe timeout defaults to five seconds and is capped at ten seconds, with the same per-probe-host limits as service checks. Results are stored by connection and probe node, shown separately from Client tunnel state, and become stale after three minutes. Custom commands use the same trust boundary and restrictions described below.

Service health checks run once per minute from managed Clients. By default, checks run from the service host; `probe_host_id` selects one other vantage and `probe_host_ids` selects several declared hosts. HTTP, HTTPS, TCP, ICMP, process-presence, Docker Compose, and custom command checks are supported. Each Client name must match its declared host name. HTTP targets must use the declared scheme; 2xx and 3xx responses count as healthy. TCP targets use `host:port`; ICMP accepts IP literals or DNS names and reports unknown when ping is unavailable. Process targets use exact Linux `/proc/<pid>/comm` names. Docker checks require the optional local socket, and every matching replica must be running and healthy. A missing container is down; missing health metadata, inaccessible daemon, or a starting check is unknown. Custom commands use a bounded argv, sanitized environment, no output capture, and process-group timeout cleanup. They run as the Client OS user with access to its mounts and network, so only trusted administrators should edit them and command arguments must not contain secrets. Probe timeout defaults to five seconds and caps at ten; a host accepts at most 128 configured checks and each service at most 20 probe hosts. Results retain each vantage point and timestamp, remain separate from host tunnel state, and become stale after three minutes.

The generated `AGENTS.md` explains the workspace layout, declared-versus-observed state, SSH recovery routes, log/status entry points, and operational knowledge conventions. The workspace is a normal Git repository and may be synchronized with a private SSH remote. Use `labctl sync` or the Git view; see [Git setup and recovery](git-sync.md). While the Server is online, `labctl status [--json]` shows current observations and `labctl topology [--json]` prints declared relationships alongside the live management links. During an outage, `labctl inventory --path <repo>` validates the declared YAML offline, while `labctl hosts --offline --path <repo>`, `labctl status --offline --path <repo>`, and `labctl topology --offline --path <repo>` read the newest exported snapshot and identify it as offline data. Offline reads do not initialize or rewrite inventory files. The repository remains usable with ordinary Git and documented direct access routes.

The interactive graph layout and its declared/observed filters are described in [Topology](topology.md).
