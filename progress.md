# HomeLabDock implementation progress

## Implemented and locally verified

- Go Server, Client, and `labctl` binaries.
- Svelte 5/Vite app embedded in the Go Server; xianii-theme tokens and license included.
- SQLite WAL with versioned migrations for stable host identity and scoped enrollment credentials.
- Secure initial admin secret supplied by environment; HTTP-only browser session.
- One-time per-host token, 30-minute expiry, hashed verifiers, persistent Client credential, revoke operation.
- Outbound WSS Client, protocol negotiation, yamux streams, bounded stream counts, reconnect backoff.
- End-to-end SSH byte transport semantics (including half-close) over `labctl dial`, fixed Client SSH target and port.
- Authenticated host inventory, topology/list views, search/filter, stale/unknown display, theme switch, enrollment and revocation UI.
- Host CPU, memory, load, uptime, and network metrics over authenticated HTTPS; SQLite minute buckets retained 30 days and latest sample shown in host detail. Client has a persistent 8 MiB queue with oldest-drop accounting.
- Docker targets, Compose examples, CI and initial deployment/security/recovery documentation.

## Remaining against the supplied specification

- Real OpenSSH server/SCP/SFTP end-to-end test and Docker-based multi-node test environment.
- Host disk metrics, service discovery, health checks, charts and configurable history/downsampling/retention.
- Batch log delivery; log storage/search/tail/export.
- Declared inventory editor, service/connection topology, FRP/runtime collectors.
- Git workspace, synchronization/conflict handling, snapshots and offline repository CLI.
- SOPS/age identity setup, secret scanning, recovery workflow.
- Admin SSH workspace, xterm.js browser terminal, UI for metrics/logs/operations/settings.
- Cloudflare/Synology real deployment acceptance, multi-architecture image build verification, and hardening for the above features.

## Boundaries

- Do not modify AgentDock or xianii-theme.
- Do not access or alter real servers or deploy public services.
- Do not expose arbitrary TCP forwarding or disable SSH host-key verification.
- Do not mark unimplemented requirements complete.
