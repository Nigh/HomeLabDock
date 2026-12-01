# Architecture

## Implemented connectivity slice

```mermaid
sequenceDiagram
  participant O as Operator / labctl
  participant S as HomeLabDock Server
  participant C as Client
  participant H as Host sshd
  O->>S: HTTPS login / one-time enrollment token
  C->>S: Outbound WSS with enrollment token
  C->>S: yamux control stream: node name + protocol version
  S->>S: Consume token, store verifier, create per-node credential
  S-->>C: Stable node ID + persistent token (shown once)
  C->>S: Reconnect using persistent token
  O->>S: WSS dial request for node and port
  S->>C: Open multiplexed stream + configured port
  C->>H: TCP dial only to configured SSH target
  O-->>H: SSH bytes remain encrypted end-to-end
```

Node traffic uses a separate WebSocket from operator streams. Each SSH session is a yamux stream with independent flow control. After the Client reads the configured-port preamble, both ends wrap the stream in a bounded data-frame adapter that carries directional EOF markers; this preserves TCP half-close semantics even though yamux streams only expose full close. The operator WebSocket adapter has its own data/half-close framing so `labctl dial` can preserve the same semantics at the workstation boundary. New Clients also advertise a `refresh_observations` capability; an authenticated operator can ask a connected Client to run its fixed metrics, discovery, and health collectors immediately. This control message is separate from SSH streams and cannot carry commands.

After startup, telemetry collectors run independently of the WebSocket control connection and use the authenticated HTTP endpoints over the configured HTTP(S) origin. This allows an already enrolled Client to keep sending telemetry when a proxy or network path supports HTTP but not persistent WebSockets. Host metrics and logs remain in bounded local queues across HTTP outages; discovery and health checks are refreshed on their next collection cycle rather than replayed. SSH streams still require the WebSocket and end when it disconnects.

## Boundaries

- The Client chooses its SSH target from local configuration; a Server dial request only selects a port, and the Client rejects a port different from that fixed target.
- The Server stores only high-entropy token verifiers in SQLite. Enrollment tokens are one-time, expire after 30 minutes, and are restricted to a requested node name.
- Clients upload host CPU, memory, load, uptime, network counters, and Linux `/proc/diskstats` cumulative read/write counters over a separate authenticated HTTPS endpoint; SQLite stores one minute bucket per host using the configured metric retention period. History requests aggregate in SQLite into a caller-bounded number of range-relative buckets, while the latest unaggregated sample is returned separately. The Client queues unsent samples on disk up to 8 MiB and drops oldest data when full. After reconnection, it reports loss counts locally and as an authenticated warning log; the counter remains queued locally if the Server does not acknowledge durable log acceptance. Malformed JSONL rows are also discarded and counted so one corrupted line cannot block later records. Disk throughput is derived from adjacent counters; stacked block devices may count the same I/O more than once.
- Docker, systemd, PM2, and configured process service metrics use a separate durable JSONL queue and authenticated batch upload, so runtime metric history survives Server outages within the configured per-queue bound. The Server acknowledges only after the SQLite transaction commits and deduplicates replay by node, service, and minute while keeping the newest sample in a shared minute bucket. Full queues drop oldest samples and report the count after reconnect.
- Clients optionally tail explicitly configured files and poll running Docker containers through the Engine logs API. File byte cursors and Docker timestamp cursors advance only after records reach the bounded 8 MiB local queue; Docker log IDs are persisted for replay deduplication. Docker collection starts at the first observation and does not import pre-existing log history. HTTPS batches use stable IDs for server-side deduplication. The Server fsyncs daily JSONL segments before acknowledging and stores only indexes/offsets in SQLite; closed days are rewritten into concatenated independent Zstandard frames, one per indexed record. The offset index lets queries decode only the matching frame. Hourly maintenance applies configured log retention and the disk quota. The authenticated export endpoint walks a stable keyset cursor in bounded batches and writes filtered JSONL without buffering the entire range in memory.

The Server never terminates SSH encryption. Normal OpenSSH host key verification still happens on the operator's workstation.
- The Server uses SQLite WAL for observed host metadata, metric history, and log indexes. Declared YAML, Git history, and log messages remain file-backed.
- A transport failure ends SSH sessions. No administrative byte stream is replayed.

## Current tables

`nodes` stores stable IDs, names, persistent token hashes, and last connection time. `enrollment_tokens` stores token hashes, scoped names, expiry, and consumption time. `metrics` stores host minute buckets; `service_metrics` stores Docker CPU and memory minute buckets under the same retention policy. `docker_discoveries` stores the latest service discovery snapshot, current Docker resource samples, and collector status per host. `discovery_service_current` holds per-service comparison baselines; `discovery_service_history` stores first sightings and state/configuration changes, pruned using metric retention. `service_health` stores the latest configured probe result by node and service. `log_records` stores dedupe IDs and segment offsets. Schema versions live in `schema_migrations`.

## State ownership and recovery

Declared YAML inventory and the Git workspace are canonical for intended state. SQLite indexes declared files and stores observed runtime data; it is not a second source of truth. Atomic machine-readable runtime status files under `runtime/status/` are ignored by Git, while compact daily snapshots are committed with the workspace. Metrics and logs remain separate from declared configuration. Observations never rewrite declared state.

The Git workspace can restore inventory, deployment files, operational knowledge, encrypted secrets, and the latest compact state snapshot on a fresh Server. It does not contain SQLite credentials, metric history, or historical log segments; those require the independent Server data backup described in [recovery](recovery.md). Recovery endpoint activation is manual so an old and replacement Server cannot silently become competing controllers.
