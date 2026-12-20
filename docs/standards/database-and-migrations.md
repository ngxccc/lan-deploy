# Persistence & Schema Evolution (No SQL DB)

**Status:** SQL databases, ORMs, and migration runners are **N/A** for `lan-deploy` (Go 1.19+ stdlib-only, zero external dependencies).

## File-Backed State & Config Rules

| Concern | Rule |
|---|---|
| Atomic writes | Write JSON/config/state files to a temp file in the same directory, `Sync()`, close, then `os.Rename()` over the target to prevent torn writes on crash/power loss |
| Permissions | Restrict config/credential files to owner-readable modes (`0600`/`0700` where applicable) |
| Backward compatibility | Adding optional fields: default cleanly on decode when absent. Removing/renaming fields: tolerate legacy keys for at least one release before deletion |
| Path safety | Normalize and validate all relative paths with `SanitizeRelPath` before joining with runtime/image roots |
| Field naming | Use `snake_case` for persisted JSON/wire keys matching `internal/contract/` structs |
| Corrupt state | Fail loudly with explicit error context; never silently overwrite unreadable config with defaults |
