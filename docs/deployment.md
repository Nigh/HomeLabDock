# Deployment

This is the production deployment guide for a HomeLabDock Server and its Clients. Use the image-only Compose files in `deploy/`; the root `docker-compose.yml` and `deploy/client.compose.yml` remain convenient source-build examples. Never build application images on a deployment host.

## What an Agent needs

The minimum deployment inputs are working SSH aliases for the authorized hosts and the Cloudflare Account ID plus a narrowly scoped Account API Token. The Agent can inspect OS, architecture, Docker/Compose availability, disk space, deployment roots, existing project files, and each host's SSH listener port over those aliases. If the intended Server host, hostname, Zone, or allowed browser identity is not clear from the existing Cloudflare configuration, the Agent will ask only for those choices before publishing the route.

For Cloudflare automation, the token needs Tunnel write, Access applications/policies and Service Tokens write, and DNS write (Zone read is useful for lookup). Specify the Zone, management hostname, and browser identities or groups to allow when these are not discoverable. The token may be placed in a protected local temporary file during deployment; revoke it as soon as Cloudflare configuration is complete. If browser login requires email OTP, the user completes that step.

The Agent does not need a Docker Hub token to pull public images. For private images, provide a read-only registry credential through a protected file. For disconnected or slow hosts, a local Docker daemon is needed to build and export the images. No SSH private key needs to be copied: use the existing SSH agent and aliases.

Deployment does not require changing the existing SSH daemon, its port, firewall rules, or direct SSH configuration. A standard Client only makes outbound HTTPS/WSS requests and forwards SSH to the configured loopback port. It needs no Caddy route. Do not edit or restart Caddy unless the deployment explicitly adds an inbound application there.

## Host tools and SSH target

Check the installed Compose command on each host. Newer Docker installations provide `docker compose`; older installations may provide the standalone `docker-compose` command. Use whichever is installed consistently for `config`, `pull`, `up`, and `ps`. This is a Docker/Compose version difference, not a host-distribution requirement.

The Client's `HOMELABDOCK_SSH_TARGET` is the SSH daemon's loopback address and listening port on that same host, for example `127.0.0.1:22` or `127.0.0.1:65522`. Inspect the actual listener; do not assume it matches the port configured in the operator workstation's SSH alias. Keep the current direct SSH method working and do not change the SSH daemon or firewall to deploy a Client.

## Image source

Use one immutable release or commit tag for Server and Client. The production Compose files take the image repository from `HOMELABDOCK_SERVER_IMAGE` and `HOMELABDOCK_CLIENT_IMAGE`; `HOMELABDOCK_VERSION` selects the tag. Once Docker Hub publishing is configured, the repositories should be `docker.io/<namespace>/homelabdock-server` and `docker.io/<namespace>/homelabdock-client`.

The current release workflow still publishes to GHCR. Docker Hub repositories are not yet configured, so confirm that the selected tag exists there before telling a host to pull it. Enabling Docker Hub release publishing requires the Docker Hub namespace and a repository-scoped publishing token in GitHub Actions secrets.

Compose projects that reference locally loaded image names cannot pull those images from a registry. Confirm that the requested repository and tag are published before using `pull`; otherwise build locally and transfer the image archive. A push to `main` does not publish an image; this repository's workflow publishes to GHCR only for version tags. Docker Hub publishing must be configured separately.

When the target host can reach Docker Hub:

```sh
docker compose --env-file .env -f docker-compose.yml pull
docker compose --env-file .env -f docker-compose.yml up -d
```

When registry access is unreliable, build on the operator's workstation or build host for the target architecture, then transfer the image archive over the existing SSH alias. Run the UI build before Go builds that embed it; the Dockerfile already does this in its web build stage.

```sh
VERSION=<immutable-tag>
docker buildx build --platform linux/amd64 --target server \
  --tag homelabdock/server:"$VERSION" --load .
docker buildx build --platform linux/amd64 --target client \
  --tag homelabdock/client:"$VERSION" --load .
docker save homelabdock/server:"$VERSION" homelabdock/client:"$VERSION" -o homelabdock-images.tar
scp homelabdock-images.tar <ssh-alias>:<private-deploy-directory>/images.tar
ssh <ssh-alias> 'docker load -i <private-deploy-directory>/images.tar'
```

Use `--platform` matching the target host (`linux/amd64` or `linux/arm64`). If the network allows access to Docker Hub but the registry is not yet publishing this version, the local images can be tagged with the configured Docker Hub repository names; no runtime settings belong in the image. The same image tag must be loaded or pullable on each host before starting its Compose project.

## Server on the control-plane host

Create a private project directory with `docker-compose.yml`, `.env`, and `data/`. Copy `deploy/server.host.compose.yml` as `docker-compose.yml`. Copy `.env.example` as a starting point, then keep only the Server and Tunnel settings needed by that file. Set `.env` to mode `0600`, and set `data/` to mode `0700` owned by UID/GID `10001:10001`. On DSM, ACLs can override ordinary mode bits; verify effective permissions on the exact paths (see [Synology notes](synology.md)).

