# Code Review & Guardrails Standard

Review every diff along two axes: **Standards** (repo invariants + risk checklist) and **Spec** (matches issue/PR acceptance criteria). Skip rules already enforced mechanically below.

## Diff Excludes (Noise Triage)

Exclude generated/vendor noise from manual line-by-line review unless the generator itself changed:

- `internal/server/webui/dist/**` (built from `webui/src/`)
- `webui/bun.lock` (review version delta only when `webui/package.json` changes)
- `dist/**` (release binaries)

## Layer Symbol Map

| Layer | Path | Responsibility |
|---|---|---|
| CLI / Entrypoints | `cmd/lan-deploy/`, `cmd/lan-deploy-agent/`, `internal/cli/`, `internal/app/` | Flag parsing, subcommand dispatch, runtime wiring |
| Wire Contracts | `internal/contract/` ↔ `webui/src/types/api.ts` | Shared JSON DTOs, enums, parity tests |
| Server (flat) | `internal/server/` | HTTP/SSE API, embedded WebUI, TFTP/PXE coordination (ADR-0001) |
| Agent & Deploy | `internal/agent/`, `internal/deploy/`, `internal/bcdgen/`, `internal/winagent/` | Capture/restore, disk/BCD, postinstall, Windows agent |
| Transport | `internal/mcast/` | Native Go multicast |
| Web UI | `webui/src/` | React + TypeScript dashboard |
| Guardrails & CI | `scripts/checks/`, `.github/workflows/`, `.githooks/` | Automated architecture, security, parity checks |

## Contract Parity Spot-Check

When any diff touches `internal/contract/` or `webui/src/types/api.ts`, verify `go test -count=1 ./internal/contract/...` (`ts_parity_test.go`) passed and enum/field names match `GLOSSARY.md`.

## Active Guardrails (`Rule → Enforcer`)

Recurring invariants are enforced mechanically via `scripts/checks/` (`scripts/check-architecture.ts`) plus Go/WebUI CI suites and `.githooks/pre-commit`. When a new class of defect slips past review, add a check + red/green unit test in `scripts/checks/` and record it here.

| Rule / Invariant | Enforcer | Local Command |
|---|---|---|
| Go 1.27+ stdlib-only (zero external `require` deps) | `scripts/checks/repo-hygiene.ts` (`go-mod-stdlib-only`) | `make lint` |
| Flat `internal/server` package (ADR-0001) | `scripts/checks/repo-hygiene.ts` (`adr-0001-flat-server`) | `make lint` |
| Valid workflow YAML, no `\|\| true` on security audits, `bash -n`/`sh -n`, no predictable `/tmp/*.log` | `scripts/checks/repo-hygiene.ts` (`github-yaml-hygiene`, `ci-security-audit-strict`, `shell-syntax`, `shell-temp-path-hygiene`) | `make lint` |
| No bare `TODO`/`FIXME` without `(<context>)`; no inline suppressions (`//nolint`, `@ts-ignore`, `@ts-expect-error`, `eslint-disable`) | `scripts/checks/repo-hygiene.ts` (`bare-todo-fixme`, `no-inline-suppression`) | `make lint` |
| Constant-time token comparison (`subtle.ConstantTimeCompare`), bounded `hostops` firewall calls, no `*Locked()` after `Unlock()`, `SanitizeRelPath` non-empty & `filepath.ToSlash` guards, no duplicate `HookRunOnce`/`HookSetupComplete`, `gofmt -s` / `gofumpt` + `goimports` formatting | `scripts/checks/go-hygiene.ts` (Go AST via `scripts/checks/goast`) | `make lint` / `make fmt-check` |
| No `Record<string, unknown>` in `webui/src/types/api.ts`, no dead SSE `snapshot` listener, `aria-label`/`title`/`sr-only` on icon-only `<Button>`, no dead props in `webui/src/views/pxe/*.tsx` | `scripts/checks/frontend-hygiene.ts` (TypeScript AST via `ts-ast.ts`) | `make lint` |
| Self-test of all guardrail rules (red/green unit tests + live repo pass) | `scripts/checks/*.test.ts`, `scripts/checks/goast/main_test.go`, `scripts/check-architecture.test.ts` | `make test-checks` / `go test ./scripts/checks/goast` |
| Local pre-commit gate (`make lint`, `make vet`, `make test-webui` on webui/contract edits) | `.githooks/pre-commit` (`git config core.hooksPath .githooks`) | `git commit` |
| Linux + Windows Go static analysis (`golangci-lint` v2 + `go vet`) | `.golangci.yml` (`golangci-lint run ./...` Linux & Windows) + `go vet` in `ci.yml` | `make lint-go` / `make vet` |
| Data-race safety across all 10 concurrency-bearing packages | `go test -race -p 1 -count=1 ...` in CI (`ci.yml`) | `make test-race` |
| Live-binary runtime HTTP/SSE smoke test (`init` → `server` → `/api/auth/status`, `/`, `/api/snapshot`, `/api/events`) | `cmd/lan-deploy/runtime_smoke_test.go` (Linux & Windows PR CI) | `go test -count=1 ./cmd/lan-deploy` |
| Native Windows Go test suite on PRs | `windows-go-test` job in `.github/workflows/ci.yml` | `go test -count=1 ./...` |
| Go stdlib & binary vulnerability scanning | `.github/workflows/security.yml` (`govulncheck ./...`) & `build-bundle.yml` (`govulncheck -mode binary`) | `govulncheck ./...` |
| Bidirectional Go ↔ TypeScript wire-key & enum parity | `internal/contract/ts_parity_test.go` | `go test -count=1 ./internal/contract/...` |
| WebUI TypeScript strictness & golden snapshot render smoke tests | `tsc --noEmit` & `bun test` | `make test-webui` |
| High-severity WebUI dependency vulnerabilities fail CI | `.github/workflows/security.yml` (`bun audit --audit-level=high`) | `cd webui && bun audit --audit-level=high` |
