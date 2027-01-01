## Summary

<!-- Describe what changed and why. -->

## Development Directives Checklist

- [ ] **API (`/v1/*`)** — New/changed capabilities are implemented in `internal/api/`.
- [ ] **CLI (`shoal`)** — Exposed in `internal/cli/` (including `printUsage()` in `internal/cli/cli.go`) with `-json` output and deterministic exit codes.
- [ ] **`shoal guide` & OpenAPI catalog** — Updated `openAPIOperations()` in `internal/api/openapi_spec.go`, `internal/api/catalog.go`, `internal/primitives/guide.go`, `internal/api/guide.go`, and/or `internal/cli/guide_cmd.go` as applicable.
- [ ] **MCP (`/mcp` & `shoal mcp`)** — Updated when implemented (`docs/design/mcp-interface.md`).
- [ ] **Docs & Config** — Updated `docs/api.md`, `docs/primitives-kernel.md`, `README.md` (including any new `SHOAL_*` vars), and `AGENTS.md` / `docs/design/*.md` as applicable.
- [ ] **Full CRUD & Lifecycle Coverage** — Resource entities expose all expected standard verbs (create, read/get, list, update, delete/remove, plus validate/filter/describe where applicable).
- [ ] **Composable & Configurable** — No hardcoded paths or monolithic workflows; options are configurable via `SHOAL_*` env vars, CLI flags, and API fields.

## Verification

- [ ] `go run ./scripts/repoaudit`
- [ ] `golangci-lint fmt --diff && golangci-lint run ./...`
- [ ] `go run golang.org/x/tools/cmd/deadcode@latest -test ./...`
- [ ] `govulncheck ./...`
- [ ] `go mod tidy -diff`
- [ ] `go vet ./...`
- [ ] `go test -shuffle=on -count=1 ./...`
- [ ] `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...`
