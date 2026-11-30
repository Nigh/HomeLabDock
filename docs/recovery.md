# Recovery status

## Implemented now

The current Server persists node identity metadata in SQLite. Stop the Server before copying its `data` directory, or use a SQLite-aware backup utility so the WAL is included consistently. The Client's persistent identity is stored in its local `/data/identity.json`; keep that volume intact to avoid re-enrollment.

If a Client credential is compromised, select that host in the UI and use **Revoke Client access**. The old token is deleted and its live connection is closed. Issue a new single-use enrollment token and restart the Client with it to enroll a replacement identity.

If the Server is down, existing services continue running, but HomeLabDock reverse SSH is unavailable. Use any separately maintained LAN, VPN, direct SSH, or FRP route. The workspace keeps current machine-readable host, service, and connection state in `runtime/status/`, which is generated locally and excluded from Git. A compact `snapshots/state-YYYY-MM-DD.json` is committed with the workspace once per UTC day, with an update after inventory edits. Use the most recent snapshot as last-known context; it is not a substitute for checking the live host.

## Git workspace restore

A fresh Server can import the declared workspace from its private Git remote: install its repository Deploy Key and verified GitHub host key under `/data/credentials`, set `HOMELABDOCK_GIT_REMOTE`, start the Server, then use **Git → Sync now** or `labctl sync run`. See [Git setup](git-sync.md). Same-path local content that differs from the remote stops import and remains on disk for manual reconciliation.

Git restores inventory, committed deployment files, `AGENTS.md`, operations notes, access metadata, and encrypted files already committed there. It does not restore SQLite users or node credentials, metric history, historical logs, uncommitted workspace content, or other Server data. Restore those from a separate consistent `/data` backup. Keep the administrator token separately. Age/SOPS identity provisioning, automatic restore orchestration and recovery endpoint activation are not yet implemented.

If the old Server returns after offline edits, fetch and resolve any divergence manually before resuming synchronization. There is no automatic failover or split-brain controller. Existing managed services continue independently while HomeLabDock is unavailable.
