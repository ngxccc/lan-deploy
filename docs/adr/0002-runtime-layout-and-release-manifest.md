# ADR-0002: Lifecycle-Separated Runtime Layout & Manifest-Driven Release Updater

- **Status:** Accepted
- **Date:** 2026-12-24
- **Author / Decider:** ngxc

## Context

The runtime root previously contained 9–10 flat entries mixing four different lifecycles: executables (`lan-deploy.exe`, `lan-deploy-agent.exe`), local secrets/state (`config.json`, `machines.json`), updater-managed boot assets (`bootassets/` with 7 flat files + `bcd/`), and user data/SMB shares (`images/`, `captures/`, `uploads/`, `custom/`).

The boot asset filename list was duplicated across `internal/server/updater.go` (`managedBootAssets`), `scripts/package-release.sh`, `scripts/fetch-bootassets.sh`, and `docs/bootassets.md`. `ParseSHA256Sums` flattened paths with `filepath.Base`, making nested target paths impossible. Meanwhile, the System Update card rendered all 11 identical `Khớp SHA256` rows unconditionally.

## Decision

1. **Restructure the runtime directory by lifecycle (no legacy fallback):**
   - Root: `lan-deploy.exe` (or `lan-deploy`) stays at root for direct launch and Windows `.old` swap.
   - `bin/`: `lan-deploy-agent.exe`
   - `bootassets/pxe/`: `undionly.kpxe`, `ipxe.efi`, `shimx64.efi`, `grubx64.efi`, `wimboot`
   - `bootassets/linux/`: `vmlinuz`, `initramfs.cpio.zst`
   - `bootassets/bcd/`: `bcd_uefi.template`, `bcd_legacy.template`
   - `state/`: `config.json`, `machines.json`
   - `data/`: `images/`, `captures/`, `uploads/`, `custom/{plugins,winpe,postinstall/{drivers,tools,scripts}}/`
2. **Use `release-manifest.json` as the single source of truth for release asset routing:**
   - GitHub Release asset filenames remain flat (GitHub disallows `/` in asset names).
   - `scripts/package-release.sh` generates `release-manifest.json` mapping each flat asset name to its relative target path, SHA256, and byte size.
   - `internal/server/updater.go` reads `release-manifest.json` directly instead of maintaining a hardcoded `managedBootAssets` list.
3. **Bootstrap only missing files on startup:**
   - On startup, if required `bin/` or `bootassets/` files are missing locally, the server performs a short-timeout (5–10s) fetch from GitHub Releases to populate missing files only.
   - It never silently overwrites existing local files and degrades gracefully with a warning when offline.
4. **Migrate `initramfs.cpio.gz` to `initramfs.cpio.zst`** in the same pass.
5. **Summary-first Update UI:**
   - Collapse all healthy components into a single summary line (`N/N tệp khớp SHA256`) with a collapsible *"Xem chi tiết"* toggle.
   - Automatically surface any file with `Thiếu tệp`, `Cần cập nhật`, or `Đã cập nhật`.

## Rationale

- **Secret isolation:** Keeping `state/` separate from `data/` prevents accidentally exposing `config.json` (`admin_pin_hash`, SMB credentials) when sharing `data/images/` or `data/captures/` over SMB.
- **Atomic capture promotion:** Keeping `data/captures/` and `data/images/` under the same `data/` parent preserves same-volume atomic `os.Rename`.
- **Delta updates preserved:** Flat GitHub Release assets + `release-manifest.json` avoid bundling ~100 MB of kernel/initramfs with every small Go binary change while eliminating duplicated path lists.
- **No silent breakage offline:** Bootstrapping only missing files satisfies zero-friction fresh directory setup without blocking LAN-only deployments or causing mid-job restarts.

## Consequences

- Existing deployed runtime directories must be re-downloaded or moved to the new paths; no legacy fallback paths are maintained.
- `internal/server/plugins.go` (`Scanner`), `internal/hostops/layout.go`, `internal/hostops/doctor.go`, `internal/bcdgen/`, `internal/server/updater.go`, `scripts/package-release.sh`, `scripts/build-initramfs.sh`, `scripts/fetch-bootassets.sh`, and `webui/src/views/system/security-update-tab.tsx` must all be updated together.
- `docs/bootassets.md`, `docs/plugins-terabyte.md`, and `docs/postinstall.md` must be updated to match the new paths.
