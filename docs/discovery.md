# Docker service discovery

Docker discovery is an optional Client collector. It reads Docker Engine API `GET /v1.41/containers/json?all=1` through a Unix socket. It does not inspect environment variables, enter containers, or execute commands. It reports container name, image, state, health from Docker's status string, exposed private ports, and Compose project/service labels.

Enable it by mounting the Docker socket into the Client and setting `HOMELABDOCK_DOCKER_SOCKET` to that in-container path:

```yaml
services:
  homelabdock-client:
    environment:
      HOMELABDOCK_DOCKER_SOCKET: /var/run/docker.sock
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
```

The same optional socket also enables Docker stdout/stderr log collection through the Engine logs API. The Client saves per-container timestamp cursors and recent record IDs in its data volume, and queues records before advancing cursors. First observation starts at the current time, so existing container log history is not imported. Each pass handles up to 32 containers and 128 records, rotating through larger lists; responses over 4 MiB are rejected without advancing that container. Unsupported log drivers report collection errors.

The socket provides powerful control of the Docker daemon even when mounted with a filesystem `:ro` flag. Only enable these collectors when that trust boundary is acceptable. Clients without the socket report `disabled`; an inaccessible socket reports an error. The UI retains and labels the last successful snapshot when a later collection fails. Snapshots upload once per minute over the authenticated HTTPS channel and replace the previous snapshot per host.

Compose containers get a stable candidate identity from project, service, and replica labels. Standalone containers use a stable name identity; containers without names fall back to the Docker runtime ID. A redeploy of an unnamed standalone container can therefore appear as a new candidate. Observations are not silently converted into declared services or connections. Operators can compare them with `inventory/services.yaml` and add explicit declarations when appropriate.

Docker socket collection is not available in the default Client Compose file; uncomment its optional mount and set the environment variable deliberately. This is especially important on Synology DSM, where the socket path and permissions vary by installation. PM2, systemd, FRP configuration, process discovery, and host network connection discovery are not implemented yet.
