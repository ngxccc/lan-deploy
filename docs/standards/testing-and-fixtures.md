# Testing & Fixtures Standard

## 3-Tier Hierarchy

| Tier | Scope | Command |
|---|---|---|
| 1. Unit & guardrail tests | Pure Go logic, `scripts/checks/*.test.ts`, WebUI render/state tests | `make test`, `make test-checks`, `make test-webui` |
| 2. Contract & race tests | Go ↔ TS wire parity (`internal/contract/ts_parity_test.go`), data-race detection | `go test -count=1 ./internal/contract/...`, `make test-race` |
| 3. Integration / hardware-like | Real Samba/multicast/QEMU/VirtualBox lab scripts | `make verify-transports`, `make vm-lab-legacy`, `make vm-lab-uefi` |

## Rules

- **Regression tests:** every bug fix includes a failing-then-passing regression test covering the defect path.
- **SUT isolation:** use `t.TempDir()`, ephemeral ports (`:0`), and injected fakes/interfaces instead of touching host `/tmp`, fixed ports, or real network interfaces in unit tests.
- **No flaky sleeps:** coordinate async tests with channels, waitgroups, or bounded polling helpers rather than arbitrary `time.Sleep`.
- **Cross-platform safety:** ensure Go code and tests compile/vet on both Linux and Windows (`GOOS=windows CGO_ENABLED=0 go vet ./...`).
- **Guardrail self-tests:** every new rule in `scripts/checks/` must ship with co-located red/green unit tests (`*.test.ts`).
- **Deterministic fixtures:** keep fixture builders minimal and local to the test file unless reused across multiple packages.
