# Local Docker acceptance environment

This stack runs one Server, two Clients, two isolated OpenSSH endpoints, a sample HTTP service, and a local bare Git remote. It uses bridge networking and does not exercise Cloudflare Tunnel or cross-border connectivity.

## Start

1. Create a local env file and two distinct SSH keys. Keep private files out of Git:

   ```sh
   cp deploy/e2e.env.example .env.e2e
   chmod 600 .env.e2e
   ssh-keygen -t ed25519 -f ./e2e-node-operator -N ''
   ssh-keygen -t ed25519 -f ./e2e-admin -N ''
   install -m 0644 /dev/null ./e2e-client-known_hosts
   ```

   Set `HOMELABDOCK_ADMIN_TOKEN` to at least 32 random characters, `HOMELABDOCK_E2E_PUBLIC_KEY` to `e2e-node-operator.pub`, `HOMELABDOCK_E2E_ADMIN_PUBLIC_KEY` to `e2e-admin.pub`, `HOMELABDOCK_E2E_OPERATOR_KEY` to the absolute path of the operator private key, and `HOMELABDOCK_E2E_CLIENT_KNOWN_HOSTS` to an absolute path for the Client trust file. Keep both private files outside Git.

2. Start the Server and local Git remote:

   ```sh
   docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . up -d --build server
   ```

3. Open `http://127.0.0.1:18080`, sign in, create one-time enrollment tokens for `e2e-cn` and `e2e-us`, and put them in `.env.e2e` as `HOMELABDOCK_E2E_CN_TOKEN` and `HOMELABDOCK_E2E_US_TOKEN`.

4. Prepare Client-side terminal trust. Start the disposable SSH endpoints, then add their generated public keys to the configured known-hosts file:

   ```sh
   docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . up -d ssh-test-a ssh-test-b
   docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . exec -T ssh-test-a cat /etc/ssh/ssh_host_ed25519_key.pub | awk '{print "ssh-test-a " $1 " " $2}' >> ./e2e-client-known_hosts
   docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . exec -T ssh-test-b cat /etc/ssh/ssh_host_ed25519_key.pub | awk '{print "ssh-test-b " $1 " " $2}' >> ./e2e-client-known_hosts
   ```

   These keys are disposable and trusted only for this local test. The operator key must match `HOMELABDOCK_E2E_PUBLIC_KEY` and stay outside Git.

5. Start both Clients and the sample HTTP service:

   ```sh
   docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . up -d --build
   ```

   The initializer copies the private key and known-hosts file into a named volume owned by the Client UID; the Clients mount it read-only. The Clients persist exchanged credentials in separate named volumes. After first enrollment, the one-time token fields can be blanked.

## Exercise the workflow

The automated `make e2e-compose` acceptance additionally disconnects one Client container from the bridge network while leaving the Server and peer Client running. It verifies the disconnected state, queues a new log line in the isolated Client, reconnects the same container, and checks automatic reconnect and exactly-once log replay. This is a local link-loss simulation, not a test of Cloudflare or cross-border networks.

Confirm both hosts appear connected. When a Client has the strict terminal capability, the Host detail panel's **Open SSH terminal** starts OpenSSH on that Client; the Server relays terminal bytes and can observe plaintext. The Compose acceptance also logs into the administrative workspace SSH service with strict host-key checking, rotates the administrator token without restarting SSH, initializes SOPS/age, and encrypts/decrypts a test secret in the workspace. The following minimal service inventory declares `sample-web` as external and probes it from both managed network locations without claiming it runs on either host:

```yaml
schema_version: 1
services:
  - id: sample-web
    name: Sample web endpoint
    external: true
    type: http
    runtime: docker
    endpoints: [http://sample-web:80/]
    ports: [80]
    health_check:
      type: http
      target: http://sample-web:80/
      probe_host_ids: [e2e-cn, e2e-us]
```

Export disposable SSH host keys into the workstation trust file:

```sh
mkdir -p ~/.ssh
docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . exec -T ssh-test-a cat /etc/ssh/ssh_host_ed25519_key.pub | awk '{print "e2e-cn " $1 " " $2}' >> ~/.ssh/known_hosts
docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . exec -T ssh-test-b cat /etc/ssh/ssh_host_ed25519_key.pub | awk '{print "e2e-us " $1 " " $2}' >> ~/.ssh/known_hosts
```

Set `HOMELABDOCK_SERVER=http://127.0.0.1:18080` and `HOMELABDOCK_ADMIN_TOKEN` in the workstation environment, then run:

```sh
labctl refresh e2e-cn
ssh -i ./e2e-node-operator -o ProxyCommand='labctl dial e2e-cn %p' ops@e2e-cn hostname
scp -i ./e2e-node-operator -o ProxyCommand='labctl dial e2e-cn %p' ./docker-compose.yml ops@e2e-cn:/tmp/
```

To test the optional administrative workspace daemon, verify its generated host key fingerprint, add its public key under the `homelabdock-workspace` alias in `known_hosts`, then connect through the loopback-only test port:

```sh
docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . exec -T server ssh-keygen -lf /data/credentials/workspace_ssh_host_ed25519_key.pub
docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . exec -T server cat /data/credentials/workspace_ssh_host_ed25519_key.pub | awk '{print "homelabdock-workspace " $1 " " $2}' >> ~/.ssh/known_hosts
ssh -i ./e2e-admin -p 2222 -o HostKeyAlias=homelabdock-workspace -o StrictHostKeyChecking=yes -o UserKnownHostsFile=~/.ssh/known_hosts homelabdock@127.0.0.1 pwd
```

The command should print `/data/workspace`. Edit an inventory file and trigger Git sync. The bare remote lives on a separate Docker volume from Server data, so the acceptance can verify a fresh Server restoring declared inventory from Git alone. It is a local test remote, not a GitHub backup. The automated test also exercises full Server backup/restore; both paths are distinct.

## Reset

```sh
docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . down -v
rm -f .env.e2e e2e-node-operator e2e-node-operator.pub e2e-admin e2e-admin.pub
```

Do not mount the host Docker socket. Test SSH containers generate disposable host keys. This local stack does not verify Synology DSM compatibility or Cloudflare behavior.
