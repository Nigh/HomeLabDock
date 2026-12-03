# Synology DSM notes

Use the common [deployment guide](deployment.md) for image selection, Docker Compose version differences, environment files, SSH target ports, Cloudflare configuration, updates, and recovery. This page contains only DSM-specific checks.

## Container Manager and storage

Container Manager availability varies by NAS model and DSM release. Check Synology's [applied-model list](https://www.synology.com/en-global/dsm/packages/ContainerManager) before deployment. Its Project UI imports a Compose file and uses the selected project directory as the base for relative mounts; see Synology's [Project guide](https://kb.synology.com/en-global/DSM/help/ContainerManager/docker_project).

DSM shared-folder ACLs can affect bind mounts independently of ordinary Unix mode bits. For the HomeLabDock data directory, grant the container UID/GID `10001:10001` access and keep the directory private. Verify the effective permissions on the exact project subdirectory; do not make the shared folder broadly writable. Synology documents this in [volume permission troubleshooting](https://kb.synology.com/en-global/DSM/tutorial/Docker_container_cant_access_the_folder_or_file).

## Client observations

The standard Client needs only host networking and a read-only `/proc` mount. DSM's Docker Engine socket location and permissions vary; Docker socket access grants near-root control even when mounted `:ro`, so enable Docker discovery only after checking the specific installation and authorizing that access.

Do not assume DSM provides Linux systemd, journal, or PM2 interfaces. A missing collector is unavailable data, not evidence that a DSM service is down. Leave privileged mode, host PID, broad host mounts, and unneeded sockets disabled.

## DSM acceptance

Physical DSM behavior is not covered by local tests. On the target NAS, verify after deployment that Container Manager restarts the projects after DSM reboot, bind-mount permissions remain correct, the Server and Client return online, and a consistent backup can be restored. Keep the existing SSH access path available during those checks.
