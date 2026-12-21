# Security, Persistence & Cryptography Standard

Rules enforced mechanically (`subtle.ConstantTimeCompare`, `SanitizeRelPath`, bounded firewall cleanup, stdlib-only `go.mod`, `mktemp` temp paths, `bun audit`, icon-only button `aria-label`) are tracked in `docs/standards/code-review.md`.

## Security & Safe File Persistence

| Area | Requirement |
|---|---|
| Atomic file writes | Write JSON/config/state files to a temp file in the same directory, `Sync()`, close, then `os.Rename()` over the target to prevent torn writes |
| File permissions | Restrict config and credential files to owner-readable modes (`0600`/`0700` where applicable) |
| Corrupt state | Fail loudly with explicit error context; never silently overwrite unreadable config with defaults |
| Backward-compatible config | Default new optional fields cleanly on decode; tolerate legacy JSON keys for at least one release before removal |
| Secrets in git/issues | Never commit `.env`, credentials, host keys, SMB passwords, or unredacted LAN inventories |
| External command exec | Pass arguments via slice (`exec.CommandContext(ctx, bin, args...)`); avoid shell string interpolation |
