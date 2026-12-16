# lan-deploy Glossary

Concise domain and architecture terms shared across the server, client agent, PXE stack, and build scripts.

- **ProxyDHCP (`mode=proxy`)**: Coexists with an existing LAN DHCP router on UDP 67/4011, supplying only PXE boot metadata without handing out IP addresses. Strictly blocks `AutoApprove` so unintended office machines are never wiped automatically.
- **Standalone DHCP (`mode=standalone`)**: Full DHCP + PXE server for isolated deployment switches/VLANs, assigning IPv4 leases from a configured pool (`internal/pxe/lease_pool.go`).
- **Approve-to-Deploy Safety Gate**: State-machine invariant in `internal/server/queue.go` requiring explicit operator approval (`StateWaitingApproval` -> `StateQueued`) unless `Standalone` mode enables `AutoApprove`.
- **Smart Concurrency Queue**: Server-side admission controller (`QueueManager`) that bounds simultaneously deploying clients (`MaxConcurrency`) and notifies SSE subscribers via `Subscribe(fn)`.
- **Universal Image Deploy**: Deploying a single-partition Windows image (`.tbi`, `.wim`, `.img.zst`) cleanly to either **Legacy BIOS** (MBR + active NTFS partition + `bcd_legacy.template`) or **UEFI** (GPT + FAT32 ESP + MSR + NTFS + `bcd_uefi.template`).
- **BCD Template Patching (`internal/deploy/bcd.go`)**: Binary patching of pre-generated Windows Registry BCD hives (`bootassets/bcd/bcd_{uefi,legacy}.template`) to substitute target MBR Disk Signature / partition offset (Legacy) or GPT Disk GUID / partition GUID (UEFI) directly on Linux without WinPE.
- **`SystemAdapter` (`internal/agent/adapter.go`)**: Boundary separating deployment orchestration (`AgentRunner`) from OS/hardware effects. `LiveAdapter` invokes real Linux disk/mount/imaging/RTC tools; `DryRunAdapter` simulates disk/imaging steps while still exercising live HTTP registration, BCD hive patching, and capacity/hostname validation.
- **`CommandSpec` (`internal/deploy/exec.go`)**: Shell-free process specification and multi-stage `os/exec` pipeline runner used by `internal/deploy` instead of `sh -c`.
- **TeraByte Disk ID (`l<N>`)**: 0-based drive index passed to TeraByte `imagel` (`-d:lN`), resolved via `deploy.ResolveTeraByteDiskID` within a single bus family (preserving removable USB ordering) and failing closed on mixed internal bus families.
- **Safe File Seam (`internal/server/safefile.go`)**: Shared HTTP asset resolver enforcing raw traversal rejection (`hasTraversalAttempt`), `filepath.EvalSymlinks` root containment, and regular-file checks across `/images/`, `/plugins/`, `/winpe/`, and `/boot/`.
