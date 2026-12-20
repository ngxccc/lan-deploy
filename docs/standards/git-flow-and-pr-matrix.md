# Git Flow & PR Matrix

## Branches

| Prefix | Use |
|---|---|
| `feat/<scope>-<slug>` | New behavior or capability |
| `fix/<scope>-<slug>` | Bug fix or regression patch |
| `refactor/<scope>-<slug>` | Behavior-preserving structural change |
| `chore/<scope>-<slug>` | Tooling, CI, deps, build scripts |
| `docs/<scope>-<slug>` | Documentation, ADRs, glossary, standards |

## Conventional Commits

- Format: `<type>(<scope>): <imperative summary>` (≤ 72 chars)
- Types: `feat`, `fix`, `refactor`, `perf`, `test`, `docs`, `chore`, `ci`, `style`
- Atomic commits: one logical change per commit; do not mix refactors with behavior changes.

## 3-Tier PR Matrix

| Tier | Scope / Risk | Review & Evidence |
|---|---|---|
| Tier 1 (low) | Docs, comments, tiny isolated test/UI tweak | Passing `make lint` + relevant unit test; self-review or quick peer review |
| Tier 2 (medium) | Feature slice, bug fix, contract/WebUI update | Issue link, before/after evidence, `make lint` + `make test` + `make test-webui` / `make test-race` as affected |
| Tier 3 (high) | Wire protocol, security/auth, disk/BCD/deploy, CI/release pipeline, ADR-level change | Explicit Door + Blast Radius + Rollback plan, full test/race/vet evidence, mandatory human audit before merge |

## Hygiene

- Fill out `.github/PULL_REQUEST_TEMPLATE.md` accurately (`Resolves: #` / `Relates to: #`).
- Do not commit generated artifacts (`dist/`), scratch files, or untracked binaries.
- Keep `git config core.hooksPath .githooks` enabled locally so pre-commit catches `make lint` / `make vet` regressions before push.
