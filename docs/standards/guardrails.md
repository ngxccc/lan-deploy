# Repository Guardrails (`Rule → Enforcer`)

Recurring invariants in `lan-deploy` are enforced mechanically rather than left as prose. When a new class of defect slips past review, add a check to `scripts/lint.sh`, Go tests, or CI and record it below.

| Rule / Invariant | Enforcer | Local Command |
|---|---|---|
| Go 1.19+ stdlib-only (zero external `require` deps) | `scripts/lint.sh` [1/5] | `make lint` |
| Flat `internal/server` package (ADR-0001) | `scripts/lint.sh` [2/5] | `make lint` |
| Shell syntax (`bash -n`, `sh -n`), no `|| true` on security audits, no predictable `/tmp/*.log` | `scripts/lint.sh` [3/5] | `make lint` |
| Constant-time token comparison (`subtle.ConstantTimeCompare`), bounded Windows firewall cleanup, no `*Locked()` after `Unlock()`, `SanitizeRelPath` non-empty guard, no duplicate `HookRunOnce`/`HookSetupComplete` | `scripts/lint.sh` [4/5] | `make lint` |
| Linux + Windows Go static analysis | `go vet ./...` & `GOOS=windows CGO_ENABLED=0 go vet ./...` | `make vet` |
| Data-race safety on server, multicast, winagent, app | `go test -race` in CI (`ci.yml`) | `make test-race` |
| Bidirectional Go ↔ TypeScript wire-key & enum parity | `internal/contract/ts_parity_test.go` | `go test -count=1 ./internal/contract/...` |
| No `Record<string, unknown>` in `webui/src/types/api.ts`, no dead SSE `snapshot` listener, `aria-label` on icon-only `<Button>`, no dead props in `webui/src/views/pxe/*.tsx` | `scripts/lint.sh` [5/5] | `make lint` |
| WebUI TypeScript strictness & golden snapshot render smoke tests | `tsc --noEmit` & `bun test` | `make test-webui` |
| High-severity WebUI dependency vulnerabilities fail CI | `.github/workflows/security.yml` (`bun audit --audit-level=high`) | `cd webui && bun audit --audit-level=high` |
