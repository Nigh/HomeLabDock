# Security model (implemented slice)

HomeLabDock assumes one owner and a small number of trusted administrators. It does not treat a valid node connection as authority to dial arbitrary addresses.

## Credentials

- Administrator token: configured separately as `HOMELABDOCK_ADMIN_TOKEN`; generated with `labctl generate-token`. Do not reuse it for node enrollment, node identity, or Cloudflare Access.
- Enrollment token: created only by an authenticated admin, bound to one node name, single-use, 256-bit random, expires in 30 minutes. The Server stores its SHA-256 verifier.
- Persistent Client token: generated at enrollment; the Server stores its verifier and the Client writes the secret atomically with `0600` permissions to its data volume. Revoking a node deletes its verifier and disconnects its active transport.
- Browser session: random opaque, HTTP-only, SameSite=Strict cookie, one-day expiry. It is kept in memory and ends on Server restart.
- Cloudflare Access service token: optional, independent credentials for Access policies. Do not commit these values.
- SSH keys and host keys remain owned by OpenSSH and the operator; HomeLabDock does not decrypt or store them.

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

Current persisted operational metadata consists of host IDs, names, token verifiers, and connection times. The UI treats disconnected hosts as unknown/offline observations; it does not claim their services are down. Host CPU, memory, load, uptime, and network counters are collected from the configured procfs mount and stored for 30 days. Disk capacity, service discovery, and log collection are not yet implemented. Offline metric buffering is bounded to 8 MiB and drops the oldest samples when full.

A fully compromised Server process can access its administrator token in its environment and can authorize SSH byte streams to managed configured endpoints. Tunnel encryption cannot protect against a compromised Server endpoint. The repository does not claim shell-command audit logging because SSH is end-to-end encrypted.

## Operational requirements

- Use HTTPS via Cloudflare Tunnel or another trusted TLS reverse proxy in production.
- Keep `/data`, `.env`, and Client data volumes private and backed up.
- Restrict host port 22 to the intended local routes and maintain OpenSSH key and `known_hosts` hygiene.
- The current release does not have rate limiting, account password management, multiple administrator roles, or encrypted Git secrets. Do not expose it as an unauthenticated public service.
