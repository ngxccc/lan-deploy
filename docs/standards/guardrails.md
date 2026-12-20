# Repository Guardrails (`Rule → Enforcer`)

Recurring invariants in `lan-deploy` are enforced mechanically via modular TypeScript checks under `scripts/checks/` (invoked by `scripts/check-architecture.ts`, mirroring `alolite`) plus Go/WebUI CI suites. When a new class of defect slips past review, add a check + co-located red/green unit test in `scripts/checks/` and record it below.

| Rule / Invariant | Enforcer | Local Command |
|---|---|---|
| Go 1.19+ stdlib-only (zero external `require` deps) | `scripts/checks/repo-hygiene.ts` (`go-mod-stdlib-only`) | `make lint` |
| Flat `internal/server` package (ADR-0001) | `scripts/checks/repo-hygiene.ts` (`adr-0001-flat-server`) | `make lint` |
| Valid workflow YAML, no `\|\| true` on security audits, `bash -n`/`sh -n`, no predictable `/tmp/*.log` | `scripts/checks/repo-hygiene.ts` (`github-yaml-hygiene`, `ci-security-audit-strict`, `shell-syntax`, `shell-temp-path-hygiene`) | `make lint` |
| Constant-time token comparison (`subtle.ConstantTimeCompare`), bounded Windows firewall cleanup, no `*Locked()` after `Unlock()`, `SanitizeRelPath` non-empty guard, no duplicate `HookRunOnce`/`HookSetupComplete` | `scripts/checks/go-hygiene.ts` | `make lint` |
| No `Record<string, unknown>` in `webui/src/types/api.ts`, no dead SSE `snapshot` listener, `aria-label`/`title`/`sr-only` on icon-only `<Button>`, no dead props in `webui/src/views/pxe/*.tsx` | `scripts/checks/frontend-hygiene.ts` (TypeScript AST via `ts-ast.ts`) | `make lint` |
| Self-test of all guardrail rules (red/green unit tests + live repo pass) | `scripts/checks/*.test.ts`, `scripts/check-architecture.test.ts` | `make test-checks` |
| Linux + Windows Go static analysis | `go vet ./...` & `GOOS=windows CGO_ENABLED=0 go vet ./...` | `make vet` |
| Data-race safety on server, multicast, winagent, app, contract | `go test -race -p 1 -count=1 ...` in CI (`ci.yml`) | `make test-race` |
| Bidirectional Go ↔ TypeScript wire-key & enum parity | `internal/contract/ts_parity_test.go` | `go test -count=1 ./internal/contract/...` |
| WebUI TypeScript strictness & golden snapshot render smoke tests | `tsc --noEmit` & `bun test` | `make test-webui` |
| High-severity WebUI dependency vulnerabilities fail CI | `.github/workflows/security.yml` (`bun audit --audit-level=high`) | `cd webui && bun audit --audit-level=high` |
