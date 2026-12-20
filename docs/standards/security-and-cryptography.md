# Security & Cryptography Standard

## Rules

| Area | Requirement |
|---|---|
| Token & secret comparison | Always use `crypto/subtle.ConstantTimeCompare` (enforced by `scripts/checks/go-hygiene.ts`) |
| Path traversal | Validate every user/client-supplied relative path with `SanitizeRelPath` including non-empty guard (enforced by `scripts/checks/go-hygiene.ts`) |
| Zero external Go deps | Keep `go.mod` stdlib-only (`CGO_ENABLED=0`, enforced by `go-mod-stdlib-only`) |
| WebUI dependencies | Run `cd webui && bun audit --audit-level=high`; CI fails on high-severity findings (never append `|| true`) |
| Shell scripts | Use `mktemp` / private temp workdirs; never write predictable `/tmp/*.log` paths (enforced by `shell-temp-path-hygiene`) |
| Windows firewall cleanup | Keep firewall rule cleanup bounded and scoped to rules created by `lan-deploy` (enforced by `scripts/checks/go-hygiene.ts`) |
| Secrets in git/issues | Never commit `.env`, credentials, host keys, SMB passwords, or unredacted LAN inventories |
| External command exec | Pass arguments via slice (`exec.CommandContext(ctx, bin, args...)`); avoid shell string interpolation |
| Accessibility | Icon-only `<Button>` elements must carry `aria-label`, `title`, or `sr-only` text (enforced by `scripts/checks/frontend-hygiene.ts`) |
