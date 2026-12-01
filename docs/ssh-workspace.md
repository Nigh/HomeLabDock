# Administrative workspace SSH

The Server image includes an optional OpenSSH daemon on port `2222`. It runs as the unprivileged `homelabdock` account with `/data/workspace` as its home. The listener starts only when `/data/credentials/admin_authorized_keys` exists and is non-empty; an absent or empty file leaves it disabled.

## Provision keys

Add one trusted administrator public key to the key file on the NAS. The private key remains on the operator workstation:

```sh
sudo install -d -o 10001 -g 10001 -m 700 ./data/credentials
sudo install -o 10001 -g 10001 -m 600 /dev/null ./data/credentials/admin_authorized_keys
sudo sh -c 'cat /path/to/operator.pub >> ./data/credentials/admin_authorized_keys'
```

Restart the Server. It generates a distinct OpenSSH host key under `data/credentials/workspace_ssh_host_ed25519_key`, validates the daemon configuration, then starts the listener. Authentication uses public keys only; passwords, agent forwarding, TCP forwarding, tunnels, and X11 forwarding are disabled. Removing all authorized keys and restarting disables the service.

The OpenSSH user is a trusted Server administrator and shares the Server process UID. This grants access to the infrastructure workspace and local runtime data. OpenSSH session contents remain end-to-end encrypted; HomeLabDock records daemon authentication output but does not claim to audit every shell command.

Workspace SSH sessions receive a loopback `HOMELABDOCK_SERVER` URL, the path to the protected current administrator credential file, and `SOPS_AGE_KEY_FILE` pointing to the Server's private age identity. After `labctl secrets init`, the included SOPS and age commands can encrypt and decrypt files using the generated `.sops.yaml` rule without copying the identity. `labctl status`, `labctl logs`, `labctl ssh-config`, and other online commands therefore work from this shell without copying the token into the session environment. `labctl` reads the token file for each invocation, so administrator token rotation takes effect for the next command. The ordinary runtime status files remain available under `runtime/status/` for direct `jq` inspection.

## Cloudflare Tunnel access

In the existing Tunnel, add a Published Application route with the SSH service type, a dedicated hostname such as `ssh-ops.example.com`, and origin `ssh://server:2222`. Add a Cloudflare Access self-hosted application and an allow policy for the intended administrators. Cloudflare requires `cloudflared` on the workstation for non-HTTP services; ordinary HTTPS hostname routing alone does not expose a raw TCP/22 listener. See [Cloudflare's Tunnel routing reference](https://developers.cloudflare.com/tunnel/concepts/routing/) and [SSH client instructions](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/use-cases/ssh/ssh-cloudflared-authentication/).

Install `cloudflared` on the workstation and add:

```ssh-config
Host homelabdock-workspace
    HostName ssh-ops.example.com
    User homelabdock
    ProxyCommand cloudflared access ssh --hostname %h
    HostKeyAlias homelabdock-workspace
    StrictHostKeyChecking yes
```

Verify the fingerprint from the Server's trusted data directory with `ssh-keygen -lf data/credentials/workspace_ssh_host_ed25519_key.pub`, then add that public key under the `homelabdock-workspace` alias in the workstation's `known_hosts`. Keep strict host-key checking enabled. Connect with `ssh homelabdock-workspace`; the shell opens in the Git workspace and supports normal Git, OpenSSH client, `curl`, `jq`, `ripgrep`, `rsync`, `tar`, Zstandard, SOPS, and age tools.

For example, after verifying the fingerprint through the trusted NAS filesystem:

```sh
awk '{print "homelabdock-workspace " $1 " " $2}' data/credentials/workspace_ssh_host_ed25519_key.pub >> ~/.ssh/known_hosts
```

## Direct NAS or LAN access

The production Compose file does not publish the SSH port by default. For local NAS access, add this mapping to the Server service and recreate it:

```yaml
ports:
  - "127.0.0.1:2222:2222"
```

For access from another trusted LAN machine, bind the port to the NAS's private LAN address and restrict it with the NAS firewall. Use the NAS address and port `2222` in SSH config; the SSH host key alias remains `homelabdock-workspace`. Do not publish this port to the public Internet.

The web UI and Client reverse SSH transport remain separate services. This workspace listener does not relay into managed hosts; use `labctl ssh-config` or `labctl dial` for those destinations.
