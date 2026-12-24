# Duplicate `Windows Boot Manager` Entries in UEFI Boot Menu

**Date:** 2026-12-25
**Scope:** Why two identical `Windows Boot Manager` entries keep appearing in the OVMF/QEMU UEFI boot menu (`UEFI QEMU HARDDISK QM00013`, `MAC:525400123457`) despite multiple previous fixes.

---

## 1. Fix History (Why Previous Commits Didn't Stop It)

| # | Commit | Date | Author | Change | Gap Remaining |
|---|---|---|---|---|---|
| 1 | `024e70b` | 2026-12-17 | ngxc | Added `PlaceholderUEFIESPGUID` / `PatchUEFIBCDWithESP` (`internal/deploy/bcd.go`). | Never listed or deleted existing NVRAM entries before `efibootmgr -c`. |
| 2 | `ec6fc59` | 2026-12-20 | ngxccc | Listed `efibootmgr` (no `-v`), parsed tab-delimited `"Windows Boot Manager"`, deleted via `-b <id> -B`, then ran `-c`. | Broke on space-delimited `efibootmgr` output (e.g. Alpine); missed non-standard labels pointing to `bootmgfw.efi`; hardcoded `-p 1`; fell through to `-c` on list/delete errors. |
| 3 | `e451c6d` | 2026-12-21 | Ngoc Tran | Switched to `efibootmgr -v`, added `parseEFIBootEntries` / `splitEFILabelAndPath` / `isStaleWindowsBootEntry` and `logEFIBootSummary`. | Still falls through to `-c` on list/delete errors; hardcoded `-p 1`; no post-create dedup/assertion; no handling if Windows recreates an entry on first boot. |
| 4 | `daf571d` | 2026-12-24 | Tran Van Ngoc | Added `[BOOT]` logs for `bootx64.efi`, BCD bytes, `BootOrder`, and matching count. | Logging only. |
| 5 | `82f57d2` | 2026-12-24 | Tran Van Ngoc | Added `patchBCDBootMgrGPTDevice` (`internal/deploy/bcd_verify.go`) and dynamic `extractPartitionNumber(plan.ESPPartPath)`. | Same control-flow gaps on `efibootmgr -v` / `-b -B` errors, no `OptionalData`, no post-create enforcement, and no Windows-side cleanup/check. |

---

## 2. Verified Gaps in Current Code

1. **List/delete errors fall through directly to `efibootmgr -c`** (`internal/deploy/bcd.go:350-388`):
   - If `efibootmgr -v` returns a non-`ErrNotFound` error, it logs `[WARN]` and still executes `efibootmgr -c` (`bcd.go:356`), appending a duplicate into NVRAM.
   - If `efibootmgr -b <id> -B` fails, it logs `[WARN]` and still executes `efibootmgr -c` (`bcd.go:363-367`).
2. **Space-delimited `efibootmgr -v` prefix allowlist** (`internal/deploy/bcd.go:511-568`):
   - `splitEFILabelAndPath` only splits on `\t` or space/tab-prefixed tokens in `efiDevicePathPrefixes` (`hd(`, `pciroot(`, `venhw(`, `fv(`, `usb(`, `scsi(`, `sata(`, `acpi(`, `memorymapped(`, `file(`).
   - If a line uses spaces and a different prefix, `label` captures the entire line and `DevicePath` is `""`, so `isStaleWindowsBootEntry` (`bcd.go:595-603`) returns `false`.
3. **No post-create assertion or cleanup** (`internal/deploy/bcd.go:605-623`):
   - `logEFIBootSummary` only logs `BootOrder` and matching count; it does not fail or delete extras when count > 1.
4. **Persisted `OVMF_VARS` across VM test runs** (`scripts/vm-testbed/test-qemu-pxe.sh:215-218`):
   - `OVMF_VARS_COPY="${DISK_DIR}/OVMF_VARS_${MODE}${ID_SUFFIX}.fd"` is reused across runs unless `--reset-disk` is passed.
   - Default UEFI testbed MAC is `52:54:00:12:34:57` (`scripts/vm-testbed/test-qemu-pxe.sh:161`), matching the screenshot.
