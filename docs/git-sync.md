# Infrastructure Git workspace

The Server creates a normal Git working tree at `$HOMELABDOCK_DATA_DIR/workspace`. YAML under `inventory/` is the declared-state source of truth. Runtime logs and SQLite state stay outside Git. The workspace remains usable with ordinary Git after the Server is unavailable.

## Configure a private GitHub remote

1. Create a private repository for infrastructure configuration. Do not put raw historical logs, databases, private keys, or plaintext credentials in it.
2. Create a repository-scoped Deploy Key. Enable write access only if HomeLabDock should push. Keep the private key outside the workspace.
3. Verify GitHub's SSH host key through a trusted channel, then place the verified entry in `/data/credentials/github_known_hosts`. Do not trust an unverified `ssh-keyscan` result.
4. Install files under the Server's persistent data volume and restrict permissions:

   ```sh
   sudo install -d -o 10001 -g 10001 -m 0700 ./data/credentials
   sudo install -o 10001 -g 10001 -m 0600 ./github_deploy_key ./data/credentials/github_deploy_key
   sudo install -o 10001 -g 10001 -m 0600 ./github_known_hosts ./data/credentials/github_known_hosts
   ```

5. Set `HOMELABDOCK_GIT_REMOTE=git@github.com:OWNER/PRIVATE_REPO.git` and optionally `HOMELABDOCK_GIT_BRANCH=main`, then restart the Server. The key and known-hosts paths default to `/data/credentials/github_deploy_key` and `/data/credentials/github_known_hosts`.
6. Check **Git** in the UI or run `labctl sync status`. Trigger a sync with `labctl sync run`.

On startup and every five minutes the Server fetches, commits workspace edits, fast-forwards when the local branch is behind, and pushes when it is ahead. It never force-pushes. If histories diverge, it preserves both histories, stops synchronization, and reports the conflict for manual resolution. A failed push leaves the local commit in place for retry.

The first sync imports an existing remote when generated starter files do not conflict with it. If a local file differs from a same-named remote file, sync stops and reports the path; move or reconcile both versions explicitly before retrying. Automatic commits stage the workspace and scan staged text for common credentials. SOPS files with encrypted contents can be committed, but SOPS/age encryption and key generation are not yet implemented by HomeLabDock. The scanner is heuristic, blocks files over 1 MiB for review, and cannot guarantee secret detection.

## Manual Git coordination

The UI inventory editor, Operations view, and automatic sync use the workspace lock file. For a multi-command Git session while automatic sync is enabled, hold that same Linux `flock` lock around the sequence:

```sh
cd /data/workspace
flock .homelabdock.lock sh -c 'git status --short && git add inventory && git commit -m "Update declared services" && git push'
```

Do not run `git push --force`. Resolve conflicts with normal Git tools, preserving both sides, then run sync again. The lock coordinates HomeLabDock with cooperating shell commands; a Git process that ignores this lock can still contend for the worktree.

## Offline maintenance and recovery

The repository contains inventory, configuration, `AGENTS.md`, access metadata, operations knowledge, and daily compact last-known state snapshots. Current machine-readable status is generated under `runtime/status/` and ignored by Git. Clone or pull the repository on an operator workstation and use its documented direct/LAN/FRP SSH routes when the Server is down. HomeLabDock does not yet generate or manage age identities. Keep a separately backed up age identity if the repository uses SOPS.

Restoring this workspace from Git on a fresh Server is available by configuring the same remote and credentials, then running a sync. Conflicting generated local files stop import rather than being discarded. This restores declared files only: historical logs, metrics, SQLite users and node credentials, and other data under the Server data directory require a separate backup. There is no automatic failover controller; do not point Clients at multiple Servers without explicitly changing configuration.

## Current boundaries

- The GitHub credential is a Deploy Key outside the workspace. The age identity and SSH host keys are separate credentials.
- The Server process can read the Deploy Key and all local workspace files. Repository encryption does not protect a running compromised Server.
- Direct manual Git commands must cooperate with `.homelabdock.lock` to avoid contention with automatic operations.
- Remote Git transport uses SSH with strict host checking and a dedicated known-hosts file. HTTPS remotes are rejected.
