# HomeLabDock implementation progress

## Implemented and locally verified

- Go Server, Client, and `labctl` binaries.
- Svelte 5/Vite app embedded in the Go Server; xianii-theme tokens and license included.
- SQLite WAL with versioned migrations for stable host identity and scoped enrollment credentials.
- Secure initial admin secret supplied by environment; HTTP-only browser session.
- One-time per-host token, 30-minute expiry, hashed verifiers, persistent Client credential, revoke operation.
- Outbound WSS Client, protocol negotiation, yamux streams, bounded stream counts, reconnect backoff.
- End-to-end SSH byte transport semantics (including bounded framed half-close over yamux) over `labctl dial`, fixed Client SSH target and port. Docker/OpenSSH integration exercises a verified host key, public-key SSH command, SCP upload/download, browser terminal command and resize, audit lifecycle, and unknown-key rejection.
- Authenticated host inventory, interactive Svelte Flow topology with host groups, declared services/dependencies, observed management links, optional bounded Docker/systemd/PM2/FRP configuration candidates, search/state/relationship filters, collapsible groups, node/edge inspection, drag layout persisted in the browser, stale/unknown display, theme switch, enrollment and revocation UI.
- Host CPU, memory, load, uptime, and network metrics over authenticated HTTPS; SQLite minute buckets retained for configurable 1–3650 days (30 by default), latest sample shown separately, and SQL read-time downsampling serves bounded one-hour to ten-year history queries. Host detail charts expose one hour through one year with at most 500 points. Client has a persistent 8 MiB queue with oldest-drop accounting.
- Optional filesystem capacity metrics from an explicitly configured mount root; host UI shows disk usage and recent CPU/memory history charts.
- Client log collection supports explicitly configured files, optional Docker stdout/stderr via the Engine API, and opt-in incremental systemd journal reads via `journalctl`. File byte offsets, Docker timestamp cursors, and journal cursors are committed only after durable queueing; Docker container lists rotate in bounded pages, frames are size-limited, replay IDs are persisted, and sources use the 8 MiB offline queue with drop reporting.
- Server writes logs into daily JSONL segments with SQLite metadata/indexes, durable fsync-before-ack, duplicate suppression, configurable 1–3650 day retention (30 by default) and configurable 10 GiB default disk quota. Closed segments are compacted into Zstandard frames with per-record random-access offsets; configurable 1-minute to 24-hour maintenance expires unreferenced segment files (1-hour default). Admin UI and `labctl logs` support host/service/text/time filters and pagination.
- The authenticated Logs view supports filters, paginated history, streamed JSONL export, and resumable one-second Server-Sent Events tailing over an indexed SQLite cursor. Export and tail are bounded and do not buffer unbounded log contents in browser memory.
- Declared inventory editor and separate declared service/connection inventory display.
- Optional Docker Engine API discovery for running/exited containers and Compose project membership, with stable candidate IDs, image/state/health/port observations, authenticated upload, SQLite latest-snapshot storage, and host detail UI. It never mutates declared inventory.
- Optional systemd service discovery using `systemctl list-units` from a native Client with host bus access, and PM2 discovery across configured `PM2_HOME` locations using `pm2 jlist`. Both report bounded candidates only; PM2 environment data is discarded and neither collector performs service actions.
- Optional FRP TOML/YAML/JSON configuration discovery extracts bounded frpc proxies and frps listener ports while dropping authentication and unrelated fields. The UI labels these as configuration evidence and explicitly does not infer a healthy tunnel. The operator must declare the actual inter-host relationship; INI and includes remain unsupported.
- Optional `/proc/net` discovery aggregates IPv4/IPv6 TCP states and UDP endpoints into at most 512 groups, with a per-table row/byte bound and a truncation marker. Host details and runtime `connections.json` expose the observation; daily Git snapshots omit ephemeral socket tuples. Socket records never become topology edges.
- Optional declared HTTP, HTTPS, and TCP service health checks run from the service host by default or from one or more managed Client vantage points, including for external services. Results are authenticated, stored per service and probe host in SQLite, and displayed independently from host tunnel state.
- Authenticated Operations view lists, creates, edits, and deletes allowlisted Markdown files in `operations/active`, `operations/runbooks`, and `operations/decisions`; writes are size-bounded, atomic, symlink-checked, and coordinated with Git sync.
- Bounded SQLite audit history records successful browser authentication, node connections, credential revocation/enrollment, SSH tunnel lifecycle, inventory and operational Markdown changes, and Git sync requests; Operations view displays the latest 100 events. It does not record failed login attempts or encrypted SSH contents.
- `labctl secrets init|status` provisions or inspects one X25519 age identity outside the Git workspace with restrictive permissions and writes a SOPS creation rule containing only the public recipient. The staged-file scanner accepts SOPS-shaped ciphertext only in `.sops.yaml` files while still checking for common plaintext credentials. Encryption and decryption use the operator-installed SOPS CLI; recovery identity backup is separate.
- Authenticated browser SSH terminal uses the Server's OpenSSH client over the existing authenticated reverse tunnel, retains strict known-host verification, supports resize and interactive input, keeps private keys server-side, limits sessions, and audits lifecycle metadata without capturing terminal contents.
- Optional administrative workspace OpenSSH service runs as the unprivileged Server account, starts only when a separately stored administrator public-key file is present, uses its own persistent host key, rejects insecure key/credential-directory permissions, and disables password and forwarding features. A local Docker acceptance verified strict host-key login into `/data/workspace` and rejection of an unrelated key; setup is documented for Cloudflare Access and private LAN access.
- Atomic, versioned `/runtime/status/{hosts,services,connections}.json` exports every 30 seconds plus a daily JSON snapshot under the Git workspace; inventory edits refresh the current day. Symlinked export directories are rejected.
- Git workspace with local commits, private SSH remote sync, first-import handling, fast-forward updates, divergence protection, common-secret scanning, sync status UI, and `labctl sync`. `labctl status`, `topology`, and `inventory` provide online status/topology queries and read-only offline snapshot/inventory inspection. The server coordinates cooperating UI/sync/manual flock operations.
- Docker Server and Client images built for linux/amd64; Go binaries cross-compile for linux/arm64. Compose examples, CI and deployment/security/recovery documentation are in place. The local environment cannot execute arm64 image build steps without QEMU; CI image workflow includes QEMU.
- The two-Client Compose acceptance stack was run locally: both Clients connected, strict-host-key SSH and SCP round-trip passed over reverse streams, and inventory changes pushed to the isolated local bare Git remote. The integration suite also verifies both aliases, browser terminal input/resize, and rsync in both directions when available.