5. **No Windows-side NVRAM/BCD step exists in repo**:
   - `bcdboot`: 0 matches.
   - `bcdedit`: only in `internal/bcdgen/` (offline template builder).
   - `internal/postinstall/` and `internal/deploy/postinstall.go`: 0 matches for `efibootmgr`, `bcdedit`, `bcdboot`, `bootmgfw`, `bootx64`, `bootmgr`.

---

## 3. Confirmed Root Cause (Proved by Live VM Evidence)

**Windows first-boot creates a second NVRAM entry because `efibootmgr -c` omits Windows `OptionalData` (`WINDOWS` / `BCDOBJECT={...}`).**

Evidence captured from the VM:

1. **Deploy log right after `InstallBootloader` (Linux initramfs):**
   ```text
   [17:09:40] [BOOT] Installed UEFI boot files (bootx64.efi + BCD bytes=28672)
   [17:09:40] [BOOT] Removed stale UEFI entry Boot0008: Windows Boot Manager
   [17:09:40] [BOOT] Removed stale UEFI entry Boot0009: Windows Boot Manager
   [17:09:40] [BOOT] Registered UEFI entry: Windows Boot Manager
   [17:09:40] [BOOT] UEFI BootOrder: 0008,0002,0003,0004,0005,0006,0000,0001,0007
   [17:09:40] [BOOT] UEFI Windows entries after registration (1): Boot0008
   ```
   Linux dedup **worked**: it removed both `Boot0008` and `Boot0009` and left **exactly 1** entry (`Boot0008`).

2. **`bcdedit /enum firmware` inside Windows after first boot:**
   - `{bootmgr}` (`Windows Boot Manager`, `path \EFI\Microsoft\Boot\bootmgfw.efi`) is **first** in `{fwbootmgr}` `displayorder`.
   - `{83bd92eb-ff82-11f1-89df-806e6f6e6963}` (`Firmware Application (101fffff)`, same `device partition=\Device\HarddiskVolume1`, same `path \EFI\Microsoft\Boot\bootmgfw.efi`, same `description Windows Boot Manager`) is **second** in `displayorder`.

**Mechanism:**
- `efibootmgr -c` creates a minimal `EFI_LOAD_OPTION` without Windows' `OptionalData` (`WINDOWS\0` + `BCDOBJECT={9dea862c-5cdd-4e70-acc1-f32b344d4795}`).
- Windows does not recognize that entry as `{bootmgr}` — it shows up as a generic `Firmware Application (101fffff)`.
- On first boot, Windows registers its own `{bootmgr}` (with `OptionalData`) as a new `Boot####` entry (`Boot0009`) and prepends it ahead of `Boot0008`.
- On the next deploy, Linux sees both `Boot0008` and `Boot0009`, deletes both, creates a bare `Boot0008` again, and the cycle repeats.

---

## 4. Fix Options

| Option | Approach | Trade-off |
|---|---|---|
| **1A** | Keep `efibootmgr` stale cleanup, **stop** calling `efibootmgr -c`, rely on `\EFI\Boot\bootx64.efi` fallback so Windows creates `{bootmgr}` itself. | Simplest, zero binary blob. Risk: some physical motherboards with old `BootOrder` may boot PXE/another disk first until fallback runs once. |
| **1B** | Keep `efibootmgr -c` and pass Windows `OptionalData` (`WINDOWS` + `BCDOBJECT={9dea862c-5cdd-4e70-acc1-f32b344d4795}`) via `efibootmgr -@ <file>`. | Creates `{bootmgr}` directly from Linux with immediate `BootOrder` priority and 1 entry from boot 1. Risk: depends on `efibootmgr -@` support and exact Windows `OptionalData` byte format. |
| **2** | Keep current Linux `efibootmgr -c` + delete duplicate `Firmware Application` `Windows Boot Manager` entries during Windows post-install (`bcdedit /enum firmware` + `/delete`). | No binary blob and handles firmware-created duplicates too. Risk: still shows 2 entries for 1 reboot before Windows agent/post-install runs. |
