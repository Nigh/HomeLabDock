# Recovery status

## Implemented now

The current Server persists node identity metadata in SQLite. Stop the Server before copying its `data` directory, or use a SQLite-aware backup utility so the WAL is included consistently. The Client's persistent identity is stored in its local `/data/identity.json`; keep that volume intact to avoid re-enrollment.

If a Client credential is compromised, select that host in the UI and use **Revoke Client access**. The old token is deleted and its live connection is closed. Issue a new single-use enrollment token and restart the Client with it to enroll a replacement identity.

If the Server is down, existing services continue running, but HomeLabDock reverse SSH is unavailable. Use any separately maintained LAN, VPN, direct SSH, or FRP route. Current data does not yet provide an independent declared inventory or last-known service snapshot.

## Not implemented

Restoring an infrastructure Git repository onto a fresh Server, decrypting SOPS/age secrets, restoring logs/metrics, activating a controlled recovery endpoint, and reconciling split-brain edits are not available yet. Keep independent backups of native service configuration, credentials, and the Server data directory until those workflows ship.
