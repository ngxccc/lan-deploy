# API Design & Error Handling

Applies to `internal/server/` HTTP/SSE endpoints, `internal/contract/` DTOs, and `webui/src/types/api.ts`.

## Wire Contract Rules

- **Single source of truth:** define JSON request/response structs and enums in `internal/contract/`. Mirror them in `webui/src/types/api.ts`.
- **No untyped maps:** `Record<string, unknown>` is banned in `webui/src/types/api.ts` (enforced by `scripts/checks/frontend-hygiene.ts`).
- **Bidirectional parity:** any change to `internal/contract/` or `webui/src/types/api.ts` must keep `internal/contract/ts_parity_test.go` green.
- **SSE events:** emit/listen using shared named event constants; dead listeners (e.g., unused `snapshot` listener) fail `make lint`.

## HTTP Routes & Errors

| Concern | Rule |
|---|---|
| Resource naming | Lowercase kebab-case nouns under `/api/...`; avoid verb paths except explicit state transitions (e.g., start/stop/cancel) |
| Status codes | `200`/`201` success, `400` validation, `401`/`403` auth, `404` missing, `409` state conflict, `500` unexpected |
| Error payload | Consistent JSON body with clear human-readable message; never leak raw filesystem paths, stack traces, or tokens |
| Request bounds | Cap request body size (`http.MaxBytesReader`) and validate all path/filename parameters via `SanitizeRelPath` |
| Idempotency | Mutating deploy, upload, and state-transition handlers must handle retries safely (check current state or return `409` on conflicting active job) |

## Go Error Discipline

- Wrap errors with context using `%w` (`fmt.Errorf("load config: %w", err)`).
- Never swallow errors silently on disk, network, or security paths.
- Check context cancellation (`ctx.Err()`) in long-running HTTP/streaming handlers.