Required `.env` values:

```dotenv
HOMELABDOCK_VERSION=<immutable-tag>
HOMELABDOCK_SERVER_IMAGE=<dockerhub-namespace>/homelabdock-server
HOMELABDOCK_ADMIN_TOKEN=<initial-admin-token>
CLOUDFLARED_VERSION=<pinned-cloudflared-version>
TUNNEL_TOKEN=<tunnel-token>
```

For local-transfer deployments, set `HOMELABDOCK_SERVER_IMAGE=homelabdock/server` and load that exact tag on the NAS. Then validate and start:

```sh
docker compose --env-file .env -f docker-compose.yml config --quiet
docker compose --env-file .env -f docker-compose.yml up -d
```

The Server port is exposed only inside the project network for `cloudflared`; do not publish port 8080 on the NAS. The Tunnel public hostname targets `http://server:8080`. Access should protect browser users with an explicit identity allow policy and machine traffic with a Service Auth policy. Keep the Access Client ID/Secret in a private operator credential file and in each Client's `.env`, not in the image or Git.

## Client on a managed host

Create a private project directory with `docker-compose.yml`, `.env`, and `data/`. Copy `deploy/client.host.compose.yml` as `docker-compose.yml`. Set `.env` to mode `0600`; set `data/` to mode `0700` owned by UID/GID `10001:10001`.

```dotenv
HOMELABDOCK_VERSION=<same-immutable-tag>
HOMELABDOCK_CLIENT_IMAGE=<dockerhub-namespace>/homelabdock-client
HOMELABDOCK_SERVER=https://<management-hostname>
HOMELABDOCK_NODE_NAME=<unique-node-name>
HOMELABDOCK_NODE_TOKEN=<single-use-enrollment-token>
HOMELABDOCK_SSH_TARGET=127.0.0.1:<existing-local-ssh-port>
HOMELABDOCK_ACCESS_CLIENT_ID=<service-token-client-id>
HOMELABDOCK_ACCESS_CLIENT_SECRET=<service-token-client-secret>
```

For local-transfer deployments, use `HOMELABDOCK_CLIENT_IMAGE=homelabdock/client` and the loaded local tag. The Client uses host networking so the loopback SSH target reaches the host's existing SSH daemon. The base Compose file mounts only host `/proc` read-only.

### Docker and PM2 collectors

These collectors are enabled by an opt-in overlay because Docker socket access grants near-root control of the host. The overlay enables Docker and PM2 service discovery while defaulting both log uploads off. Copy `deploy/client.collectors.compose.yml` next to the base Compose file and add the socket's numeric group ID to the private `.env`:

```dotenv
HOMELABDOCK_DOCKER_GID=<output-of-stat--c-%g-/var/run/docker.sock>
HOMELABDOCK_PM2_SNAPSHOT_DIR=/run/homelabdock
```

Use `stat -c '%g' /var/run/docker.sock` for the GID. The Compose overlay joins that group, mounts the socket read-only, and mounts the PM2 snapshot directory read-only. A read-only socket mount still permits Docker API control.

Set `HOMELABDOCK_DOCKER_LOGS=true` or `HOMELABDOCK_PM2_LOGS=true` in `.env` only when the corresponding application logs should be uploaded. Both variables default to `false` in this opt-in overlay.

For PM2, configure one line per approved daemon in `pm2-homes.conf` using `user|PM2_HOME|absolute-path-to-pm2|optional-PATH-prefix`. On systemd hosts, install `scripts/pm2-snapshot.sh` and the units in `deploy/`, create the root-owned mode-`0600` config, enable the timer, and run its service once before starting the Client. On other hosts, use a user crontab entry every minute when available, or `scripts/pm2-snapshot-loop.sh` as a boot-triggered task under the PM2 account. Set `TMPDIR` to a temporary filesystem and use a persistent, container-readable snapshot directory. Same-user helper mode needs no root or `runuser`.

Validate and start the Client with both Compose files:

```sh
docker compose --env-file .env -f docker-compose.yml -f client.collectors.compose.yml config --quiet
docker compose --env-file .env -f docker-compose.yml -f client.collectors.compose.yml up -d
```

For older installations, use `docker-compose` in place of `docker compose`. The two collectors are independent: Docker discovers containers through the host socket; PM2 reads the sanitized snapshot. Neither changes the SSH daemon or Caddy.

The enrollment token is single-use and expires after 30 minutes. After the first connection, the Client stores its long-lived identity in `data/identity.json`; preserve the complete data directory during an ordinary image update. If that identity file is lost, issue a new node-scoped enrollment token in the UI and deploy with a fresh Client data directory. Never reuse one node's identity directory for another node.

## Update, redeploy, and recovery

### Deployment layout

