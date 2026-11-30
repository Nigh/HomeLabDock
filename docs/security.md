# Security model (implemented slice)

HomeLabDock assumes one owner and a small number of trusted administrators. It does not treat a valid node connection as authority to dial arbitrary addresses.

## Credentials

- Administrator token: configured separately as `HOMELABDOCK_ADMIN_TOKEN`; generated with `labctl generate-token`. Do not reuse it for node enrollment, node identity, or Cloudflare Access.
- Enrollment token: created only by an authenticated admin, bound to one node name, single-use, 256-bit random, expires in 30 minutes. The Server stores its SHA-256 verifier.
- Persistent Client token: generated at enrollment; the Server stores its verifier and the Client writes the secret atomically with `0600` permissions to its data volume. Revoking a node deletes its verifier and disconnects its active transport.
- Browser session: random opaque, HTTP-only, SameSite=Strict cookie, one-day expiry. It is kept in memory and ends on Server restart.
- Cloudflare Access service token: optional, independent credentials for Access policies. Do not commit these values.
- SOPS age identity: initialized with `docker compose exec server labctl secrets init` or imported with `labctl secrets init --import /path/to/identity`. The private identity is kept at `/data/credentials/age-identity.txt` (directory `0700`, file `0600`) outside Git. Its public recipient is written to workspace `.sops.yaml`. Back up the identity separately and test recovery; losing it makes matching ciphertext unrecoverable.
- SSH keys and host keys remain owned by OpenSSH and the operator; HomeLabDock does not decrypt or store them. The optional Git Deploy Key and dedicated Git known-hosts file are stored outside the workspace under `/data/credentials`; the private key must be mode `0600` or stricter and Git SSH host checking is strict.

The administrator token is a bearer credential. Protect it like a root-equivalent management secret. `labctl dial` requires it and does not put it in command arguments, but shell environment and generated process environments still require normal host protection.

## Transport and authorization

- Clients initiate TLS-validated HTTPS/WSS connections. The Client does not disable certificate checks.
- The Server authenticates each Client before upgrading the WebSocket; a Client identity is bound to the stable database node ID and configured name.
- The management API requires the administrator token or an active session cookie.
- Cookie mutations check same-origin requests; browser sessions use `HttpOnly` and `SameSite=Strict`.
- WebSocket terminal/dial routes require operator auth and validate any supplied Origin header.
- A Client forwards only to its configured SSH endpoint and port. No arbitrary host/port proxy is exposed.
- SSH host key checking remains enabled. A tunnel disconnect ends active streams.

## Data and limits

Persisted state includes host IDs and credential verifiers, latest runtime discovery and service health results, minute-bucket metric history, and indexed logs in daily JSONL segments. Retention defaults to 30 days and can be set from 1 to 3650 days with `HOMELABDOCK_METRIC_RETENTION_DAYS` and `HOMELABDOCK_LOG_RETENTION_DAYS`. Closed log days are Zstandard-compressed outside SQLite, while the index retains per-record offsets and lengths. The Client reads explicitly configured log files and, optionally, Docker stdout/stderr from the privileged Engine API; it keeps an 8 MiB offline queue. Docker log collection starts at first observation and does not backfill historical logs. The Server log directory has a default 10 GiB quota configurable with `HOMELABDOCK_LOG_QUOTA_BYTES`. Collected log content and source metadata are untrusted data and are escaped by Svelte in the UI. Disk capacity metrics are optional and require an explicit read-only mount root; Docker metadata discovery and Docker logs are optional and require the privileged Docker Engine socket. Declared HTTP/HTTPS/TCP health checks are fetched only by authenticated Clients assigned in inventory, have bounded timeouts and counts, and run without shell execution. Their targets are operator-controlled and are probed from each assigned Client's network, so an authorized inventory edit can cause outbound requests to destinations reachable by those Clients. Git synchronization uses a heuristic scan of staged files for common secret formats and blocks staged files larger than 1 MiB; SOPS ciphertext is allowed when marked with an `ENC[AES256_GCM,...]` value and SOPS metadata, but this cannot guarantee that arbitrary credentials are found. Offline metric and log queues both drop oldest data when full and report drops after successful reconnection.
Persisted state includes host IDs and credential verifiers, latest runtime discovery and service health results, minute-bucket metric history, and indexed logs in daily JSONL segments. Retention defaults to 30 days and can be set from 1 to 3650 days with `HOMELABDOCK_METRIC_RETENTION_DAYS` and `HOMELABDOCK_LOG_RETENTION_DAYS`. Closed log days are Zstandard-compressed outside SQLite, while the index retains per-record offsets and lengths. The Client reads explicitly configured log files and, optionally, Docker stdout/stderr from the privileged Engine API; it keeps an 8 MiB offline queue. Docker log collection starts at first observation and does not backfill historical logs. The Server log directory has a default 10 GiB quota configurable with `HOMELABDOCK_LOG_QUOTA_BYTES`. Collected log content and source metadata are untrusted data and are escaped by Svelte in the UI. Disk capacity metrics are optional and require an explicit read-only mount root; Docker metadata discovery and Docker logs are optional and require the privileged Docker Engine socket. Declared HTTP/HTTPS/TCP health checks are fetched only by authenticated Clients assigned in inventory, have bounded timeouts and counts, and run without shell execution. Their targets are operator-controlled and are probed from each assigned Client's network, so an authorized inventory edit can cause outbound requests to destinations reachable by those Clients. Git synchronization uses a heuristic scan of staged files for common secret formats and blocks staged files larger than 1 MiB; SOPS ciphertext is allowed when marked with an `ENC[AES256_GCM,...]` value and SOPS metadata, but this cannot guarantee that arbitrary credentials are found. Offline metric and log queues both drop oldest data when full and report drops after successful reconnection.

A fully compromised Server process can access its administrator token in its environment and can authorize SSH byte streams to managed configured endpoints. Tunnel encryption cannot protect against a compromised Server endpoint. The audit trail retains the newest 10,000 events and records successful authentication, node connection lifecycle, credential and inventory changes, operational-file changes, Git sync requests, and SSH tunnel open/close metadata. Failed login attempts are not currently recorded. The repository does not claim shell-command audit logging because SSH is end-to-end encrypted.

## Operational requirements

- Use HTTPS via Cloudflare Tunnel or another trusted TLS reverse proxy in production.
- Keep `/data`, `.env`, and Client data volumes private and backed up.
- Restrict host port 22 to the intended local routes and maintain OpenSSH key and `known_hosts` hygiene.
- The current release does not have rate limiting, account password management, multiple administrator roles, or an in-app SOPS editor. Do not expose it as an unauthenticated public service.
