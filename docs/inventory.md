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
  - id: public-dns
    name: Public DNS
    external: true
    type: dns
  - id: postgres-photos
    name: Photos database
    host_id: home-nas
    type: database
    runtime: docker-compose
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

Host and service IDs are stable references. External services use `external: true` and omit `host_id`. Connections may reference either a declared host or service; a service dependency can also be expressed with `depends_on`. Validation rejects unknown references and duplicate IDs. Docker runtime observations are stored separately as candidates and are not yet linked to declared service IDs. PM2, systemd, FRP relationships, and host network socket discovery remain unimplemented.

The generated `AGENTS.md` explains the workspace layout, declared-versus-observed state, SSH recovery routes, log/status entry points, and operational knowledge conventions. The workspace is a normal Git repository and may be synchronized with a private SSH remote. Use `labctl sync` or the Git view; see [Git setup and recovery](git-sync.md). The offline repository is usable with ordinary Git and the documented access routes.