Keep actual SSH aliases and project paths in a private operator inventory, not in this public guide. Each deployment uses private project directories for the Server and Clients:

| Role | Project directory | Compose command |
| --- | --- | --- |
| Server | `<server-project-directory>` | `docker compose` or `docker-compose` |
| Client | `<client-project-directory>` | `docker compose` or `docker-compose` |

Each Client uses `docker-compose.yml` and, when collectors are enabled, `client.collectors.compose.yml`. If a Server project also defines a tunnel or proxy service, target only the Server service during an image update. A host-side PM2 snapshot task is independent of the Client image; update it only when its helper or snapshot path changes. Keep each existing `.env`, `data/`, and collector overlay. Protect `.env` files with mode `0600`.

### Repeatable image update

Use the operator's SSH aliases and private project paths. Check each target's architecture with `uname -m`; do not assume all targets match. Start from a clean checkout and use its full commit hash as the immutable version tag. The Dockerfile builds the embedded UI before Go binaries.

```sh
test -z "$(git status --porcelain)"
VERSION=$(git rev-parse HEAD)
PLATFORM=linux/amd64 # Set this from the target hosts' architectures.
docker buildx build --platform "$PLATFORM" --target server --tag homelabdock/server:"$VERSION" --load .
docker buildx build --platform "$PLATFORM" --target client --tag homelabdock/client:"$VERSION" --load .
docker save --output "/tmp/homelabdock-server-$VERSION.tar" homelabdock/server:"$VERSION"
docker save --output "/tmp/homelabdock-client-$VERSION.tar" homelabdock/client:"$VERSION"
gzip -1 "/tmp/homelabdock-server-$VERSION.tar"
gzip -1 "/tmp/homelabdock-client-$VERSION.tar"
```

Transfer the Client archive to each Client host and the Server archive to the Server host, then load them locally. If `docker` is not on `PATH`, use the executable path discovered on that host.

```sh
SERVER_HOST="server-alias"
CLIENT_HOSTS="client-alias-1 client-alias-2"

for host in $CLIENT_HOSTS; do
  scp "/tmp/homelabdock-client-$VERSION.tar.gz" "$host:/tmp/"
done
scp "/tmp/homelabdock-server-$VERSION.tar.gz" "$SERVER_HOST:/tmp/"

for host in $CLIENT_HOSTS; do
  ssh "$host" "gzip -dc /tmp/homelabdock-client-$VERSION.tar.gz | docker load"
done
ssh "$SERVER_HOST" "gzip -dc /tmp/homelabdock-server-$VERSION.tar.gz | docker load"
```

Set `CLIENT_HOSTS` and `SERVER_HOST` from the private operator inventory before running the transfer commands.

In each listed project directory, change only `HOMELABDOCK_VERSION` in `.env`, then run the matching command:

```sh
[ "$(grep -c '^HOMELABDOCK_VERSION=' .env)" -eq 1 ]
sed -i "s/^HOMELABDOCK_VERSION=.*/HOMELABDOCK_VERSION=$VERSION/" .env
chmod 600 .env

# Run from the Server project's private directory
docker-compose --env-file .env -f docker-compose.yml config --quiet
docker-compose --env-file .env -f docker-compose.yml up -d server

# Run from a Client project with collectors enabled
docker-compose --env-file .env -f docker-compose.yml -f client.collectors.compose.yml config --quiet
docker-compose --env-file .env -f docker-compose.yml -f client.collectors.compose.yml up -d homelabdock-client

# Run from a Client project on a host with the Compose plugin
docker compose --env-file .env -f docker-compose.yml -f client.collectors.compose.yml config --quiet
docker compose --env-file .env -f docker-compose.yml -f client.collectors.compose.yml up -d homelabdock-client
```

Verify the Server `/healthz`, every Client connection and collector status, and direct SSH through each alias. Keep the previous image tag available for rollback; restore its version in `.env` and run the same Compose `up -d` command. Never run `down -v`.

For an update, keep the existing `.env` and `data/` directories, change only `HOMELABDOCK_VERSION`, then pull or transfer the new image and run `docker compose up -d`. Compose replaces only this project's container. Do not run `down -v` for production projects.

For Client recovery, restore its protected `.env` and `data/identity.json` if available, load/pull the selected image, then run `docker compose up -d`. If identity is unavailable, create a fresh enrollment token and replace only that Client's node token. The Server's SQLite data is required to retain the enrolled node credential. For Server recovery, restore the full consistent Server data backup and its private Tunnel environment; a Git checkout or image alone does not restore node credentials, metrics, logs, or the active administrator token. See [recovery](recovery.md).

After deployment, verify the Server health endpoint, Cloudflare Access browser login, each node's connection and fresh metrics, and ordinary direct SSH from the operator workstation. Keep direct SSH as an independent recovery path. Schedule backup/restore and NAS reboot acceptance separately because those checks can interrupt service.
