# Security model (implemented slice)

HomeLabDock assumes one owner and a small number of trusted administrators. It does not treat a valid node connection as authority to dial arbitrary addresses.

## Credentials

- Administrator token: configured separately as `HOMELABDOCK_ADMIN_TOKEN`; generated with `labctl generate-token`. Do not reuse it for node enrollment, node identity, or Cloudflare Access.
- Enrollment token: created only by an authenticated admin, bound to one node name, single-use, 256-bit random, expires in 30 minutes. The Server stores its SHA-256 verifier.
- Persistent Client token: generated at enrollment; the Server stores its verifier and the Client writes the secret atomically with `0600` permissions to its data volume. Revoking a node deletes its verifier and disconnects its active transport.
- Browser session: random opaque, HTTP-only, SameSite=Strict cookie, one-day expiry. It is kept in memory and ends on Server restart.
- The authenticated `/api/settings` endpoint returns effective non-secret policy values and an age/SOPS readiness flag. Its same-origin PUT/DELETE handlers stage bounded Server storage settings for the next restart in a mode-0600 file under the private data directory. It never returns the administrator token, Git private key, age identity, or SSH private keys.
- Optional network discovery stores remote IP addresses and ports from procfs for authenticated administration. It is disabled by default; daily Git snapshots omit these ephemeral socket tuples.
- Cloudflare Access service token: optional, independent credentials for Access policies. Do not commit these values.
- SOPS age identity: initialized with `docker compose exec server labctl secrets init` or imported with `labctl secrets init --import /path/to/identity`. The private identity is kept at `/data/credentials/age-identity.txt` (directory `0700`, file `0600`) outside Git. Its public recipient is written to workspace `.sops.yaml`. `labctl secrets export --output /recovery/age-identity.txt` creates a non-overwriting mode-0600 copy only outside the Server data directory and workspace. Keep that copy in an independent protected backup and test recovery; losing every copy makes matching ciphertext unrecoverable.
- Managed-host SSH keys and host keys remain owned by OpenSSH and the operator; HomeLabDock does not decrypt or store them. The optional workspace SSH daemon uses its own `authorized_keys` file and persistent host key under `/data/credentials`, with password authentication and forwarding disabled. The optional Git Deploy Key and dedicated Git known-hosts file are also stored outside the workspace under `/data/credentials`; the private key must be mode `0600` or stricter and Git SSH host checking is strict.
- Browser terminal sessions use OpenSSH with strict host-key checking and the verified file at `access/known_hosts`. An optional `HOMELABDOCK_TERMINAL_IDENTITY` is read only from a regular file with mode `0600` or stricter; otherwise OpenSSH prompts for a host account password if the host permits it. The browser never receives a private key. Session inputs and output are not recorded; the audit trail records session open/close metadata only. An authenticated administrator can open SSH sessions as permitted by the configured host credential.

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

Persisted state includes host IDs and credential verifiers, latest runtime discovery and service health results, host and Docker service minute-bucket metric history, and indexed logs in daily JSONL segments. Retention defaults to 30 days and can be set from 1 to 3650 days with `HOMELABDOCK_METRIC_RETENTION_DAYS` and `HOMELABDOCK_LOG_RETENTION_DAYS`. Closed log days are Zstandard-compressed outside SQLite, while the index retains per-record offsets and lengths. The Client reads explicitly configured log files, PM2 output/error files, and optionally Docker stdout/stderr and container stats from the privileged Engine API; it keeps an 8 MiB offline queue for logs and host metrics. Docker and PM2 log collection start at first observation and do not backfill historical logs. PM2 paths are resolved under the configured PM2 home `logs/` directory before reading. The Server log directory has a default 10 GiB quota configurable with `HOMELABDOCK_LOG_QUOTA_BYTES`. Collected log content and source metadata are untrusted data and are escaped by Svelte in the UI. Disk capacity metrics are optional and require an explicit read-only mount root; Docker metadata discovery, resource metrics, Docker health checks, and Docker logs are optional and require the privileged Docker Engine socket. Declared HTTP/HTTPS/TCP, exact process-presence, and Docker Compose health checks are fetched only by authenticated Clients assigned in inventory, have bounded timeouts and counts, and run without shell execution. HTTP and TCP targets are operator-controlled and probed from each assigned Client's network, so an authorized inventory edit can cause outbound requests to destinations reachable by those Clients. Process checks inspect exact `comm` names in the Client's configured procfs root and report `unknown` when that root cannot be read. Docker health checks query only the local Engine for containers matching explicit Compose project/service labels; they do not issue commands inside containers. Git synchronization uses a heuristic scan of staged files for common secret formats and blocks staged files larger than 1 MiB; SOPS ciphertext is allowed when marked with an `ENC[AES256_GCM,...]` value and SOPS metadata, but this cannot guarantee that arbitrary credentials are found. Offline metric and log queues both drop oldest data when full and report drops after successful reconnection.

A fully compromised Server process can access its administrator token in its environment and can authorize SSH byte streams to managed configured endpoints. Tunnel encryption cannot protect against a compromised Server endpoint. The audit trail retains the newest 10,000 events and records accepted/rejected authentication, node connection lifecycle, credential and inventory changes, operational-file changes, Git sync requests, and SSH tunnel open/close metadata. Rejected login events identify only an anonymous actor and the administrator target; submitted tokens and unverified forwarded addresses are never stored. The repository does not claim shell-command audit logging because SSH is end-to-end encrypted.

## Operational requirements

- Use HTTPS via Cloudflare Tunnel or another trusted TLS reverse proxy in production.
- Keep `/data`, `.env`, and Client data volumes private and backed up.
- Restrict host port 22 to the intended local routes and maintain OpenSSH key and `known_hosts` hygiene.
- The current release does not have rate limiting, account password management, multiple administrator roles, or an in-app SOPS editor. Do not expose it as an unauthenticated public service.
