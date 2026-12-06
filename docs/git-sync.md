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

5. Set `HOMELABDOCK_GIT_REMOTE=git@github.com:OWNER/PRIVATE_REPO.git` and optionally `HOMELABDOCK_GIT_BRANCH=main`, or enter the repository URL and branch in **Settings → Workspace and recovery**. UI changes are saved for the next Server restart. The UI accepts GitHub SSH URLs only; credentials are never entered there. The key and known-hosts paths default to `/data/credentials/github_deploy_key` and `/data/credentials/github_known_hosts`.
6. Check **Git** in the UI or run `labctl sync status`. Trigger a sync with `labctl sync run`.

On startup and every five minutes the Server fetches, commits workspace edits, fast-forwards when the local branch is behind, and pushes when it is ahead. It never force-pushes. If histories diverge, it preserves both histories, stops synchronization, and reports the conflict for manual resolution. A failed push leaves the local commit in place for retry.

Settings saved through the UI live in `/data/config/git-workspace.json` with mode `0600`; they override `HOMELABDOCK_GIT_REMOTE` and `HOMELABDOCK_GIT_BRANCH` at startup. **Use environment values** removes the saved override so the Compose environment applies on the next restart. Remote changes do not alter the active Git client until that restart. The configured remote is restricted to a GitHub SSH URL; the repository Deploy Key and verified host key remain separate local files.

The first sync imports an existing remote when generated starter files do not conflict with it. If a local file differs from a same-named remote file, sync stops and reports the path; move or reconcile both versions explicitly before retrying. Automatic commits stage the workspace and scan staged text for common credentials. Initialize a private age identity with `docker compose exec server labctl secrets init`. To make an independent protected copy, mount a secure backup directory outside `/data` and the Git workspace at `/recovery`, then run `docker compose exec server labctl secrets export --output /recovery/age-identity.txt`. Export refuses overwrites and creates a mode-0600 file. To restore one, put the independently-backed-up identity in the data volume with permissions `0600` and run `docker compose exec server labctl secrets init --import /data/credentials/recovery-identity.txt`. Init and export fail rather than replacing an existing identity or `.sops.yaml`. The identity lives under `/data/credentials/age-identity.txt`; only its public recipient is written to `.sops.yaml`.

The Server administrative SSH workspace includes the maintained SOPS and age CLIs and sets `SOPS_AGE_KEY_FILE` to its protected identity after `labctl secrets init`. Run SOPS directly in that workspace to encrypt files matching the generated rule. On a workstation instead, install SOPS and age and copy the identity only when needed to a permission-restricted location:

```sh
install -m 600 /secure-backup/age-identity.txt ~/.config/sops/age/keys.txt
SOPS_AGE_KEY_FILE="$HOME/.config/sops/age/keys.txt" sops --encrypt --in-place secrets/database.sops.yaml
```

SOPS encrypts the existing YAML in place; do not stage it before encryption. Verify the file contains `ENC[AES256_GCM,...]` values and metadata, then let the Server's pre-commit scanner inspect it. To decrypt, use `sops secrets/database.sops.yaml` interactively or redirect output to a secure destination with restrictive permissions. Avoid placing decrypted copies in the workspace. SOPS/age prevents repository disclosure from revealing ciphertext contents, but a compromised running Server with access to the identity can decrypt them.

The scanner permits SOPS-shaped AES256_GCM values when the staged text also contains a format-level metadata marker and encrypted SOPS MAC. It recognizes the metadata layouts used by YAML, JSON, dotenv, and INI files without relying on the filename extension. Matched ciphertext is removed from the text passed to common credential checks, so plaintext values alongside SOPS metadata remain blocked, including quoted JSON keys. This is a structural heuristic, not cryptographic validation; it blocks files over 1 MiB for manual review and cannot guarantee detection of arbitrary secrets. Review all changes before committing.

## Browser SSH terminal

The Host detail panel opens an authenticated browser terminal only when the connected Client advertises terminal support. Configure the Client's fixed `HOMELABDOCK_SSH_TARGET`, a trusted `HOMELABDOCK_SSH_KNOWN_HOSTS` file, and optionally `HOMELABDOCK_SSH_IDENTITY`. Verify each host-key fingerprint through a trusted route before adding it; `ssh-keyscan` alone does not authenticate a key. Strict host-key checking is always enabled. The browser supplies a username, not a host or port; the Client's OpenSSH process connects only to its configured endpoint. Clients allow four terminal sessions each, and the Server allows eight relayed sessions globally.

Each entry must match the hostname and port in `HOMELABDOCK_SSH_TARGET`; OpenSSH uses the bare hostname for port 22 and `[host]:port` for non-default ports.

Keep the known-hosts file regular, non-symlinked, and not group/world writable. The optional identity must be a regular, non-symlink file with mode `0600` or stricter and readable by the Client's OS user. In Compose, mount these files read-only and set their container paths. The identity remains on the Client and is never sent to the browser. Without an identity, OpenSSH can prompt for a host account password when host policy permits it. The Server relays plaintext terminal input and output in memory; it can observe them, but does not persist or log payloads. Audit records session open/close metadata only.

## Manual Git coordination

The UI inventory editor, Operations view, and automatic sync use the workspace lock file. For a multi-command Git session while automatic sync is enabled, hold that same Linux `flock` lock around the sequence:

```sh
cd /data/workspace
flock .homelabdock.lock sh -c 'git status --short && git add inventory && git commit -m "Update declared services" && git push'
```

Do not run `git push --force`. Resolve conflicts with normal Git tools, preserving both sides, then run sync again. The lock coordinates HomeLabDock with cooperating shell commands; a Git process that ignores this lock can still contend for the worktree.

## Offline maintenance and recovery

The repository contains inventory, configuration, `AGENTS.md`, access metadata, operations knowledge, and daily compact last-known state snapshots. Current machine-readable status is generated under `runtime/status/` and ignored by Git. Clone or pull the repository on an operator workstation and use its documented direct/LAN/FRP SSH routes when the Server is down. Restore SOPS decryption separately from Git using the independently backed-up age identity.

Restoring this workspace from Git on a fresh Server is available by configuring the same remote and credentials, then running a sync. Conflicting generated local files stop import rather than being discarded. This restores declared files only: historical logs, metrics, SQLite users and node credentials, and other data under the Server data directory require a separate backup. Clients have one configured Server URL and no automatic failover; switching to a recovery Server is an explicit environment or Cloudflare-origin change. Follow the per-node re-enrollment procedure in [recovery](recovery.md) when node credentials were not restored.

## Current boundaries

- The GitHub credential is a Deploy Key outside the workspace. The age identity and SSH host keys are separate credentials.
- The Server process can read the Deploy Key and all local workspace files. Repository encryption does not protect a running compromised Server.
- Direct manual Git commands must cooperate with `.homelabdock.lock` to avoid contention with automatic operations.
- Remote Git transport uses SSH with strict host checking and a dedicated known-hosts file. HTTPS remotes are rejected.