## Remaining against the supplied specification

- The Compose sample-service health check from both test Clients and the complete backup/restore workflow were not exercised in the local acceptance run. The local acceptance exercised the administrative workspace SSH listener separately, not the full two-Client stack in one run.
- Automatic topology layout and observed service-level network edges. FRP and socket candidates do not establish cross-host edges; systemd discovery currently covers system service state only; user-level units and unit-file details remain unsupported. PM2 discovery requires `pm2` on PATH and explicit access to each configured daemon socket.
- High-rate live tail load/fault benchmarking and visual inspection of the browser UI.
- Full historical service snapshot export. SOPS encryption/decryption is performed with the standard external CLI; there is no in-app secret editor or automated age identity backup.
- Full settings page, observed service-level network edges, and additional systemd details such as user-level units and unit-file metadata. Browser terminal needs a verified `access/known_hosts` file; key-based sessions require an optional server-side identity or mounted SSH agent, while password login depends on host SSH policy.
- Cloudflare/Synology real deployment acceptance, multi-architecture image build verification, and hardening for the above features.

## Boundaries

- Do not modify AgentDock or xianii-theme.
- Do not access or alter real servers or deploy public services.
- Do not expose arbitrary TCP forwarding or disable SSH host-key verification.
- Do not mark unimplemented requirements complete.
