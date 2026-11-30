# Client log collection

The Client can collect configured files, Docker stdout/stderr, and (optionally) the systemd journal. All sources share a bounded durable offline queue; source cursors advance only after the records have been accepted into that queue.

## systemd journal

Set `HOMELABDOCK_JOURNAL_LOGS=true` on a Linux Client that can run `journalctl` and read the host journal. The first pass records the current journal cursor and skips existing history. Later passes read at most 128 entries, with a 10-second command timeout and 4 MiB output cap. Cursor state is stored in the Client data directory and committed after durable queueing; reconnects replay queued records before collecting further batches.

The default Client container image is Alpine-based and does not include `journalctl`. The default Compose file does not mount host journal data. For this collector, prefer a native Client. A custom container image must provide a compatible `journalctl` and explicit read access to the host journal and machine identity. Those mounts expose host logs and should be scoped deliberately. Collection errors are reported to stderr and do not stop other Client functions.

Journal messages and metadata are untrusted input. HomeLabDock escapes them in the UI and does not execute content found in logs. Log retention and disk quota are enforced by the Server configuration.

## File and Docker sources

Configured files start at EOF on first observation, then collect complete lines incrementally. Docker collection requires access to the Docker Engine socket, which grants extensive control over the host daemon; it starts at first observation and does not backfill old logs. The local offline queue is bounded to 8 MiB by default and drops oldest records when full, reporting the dropped count after reconnection.

The browser Logs view and `labctl logs` support host, service, text, and time filters. The UI can export selected results as JSONL. **Live tail** opens an authenticated Server-Sent Events stream at `/api/logs/tail`, polls durable log indexes once per second, and resumes from the last delivered database cursor after a browser reconnect. Each query scans at most 500 indexed records before yielding; a backlog drains in bounded pages. A new tail starts with records accepted after the connection opens. The Server maintains retention and compaction on the configurable `HOMELABDOCK_LOG_MAINTENANCE_INTERVAL` (default one hour, range one minute to 24 hours).
