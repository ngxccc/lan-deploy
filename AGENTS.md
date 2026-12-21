# AGENTS.md — lan-deploy

Go 1.27+ stdlib-only LAN PXE/deployment server & agent (`CGO_ENABLED=0`, zero external Go dependencies) with an embedded Vite + React + TypeScript Web UI (`webui/`, built via Bun into `internal/server/webui/dist/`).

## Quick Checks

- `make fmt-check` / `make fmt` — Go formatting (`gofmt -s`, `gofumpt`, `goimports`)
- `make lint` — architecture & hygiene guardrails (`scripts/check-architecture.ts`, Go AST via `scripts/checks/goast`, TS AST)
- `make lint-go` — `golangci-lint` v2 (Linux + Windows cross-check)
- `make test-checks` — red/green unit tests for `scripts/checks/`
- `make test` — Go unit + live-binary runtime HTTP/SSE smoke tests (`go test -v ./...`)
- `make test-race` — race detector across all 10 concurrency-bearing packages
- `make vet` / `GOOS=windows CGO_ENABLED=0 go vet ./...` — static analysis
- `make test-webui` — `tsc --noEmit` + `bun test` in `webui/`

## Local Git Hook

Run once per clone:

```sh
git config core.hooksPath .githooks
```

## Engineering Standards

Read the relevant standard under `docs/standards/` before modifying related code or tests:

- **Issue tracking & tickets** → `docs/standards/issue-tracker.md`
- **Domain glossary & ADRs** → `docs/standards/domain-docs.md`
- **Comments & docstrings** → `docs/standards/code-comment-taxonomy.md`
- **Routes, DTOs, and error responses** → `docs/standards/api-design-and-error-handling.md`
- **Locks, race conditions, and goroutines** → `docs/standards/concurrency-and-locking.md`
- **Tests, factories, and fixtures** → `docs/standards/testing-and-fixtures.md`
- **Auth, persistence, and sanitization** → `docs/standards/security-and-cryptography.md`
- **Branches, commits, and PRs** → `docs/standards/git-flow-and-pr-matrix.md`
- **Reviewing a branch, diff, or PR** → `docs/standards/code-review.md`
