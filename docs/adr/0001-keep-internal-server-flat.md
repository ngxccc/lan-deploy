# ADR-0001: Keep `internal/server` Flat (Split by File, Not Sub-Packages)

- **Status:** Accepted
- **Date:** 2026-12-20
- **Author / Decider:** ngxccc

## Context

`internal/server` currently contains 36 non-test Go files (~20,895 LOC including tests) spanning PXE queue management, HTTP handlers, Windows Lab agents, LAN scanning, SMB provisioning, Office 365 downloads, and self-updating.

During architecture review (`improve-codebase-architecture`), we evaluated splitting `internal/server` into multiple sub-packages (`server/pxe`, `server/winlab`, `server/hostops`, `server/http`).

## Decision

Keep `internal/server` as a **single flat Go package** and decompose large modules (`queue.go`, `http.go`) into focused, cohesive files within `package server` (e.g., `queue_wave.go`, `queue_probe.go`, `queue_reaper.go`, `queue_task.go`, `queue_snapshot.go`).

## Rationale

- `QueueManager`, `ConfigStore`, `Scanner`, `PostInstallLogStore`, and domain HTTP handlers share direct in-process state under `QueueManager.mu`.
- Splitting into sub-packages would introduce shallow adapter interfaces or risk circular imports purely to relocate files — failing the deletion test.
- Keeping a single package preserves fast internal white-box tests (`package server`) and zero-overhead refactoring while still reducing individual file sizes to ~300–500 LOC.

## Consequences

- File prefixes and domain names (`queue_*.go`, `http_*.go`, `smb_*.go`, `winagent_*.go`) are the primary navigation boundary inside `internal/server`.
- Revisit this decision only if a domain (such as Windows Lab management) is extracted into a separate binary or process.
