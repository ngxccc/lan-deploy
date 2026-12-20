# Issue Tracker & Triage Standard

- **Tracker:** GitHub Issues (`ngxccc/lan-deploy`) via `gh` CLI
- **Templates:** `.github/ISSUE_TEMPLATE/{bug_report,feature_request,task,sub_issue,config}.yml`, `.github/PULL_REQUEST_TEMPLATE.md`
- **Link syntax:** `Resolves: #123` to close on merge, `Relates to: #123` for non-closing references

## Triage Label Vocabulary

Single source of truth for the `triage` skill.

| Label | Meaning | Action |
|---|---|---|
| `needs-triage` | Newly opened, not yet evaluated | Run triage: verify reproduction/scope, assign area/type, set readiness label |
| `needs-info` | Missing reproduction steps, logs, or acceptance criteria | Request specifics; pause implementation |
| `ready-for-agent` | Clear outcome, bounded scope, verifiable acceptance criteria | Eligible for autonomous agent pickup |
| `ready-for-human` | Ambiguous product decision, hardware-only verification, or high-risk door | Requires human decision/execution |
| `wontfix` | Out of scope or rejected | Close as `not planned` with brief rationale |

## Area Labels

| Label | Scope |
|---|---|
| `area:server` | `internal/server/`, HTTP/SSE/TFTP/PXE runtime |
| `area:agent` | `cmd/lan-deploy-agent/`, `internal/agent/`, `internal/deploy/`, `internal/winagent/` |
| `area:contract` | `internal/contract/`, `webui/src/types/api.ts`, wire parity |
| `area:webui` | `webui/` Vite + React + TypeScript frontend |
| `area:cli` | `cmd/lan-deploy/`, `internal/cli/`, `internal/app/` |
| `area:ci` | `.github/`, `scripts/`, `Makefile`, `.githooks/` |
| `area:docs` | `docs/`, `GLOSSARY.md`, `AGENTS.md` |

## Agent Rules

- Never implement issues labeled `needs-split` directly; split into child sub-issues, link under parent, close parent as `not planned`.
- Redact tokens, SMB passwords, host keys, and unredacted MAC/IP inventories when posting logs.
