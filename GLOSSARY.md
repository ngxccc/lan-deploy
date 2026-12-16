# lan-deploy Glossary

Core domain and architecture terms shared across the server, client agent, PXE stack, and build scripts.

- **ProxyDHCP (`mode=proxy`)**: Coexists with an existing LAN DHCP router on UDP 67/4011 and returns only PXE boot metadata without leasing IP addresses. Strictly blocks `AutoApprove` so unintended office machines are never wiped automatically.
- **Standalone DHCP (`mode=standalone`)**: Full DHCP and PXE server for isolated deployment switches or VLANs. Leases IPv4 addresses from a configured pool (`internal/pxe/lease_pool.go`).
- **Approve-to-Deploy Safety Gate**: State-machine invariant in `internal/server/queue.go` that keeps new clients in `StatePendingApproval` until an operator approves them to `StateQueued` (unless `Standalone` mode enables `AutoApprove`).
- **Smart Concurrency Queue**: Server-side admission controller (`QueueManager`) that bounds simultaneous deployments (`MaxConcurrency`) and notifies SSE subscribers through `Subscribe(fn)`.
- **Universal Image Deploy**: Deploys a single-partition Windows image (`.tbi`, `.wim`, `.img.zst`) to either **Legacy BIOS** (MBR + active NTFS partition + `bcd_legacy.template`) or **UEFI** (GPT + FAT32 ESP + MSR + NTFS + `bcd_uefi.template`).
- **BCD Template Patching (`internal/deploy/bcd.go`)**: Binary patching of pre-generated Windows Registry BCD hives (`bootassets/bcd/bcd_{uefi,legacy}.template`) to substitute target MBR Disk Signature and partition offset (Legacy) or GPT Disk GUID and partition GUID (UEFI) directly on Linux without WinPE.
- **`SystemAdapter` (`internal/agent/adapter.go`)**: Interface between deployment orchestration (`AgentRunner`) and host OS effects. `LiveAdapter` invokes real Linux disk, mount, imaging, and RTC tools; `DryRunAdapter` simulates destructive host steps while still running live HTTP registration, BCD hive patching, and capacity/hostname validation.
- **`CommandSpec` (`internal/deploy/exec.go`)**: Shell-free process specification and multi-stage `os/exec` pipeline runner used by `internal/deploy` instead of `sh -c`.
- **TeraByte Disk ID (`l<N>`)**: 0-based drive index passed to TeraByte `imagel` (`--d:lN@0x<part>`). Resolved by `deploy.ResolveTeraByteDiskID` within a single bus family (preserving removable USB `sd*` ordering) and failing closed whenever multiple bus families coexist.
- **Safe File Containment (`internal/server/safefile.go`)**: Shared HTTP asset resolver that rejects raw traversal (`hasTraversalAttempt`), enforces `filepath.EvalSymlinks` root containment, and verifies regular files across `/images/`, `/plugins/`, `/winpe/`, and `/boot/`.
