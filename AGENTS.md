# HomeLabDock contributor notes

- Preserve the product boundaries in `PRODUCT.md` and the xianii theme in `DESIGN.md`.
- Go owns the server, Client, CLI, and embedded static UI. Build the UI with `cd web && npm ci && npm run build` before Go builds that embed `internal/webui/dist`.
- Run `go test ./...`, `go vet ./...`, and `cd web && npm run check` for relevant changes.
- Keep tokens and live configuration out of Git. Node credentials are stored separately from the infrastructure repository.
- A Client can only forward to its configured SSH host and port. Preserve end-to-end SSH and normal host-key verification.
- Keep observed runtime state separate from declared infrastructure files. Never invent status data.
- Maintain `progress.md` and mark incomplete requirements honestly.
