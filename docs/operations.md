# Operational knowledge

The Operations view edits plain Markdown files under three fixed workspace directories:

- `operations/active/` for current unresolved problems and temporary workarounds.
- `operations/runbooks/` for reusable maintenance and recovery procedures.
- `operations/decisions/` for durable architectural decisions.

For active issues, runbooks, and decisions that apply to a particular host or service, add one comma-separated metadata line containing declared host and/or service IDs:

```markdown
Affected: host-home-nas, service-photos-web
```

The authenticated operations list extracts this exact line as metadata. Host details show matching active issues. Service details show matching issues, runbooks, and decisions. Matching uses exact ID, name, or hostname; it does not search Markdown prose or infer relationships from similar words. Documents without the line remain available in the Operations view but are not linked to a host or service.

The UI lists, creates, edits, and deletes single-level `.md` files. Names use letters, numbers, dots, underscores, and dashes. Files are limited to 1 MiB and written atomically with mode `0600`. The editor shows source Markdown as text and does not render discovered or operator content as HTML. Keep credentials out of these files; Git synchronization runs the same heuristic secret scan over staged content.

The authenticated endpoints are `GET /api/operations`, `GET /api/operations/{category}/{name}`, and the corresponding `PUT` and `DELETE` operations. Only the three categories above and Markdown filenames are accepted. Writes and deletes use the workspace lock shared with Git synchronization and inventory editing.

Saved changes are part of the canonical Git workspace. Automatic synchronization commits them when the scanner accepts the staged files. Removing a resolved active issue deletes the current Markdown file; Git history retains earlier versions after synchronization. The UI does not require a second resolved-issue archive or a prose report for routine restarts.

Successful Markdown edits and deletions are recorded in the bounded audit history, alongside other supported administrative events. This is an operational record, not an immutable compliance ledger; only the newest 10,000 events are retained.
