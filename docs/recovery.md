# Recovery status

## Implemented now

The current Server persists node identity metadata in SQLite. Its database, WAL, logs, metrics, workspace, settings, credentials, and SSH host key live under the Server data directory. Client credentials and offline queues live in each Client's own `/data` volume.

For production image selection, Docker Hub pulls or local image transfer, and the image-only Server/Client manifests, see the [deployment guide](deployment.md). Keep each host's `.env` and data directory outside Git.

### Create and restore a Server backup

Run these commands from the directory containing the active `docker-compose.yml`, with the Compose environment loaded. Use an account that can control Docker. The backup script stops the `server` service before archiving so SQLite WAL data and segment maintenance are quiescent, then restarts it only if it was running beforehand:

```sh
./scripts/backup.sh /secure-backups/homelabdock-$(date +%Y%m%d).tar.gz
```

The archive is created with mode `0600`; existing archives are never overwritten. Keep it outside the live data directory. It contains credentials and the age decryption identity, so encrypt it with an independent recovery key before moving it off the NAS. The active administrator token is included in `/data/config/admin-token.json` and should be recovered from the protected Server data backup; the Cloudflare Tunnel token still comes from the deployment environment and must be backed up separately. Keep an independent protected copy of the age identity as well. To export it without copying files as root, mount a separate protected host directory at `/recovery` in the Server container, writable only by the Server UID, then run:

```sh
docker compose exec server labctl secrets export --output /recovery/age-identity.txt
```

The command refuses existing destinations and paths inside `/data` or the Git workspace, validates the stored identity, and creates the export with mode `0600`. Store it independently of the NAS; protect the backup directory with the same care as other recovery credentials. To restore it, use `labctl secrets init --import /path/to/age-identity.txt` on a fresh Server before encrypting new files.

The backup script uses a temporary root-owned container from the deployed Server image to read the private data directory. Docker access is required; the helper has no network and the data directory is read-only.

To restore on a replacement NAS, first restore the Compose project and its `.env`, then run:

```sh
./scripts/restore.sh /secure-backups/homelabdock-YYYYMMDD.tar.gz
```

Restore stages and validates archive paths before stopping the Server, replaces the data directory, runs a one-shot ownership repair as container root to set Server UID `10001`, and retains the previous data directory as `data.before-restore-TIMESTAMP`. It restarts the Server only if it was running when restore began. Restore only archives created by this project; the scripts reject links and special files. For a custom data bind mount, set `HOMELABDOCK_BACKUP_DATA_DIR` to the host path used by the Compose file for both commands.

If the Server container uses a deliberate custom UID/GID, set `HOMELABDOCK_DATA_UID` and `HOMELABDOCK_DATA_GID` for restore; the defaults remain `10001:10001`.

Back up each Client's `/data` volume separately if preserving its node identity and unsent telemetry is important. If a Client volume is lost, revoke/re-enroll that node. Test restoring a backup on a spare host before relying on it for disaster recovery.

If a Client credential is compromised, select that host in the UI and use **Revoke Client access**. The old token is deleted and its live connection is closed. Issue a new single-use enrollment token and restart the Client with it to enroll a replacement identity.

If the Server is down, existing services continue running, but HomeLabDock reverse SSH is unavailable. Use any separately maintained LAN, VPN, direct SSH, or FRP route. The workspace keeps current machine-readable host, service, and connection state in `runtime/status/`, which is generated locally and excluded from Git. Host status files include declared hosts even before enrollment; hosts without a Client observation remain `unknown` with no fabricated last-seen time. A compact `snapshots/state-YYYY-MM-DD.json` is committed with the workspace once per UTC day, with an update after inventory edits. Use the most recent snapshot as last-known context; it is not a substitute for checking the live host.

### Explicitly switch Clients to a recovery Server

Clients use exactly one `HOMELABDOCK_SERVER` URL and do not fail over automatically. Before activating a recovery Server, stop or fence the original Server so two controllers cannot accept node connections at once. After the recovery Server is ready, either point the existing Cloudflare hostname at it or change each Client's protected environment file to the recovery URL. For a source-build Client, keep using `deploy/client.compose.yml`; for an image-only production Client, run the command from that host's project directory:

```sh
docker compose --env-file .env -f docker-compose.yml up -d --force-recreate homelabdock-client
```

A full Server data restore preserves the node credential database, so existing Client `identity.json` files remain valid. A Git-only restore creates a fresh database and does not restore node credentials. In that case, enroll each host on the recovery Server, stop its Client, back up its `/data` volume, remove only `/data/identity.json`, set the new one-time token in the protected Client environment file (`HOMELABDOCK_NODE_TOKEN` for the image-only manifest or `HOMELABDOCK_ENROLLMENT_TOKEN` for the source-build example), and recreate the Client. Keeping the rest of `/data` preserves queued logs, telemetry, and collection cursors. Enrollment tokens and environment files must stay outside Git.

When the original Server returns, keep Clients on the chosen active Server while reconciling workspace changes. Fetch and resolve Git divergence, decide which Server data set is authoritative, then change Client URLs or the Cloudflare origin explicitly. HomeLabDock does not automatically switch back or merge SQLite state between Servers.

## Git workspace restore

A fresh Server can import the declared workspace from its private Git remote: install its repository Deploy Key and verified GitHub host key under `/data/credentials`, set `HOMELABDOCK_GIT_REMOTE`, start the Server, then use **Git → Sync now** or `labctl sync run`. See [Git setup](git-sync.md). Same-path local content that differs from the remote stops import and remains on disk for manual reconciliation.

Git restores inventory, committed deployment files, `AGENTS.md`, operations notes, access metadata, and encrypted files already committed there. It does not restore SQLite node credentials, metric history, historical logs, uncommitted workspace content, or other Server data. Restore those from the full `/data` backup above, including `config/admin-token.json`. Client recovery from a Git-only Server restore requires per-host re-enrollment as described above.

If the old Server returns after offline edits, fetch and resolve any divergence manually before resuming synchronization. There is no automatic failover or split-brain controller. Existing managed services continue independently while HomeLabDock is unavailable.
