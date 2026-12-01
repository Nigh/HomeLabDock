# Server settings

The authenticated **Settings → Storage policy** panel can stage four Server values for the next restart:

- Log retention: 1–3650 days.
- Metric retention: 1–3650 days.
- Log storage quota: 1 MiB–1 PiB.
- Log maintenance interval: 1 minute–24 hours.

The Server stores these values in `$HOMELABDOCK_DATA_DIR/config/server-settings.json` (default data directory `/data`) with mode `0600` inside a `0700` directory. The file is local runtime configuration and is not part of the Git workspace. Invalid, unknown, linked, or non-private settings files prevent startup rather than being silently ignored.

Changes are validated and atomically saved, but apply only after restarting the Server. The UI shows active values and the pending policy separately. Lowering retention requires explicit confirmation because older data will be removed after restart. Lowering the log quota does not delete existing segments; new log uploads can be rejected while usage exceeds the limit. Reset removes the saved policy so environment variables apply on the next start.

The **Access and host lifecycle** panel can rotate the administrator token after the current token is re-entered. The new token is saved to `config/admin-token.json` (mode `0600`, outside Git), replaces the environment seed for subsequent starts, and is returned once to the browser with caching disabled. Copy it to a password manager and update `HOMELABDOCK_ADMIN_TOKEN` in operator environments used by `labctl`. All existing browser sessions and old bearer tokens are invalidated. If the private credential file is lost, restore it from a protected Server data backup; for a deliberate reset, stop the Server, remove that file, set a new `HOMELABDOCK_ADMIN_TOKEN`, and restart.

The **Workspace and recovery** panel stages a GitHub SSH remote and branch for the next restart. These values are saved in `config/git-workspace.json` with mode `0600`, override the Git remote environment variables, and contain no key material. Install a repository Deploy Key and verified GitHub host key separately under `/data/credentials/`; resetting to environment values removes the saved override.

Metric retention applies to host and Docker service resource samples, plus observed service state/configuration history. Service history records first sightings and changes instead of storing identical collection samples; Docker CPU and memory are stored as per-minute service samples.

Environment defaults and names are documented in the [configuration table](../README.md#environment-variables). Editing the environment and changing policy in the UI are two distinct sources: a saved policy takes precedence until reset. Keep the data directory private and include it in the Server backup if the saved policy must be restored.
