# Local Docker acceptance environment

This stack runs one Server, two Clients, two isolated OpenSSH endpoints, a sample HTTP service, and a local bare Git remote. It uses bridge networking and does not exercise Cloudflare Tunnel or cross-border connectivity.

## Start

1. Create a local env file and an SSH key. Keep both private files out of Git:

   ```sh
   cp deploy/e2e.env.example .env.e2e
   chmod 600 .env.e2e
   ssh-keygen -t ed25519 -f ./e2e-operator -N ''
   ```

   Set `HOMELABDOCK_ADMIN_TOKEN` to at least 32 random characters and `HOMELABDOCK_E2E_PUBLIC_KEY` to the contents of `e2e-operator.pub` in `.env.e2e`.

2. Start the Server and local Git remote:

   ```sh
   docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . up -d --build server
   ```

3. Open `http://127.0.0.1:18080`, sign in, create one-time enrollment tokens for `e2e-cn` and `e2e-us`, and put them in `.env.e2e` as `HOMELABDOCK_E2E_CN_TOKEN` and `HOMELABDOCK_E2E_US_TOKEN`.

4. Start both SSH endpoints, Clients, and sample HTTP service:

   ```sh
   docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . up -d --build
   ```

   The Clients persist exchanged credentials in named volumes. After first enrollment, the one-time token fields can be blanked.

## Exercise the workflow

Confirm both hosts appear connected. The following minimal service inventory declares `sample-web` as external and probes it from both managed network locations without claiming it runs on either host:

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
ssh -i ./e2e-operator -o ProxyCommand='labctl dial e2e-cn %p' ops@e2e-cn hostname
scp -i ./e2e-operator -o ProxyCommand='labctl dial e2e-cn %p' ./docker-compose.yml ops@e2e-cn:/tmp/
```

Edit an inventory file and trigger Git sync. The bare remote lives at `/data/e2e-git-remote.git` on the shared test volume; it is not a GitHub backup.

## Reset

```sh
docker compose --env-file .env.e2e -f deploy/e2e.compose.yml --project-directory . down -v
rm -f .env.e2e e2e-operator e2e-operator.pub
```

Do not mount the host Docker socket. Test SSH containers generate disposable host keys. This local stack does not verify Synology DSM compatibility or Cloudflare behavior.
