# Client log collection

The Client can collect configured files, Docker stdout/stderr, PM2 output/error logs, and (optionally) the systemd journal. All sources share a bounded durable offline queue; source cursors advance only after the records have been accepted into that queue.

## systemd journal

Set `HOMELABDOCK_JOURNAL_LOGS=true` on a Linux Client that can run `journalctl` and read the host journal. The first pass records the current journal cursor and skips existing history. Later passes read at most 128 entries, with a 10-second command timeout and 4 MiB output cap. Cursor state is stored in the Client data directory and committed after durable queueing; reconnects replay queued records before collecting further batches.

The default Client container image is Alpine-based and does not include `journalctl`. The default Compose file does not mount host journal data. For this collector, prefer a native Client. A custom container image must provide a compatible `journalctl` and explicit read access to the host journal and machine identity. Those mounts expose host logs and should be scoped deliberately. Collection errors are reported to stderr and do not stop other Client functions.

Journal messages and metadata are untrusted input. HomeLabDock escapes them in the UI and does not execute content found in logs. Log retention and disk quota are enforced by the Server configuration.

## File and Docker sources

Configured files start at EOF on first observation, then collect complete lines incrementally. Docker collection requires access to the Docker Engine socket, which grants extensive control over the host daemon; discovery and logs share the daemon-negotiated Docker API version (v1.40–v1.44). It starts at first observation and does not backfill old logs. The local offline queue is bounded to 8 MiB by default and drops oldest records when full, reporting the dropped count after reconnection. Corrupt JSONL rows are counted and skipped so they cannot wedge later uploads.

When a Client queue drops data, it writes a local warning and uploads one authenticated `homelabdock-client` warning record after connectivity returns. The Client retains the pending count until the Server acknowledges durable acceptance, then subtracts only the acknowledged amount so concurrent drops remain pending. The Logs view can filter for service `homelabdock-client` and source `offline-queue`.

## PM2 logs

When `HOMELABDOCK_PM2_HOMES` is configured, the Client runs the fixed `pm2 jlist` query for those homes every collection cycle and reads each application's reported output/error paths. It accepts only existing regular files that resolve inside that home’s `logs/` directory, so a PM2 process cannot make log collection read an unrelated host file by changing its output path. The first observation starts at EOF; later passes collect complete lines incrementally. Cursor state is stored separately in `pm2-log-cursors.json`, committed only after records enter the durable queue, and bounded to 4096 sources. The service field uses the PM2 application name. `pm2` must be on PATH and the Client must be able to access each daemon socket and log directory; the default container image does not mount PM2 homes or sockets.

The browser Logs view and `labctl logs` support host, service, text, and time filters. The UI can export selected results as JSONL. **Live tail** opens an authenticated Server-Sent Events stream at `/api/logs/tail`, polls durable log indexes once per second, and resumes from the last delivered database cursor after a browser reconnect. Cursor checkpoint events advance that resume cursor past filtered-out rows without generating log records in the UI. Each query scans at most 500 indexed records before yielding; a backlog drains in bounded pages. A new tail starts with records accepted after the connection opens. The Server allows up to eight concurrent live tails and closes a stream if a write or flush stalls for 30 seconds; EventSource reconnects from the last delivered cursor. The Server maintains retention and compaction on the configurable `HOMELABDOCK_LOG_MAINTENANCE_INTERVAL` (default one hour, range one minute to 24 hours).
