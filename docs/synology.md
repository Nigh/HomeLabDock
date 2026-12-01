# Synology DSM deployment

This guide describes the supported Compose shape for a Synology NAS. It has not been validated on a physical DSM device; verify Container Manager availability and volume permissions on the exact NAS model before relying on it for recovery.

## Prerequisites

- A DSM model and release that offer **Container Manager** in Package Center. Check the exact NAS model in Synology's [Container Manager applied-model list](https://www.synology.com/en-global/dsm/packages/ContainerManager); package availability varies by model and release. DSM 7.2 replaced the older Docker package with Container Manager.
- An `amd64` or `arm64` NAS. HomeLabDock images target both architectures.
- A shared folder reserved for this project, for example `docker/homelabdock`.
- A public HTTPS hostname routed through Cloudflare Tunnel. The NAS does not need a public inbound SSH port for Client connectivity.

Synology's [Project guide](https://kb.synology.com/en-global/DSM/help/ContainerManager/docker_project) describes uploading a Compose file into a project path, building, starting, stopping, and updating a project. The project path is the base for relative mounts such as `./data:/data`.

## Deploy the Server and Tunnel

1. Install Container Manager from Package Center. Create a shared project directory such as `docker/homelabdock` and create a `data` subdirectory beside the Compose file.
2. Put a repository checkout or complete source release in that directory, including `docker-compose.yml`, `Dockerfile`, `go.mod`, and `web/`. Copy `.env.example` to `.env`; edit it locally in File Station or transfer it over a trusted LAN path. Do not commit or share this file.
3. Set `HOMELABDOCK_ADMIN_TOKEN` to a freshly generated 64-character hexadecimal token (use `labctl generate-token` on a workstation or `openssl rand -hex 32`). Set `TUNNEL_TOKEN` from the intended Cloudflare Tunnel and keep the pinned `CLOUDFLARED_VERSION`. Keep `.env` private.
4. Give the Server's `data` directory read/write access to the container's UID `10001` (GID `10001`) and keep the mounted directory mode private (for example `0700`). OpenSSH strict mode checks this parent directory before accepting workspace keys, so group/world-writable permissions make admin SSH authentication fail. Keep the parent shared folder and unrelated data private. DSM ACLs and Container Manager volume permissions both affect bind mounts; verify the effective access on the exact subdirectory instead of making a broad share writable. Synology documents this in [volume permission troubleshooting](https://kb.synology.com/en-global/DSM/tutorial/Docker_container_cant_access_the_folder_or_file).
5. In **Container Manager → Project → Create**, choose the project directory and its `docker-compose.yml`, then build and start the project. The compose file builds the Server image on the NAS. Native builds can be slow and memory-intensive on small NAS models. If a published multi-architecture HomeLabDock release image is available, it can be used instead by changing the project file's Server image to the published GHCR tag and removing its `build` section; do not use `dev` as a release tag.
6. In Cloudflare Zero Trust, route the tunnel's public hostname to `http://server:8080`. Keep the Server port internal to the Compose project; do not publish it directly from the NAS. Set a Cloudflare Access policy for the browser. Clients can additionally use Access service-token variables when that policy requires them.
7. Open the HTTPS hostname, sign in with the administrator token, and enroll each Client using its own one-time token.

The project network uses service-name DNS, so `cloudflared` can reach `server` without a published NAS port. Cloudflare Tunnel proxies HTTP(S)/WSS here; it does not expose a raw public SSH port.

## Run a Client on the NAS

The NAS can also be a managed host. DSM's SSH daemon must be enabled for the default `127.0.0.1:22` Client target. In DSM, open **Control Panel → Terminal & SNMP → Terminal**, enable SSH, and choose the desired port. If it is not `22`, set `HOMELABDOCK_SSH_TARGET` to `127.0.0.1:<port>`. Synology documents SSH setup and key login in its [SSH service guide](https://kb.synology.com/en-eu/DSM/help/DSM/AdminCenter/system_terminal) and [key-pair guide](https://kb.synology.com/en-global/DSM/tutorial/How_to_log_in_to_DSM_with_key_pairs_as_admin_or_root_permission_via_SSH_on_computers). Do not expose that SSH port to the public Internet just for HomeLabDock; the Client connects outbound.

For a source build, place a repository checkout in a private NAS shared-folder path. Use the repository's `deploy` directory as the Client Project path so the Compose build context `..` resolves to the repository root. Create `deploy/data` and a private `deploy/.env` containing:

```dotenv
HOMELABDOCK_SERVER=https://ops.example.com
HOMELABDOCK_NODE_NAME=home-nas
HOMELABDOCK_ENROLLMENT_TOKEN=the-one-time-token-from-HomeLabDock
HOMELABDOCK_SSH_TARGET=127.0.0.1:22
HOMELABDOCK_VERSION=dev
```

Set `deploy/data` permissions for UID/GID `10001`. Create and start the Client as a separate Container Manager project. Do not copy the Compose file alone unless you also change its build context to a directory containing the repository source. The Client uses `network_mode: host`, which Container Manager supports as sharing the host network namespace; this lets the Client reach DSM's loopback SSH listener. See Synology's [network mode reference](https://kb.synology.com/en-us/DSM/help/ContainerManager/docker_network).

Do not set `pid: host` or privileged mode for the normal NAS Client. Its read-only `/proc` mount provides the configured host metrics without exposing the host root filesystem. To monitor NAS containers, first verify the Docker socket path and permissions on that DSM installation, then deliberately enable the optional socket mount in `deploy/client.compose.yml`. Docker socket access is highly privileged; `:ro` on the socket mount does not make Docker API requests read-only.

## DSM collector support

The normal Client Compose file does not mount the Docker socket, DSM system bus, journal, PM2 sockets, or host filesystem. Therefore:

- Host metrics and SSH relay are the intended baseline.
- Docker discovery and Docker logs require an explicitly configured Engine socket path and usable socket permissions. Synology paths and permissions vary; a failed connection appears as a collector error.
- systemd, journal, and PM2 collectors are not assumed to work on DSM. They require their respective native tools, sockets, users, and mounts. Do not mount broad host-control interfaces simply to make a collector green.
- FRP configuration discovery works only for configuration files explicitly mounted read-only. It reports configuration evidence, not tunnel health.

Check the Settings and host detail views for Client connection state, last observation, and collector errors. An unavailable collector means **unknown or unavailable data**, not that the corresponding DSM service is down.

## Backups and recovery

Keep the project directory, `.env`, and Server `data` directory in separate backup planning. The data directory contains SQLite, logs, metrics, workspace state, and credentials. Never copy the live SQLite database as an ordinary file backup while the Server is running.

For a consistent backup using the repository scripts, run `scripts/backup.sh` from a host with Docker Compose access to the active project; it stops the Server before creating the archive and restarts it afterward if it was running. If the installed DSM Container Manager does not provide the Docker Compose CLI used by the script, stop the Server project in Container Manager, back up the complete `data` directory and project `.env` with the NAS backup tooling, then start the project again. Restore by stopping the project, restoring those files, repairing the `data` directory's UID/GID permissions, and starting it again. Test the restore on a spare directory or NAS before relying on it.

Back up the Cloudflare Tunnel token and age recovery identity separately. A Git clone restores declared inventory and operational knowledge, but it does not restore node credentials, SQLite history, or retained logs. See [recovery](recovery.md) for the full Server backup and Git recovery boundaries.

## Acceptance checklist

Before relying on a DSM installation, verify on that NAS:

1. Container Manager starts both Server and `cloudflared` after a DSM reboot.
2. `https://ops.example.com/healthz` succeeds and the browser login works through the Tunnel.
3. A NAS Client appears online and reports fresh host metrics.
4. An external workstation reaches the NAS through its HomeLabDock SSH alias with strict host-key verification enabled.
5. Optional Docker collection either returns real container observations or reports a visible collector error when disabled/inaccessible.
6. A stopped-Server backup can be restored and the workspace, age identity, and administrator login are recovered.

These checks are a manual DSM acceptance procedure, not results claimed by the local Docker E2E suite. Neither the local suite nor CI simulates DSM ACLs, NAS storage behavior, or a real Cloudflare/cross-border route.
