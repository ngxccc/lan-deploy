## Summary

<!-- Concise explanation of what this PR changes and why -->

## Context

- Resolves: # <!-- Closing issue reference -->
- Relates to: # <!-- Non-closing issue reference -->
- None <!-- If standalone -->

## Changes

- <!-- Key code, config, or contract changes -->

## Evidence

- **Before:** <!-- Previous behavior or failing check -->
- **After:** <!-- Verified behavior or passing output -->
- **Commands run**:
  - `make lint`
  - `make test-checks`
  - `make vet`
  - `GOOS=windows CGO_ENABLED=0 go vet ./...`
  - `make test`
  - `make test-race`
  - `make test-webui`
- **Contract / persistence**:
  - [ ] No contract or persisted config change (`N/A`)
  - [ ] `internal/contract/ts_parity_test.go` passes and JSON changes are backward-compatible
- **UI changes**:
  - [ ] No UI change (`N/A`)
  - [ ] Screenshots attached below

## Risk

- **Door:** <!-- two-way door | one-way door -->
- **Blast Radius:** <!-- Affected packages, routes, or runtime behavior -->
- **Rollback:** <!-- Revert commit / config rollback -->

## Checklist

- [ ] Tests pass locally.
- [ ] No `.env`, credentials, tokens, host keys, or build artifacts (`dist/`) committed.
- [ ] Relevant standards under `docs/standards/` read before modifying code or tests.
- [ ] New behavior has tests; bug fixes include a regression test.
- [ ] `GLOSSARY.md` or `docs/adr/` updated if introducing new domain terms or architectural decisions.
- [ ] If closing an issue labeled `needs-split`, split it first and closed the parent as `not planned`.
