# Code Comment Taxonomy

English-only across code, tests, scripts, and docs. Keep comments sparse and high-signal.

## 4-Tier Taxonomy

| Tier | Form | Use for |
|---|---|---|
| 1. API contract | GoDoc (`// Name ...`) / TSDoc (`/** ... */`) | Exported symbols, wire-contract fields, non-obvious preconditions/errors |
| 2. Rationale | `// WHY: <constraint>` | Non-obvious hardware/OS quirks, lock ordering, protocol workarounds, security invariants |
| 3. Actionable deferral | `// TODO(#123): <action>` or `// FIXME(scope): <action>` | Tracked follow-up with explicit ticket or scope context |
| 4. Banned | Echoing comments, commented-out code, bare `TODO`/`FIXME`, inline suppressions | Delete immediately; use git history for old code |

## Enforced Rules

- Bare `TODO`/`FIXME` without `(<context>)` fails `make lint` (`bare-todo-fixme`).
- Inline suppressions (`//nolint`, `@ts-ignore`, `@ts-expect-error`, `eslint-disable`) fail `make lint` (`no-inline-suppression`). Fix the root cause instead of silencing the checker.
