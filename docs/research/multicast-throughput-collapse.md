# Multicast Throughput Collapse Investigation (~1 MB/s on 100 Mbps / Degraded Link)

Grounded in source code and git history on `main` (`5669ed5`).

---

## 1. Code-Verified Causes

### A. Hardcoded 1 MiB/s–1.19 MiB/s Floor (Explains Why It Locks at ~1 MB/s)
- `internal/mcast/sender.go:286-294`:
  - `minRateBytes` defaults to `ceilingBytes / 8`, clamped to `[1 MiB/s, 10 MiB/s]`.
- `internal/netdiag/nic.go:118-127`:
  - `ComputeAutoMulticastCeilingBps` sets `ceilingBytes = 80%` of the **lowest** negotiated link speed (`int64(minSpeed) * 100000`), clamped to `[1 MiB/s, 500 MiB/s]`.
- On a **100 Mbps** link (or when a single receiver flaps/negotiates down to 100 Mbps) with `NetworkAutoTune: true` (default in `internal/contract/types.go:425`):
  - `ceilingBytes` drops 10× from `100 MiB/s` to **`10,000,000 B/s` (80 Mbps / 9.54 MiB/s)**.
  - `minRateBytes` drops 8× from `10 MiB/s` to **`1,250,000 B/s` (10.0 Mbps / 1.19 MiB/s)**.

### B. Asymmetric BBR-Style Backoff Spiral + Near-Zero Recovery Probability
In `internal/mcast/rate_controller.go:142-197`:
- **Aggressive decrease** (`:154-171`): Any block with `retrans/numChunks > 5.0%` **or** `hadTimeout == true` (even a single lost `PacketBlockEnd` or `PacketAck`) cuts `curRateBytes` by **`× 0.88`** (`-12%`), or down to `0.90 × deliveryRate` if higher.
  - Because `blockDur = time.Since(head.blockStart)` (`internal/mcast/sender.go:920`) includes `ackTimeout` stalls and retransmissions, `deliveryRate` collapses during a stall and reinforces the cut.
  - From `10 MB/s` (80 Mbps), just **17 affected blocks** drive `curRateBytes` to the floor (`10e6 × 0.88^17 ≈ 1.14 MB/s`).
- **Mild decrease** (`:172-180`): Any block with `retrans > 0 && rttRatio > 1.5` cuts **`× 0.95`** (`-5%`).
- **Virtually unreachable recovery** (`:181-197`): Probing up (`+5%` or `1.10 × deliveryRate`) requires **`4` consecutive clean blocks** (`retrans == 0 && rttRatio <= 1.25`).
  - On a 128-chunk block with just `1%` unrecovered chunk loss: `P(clean block) = 0.99^128 ≈ 27.6%`, `P(4 consecutive clean) = 0.276^4 ≈ 0.58%`.
  - Under sustained loss, the controller ratchets monotonically down to `minRateBytes` (**~1.19 MiB/s**) and stays pinned there.

### C. `ackTimeout` Stall Serialization (Alone Can Drive Throughput < 1 MB/s)
- Block size is only `128 × 1400 = 179,200 B` (**~175 KiB**) (`internal/mcast/protocol.go:25-30`).
- Receiver only emits `PacketNack` upon receiving `PacketBlockEnd` (`internal/mcast/receiver.go:554-565, 650-677`). A dropped `PacketBlockEnd` or `PacketAck` stalls the sender for the entire `ackTimeout`.
- `rateController.RecordRTT` (`internal/mcast/rate_controller.go:63-95`) sets `ackTimeout = clamp(3*SRTT + 4*RTTVAR, 35ms, 250ms)`.
- At `ackTimeout = 250ms`, a single stalled block yields **`175 KiB / 0.250s = 0.70 MiB/s` (5.9 Mbps)**.
- On block CRC32 mismatch (`internal/mcast/receiver.go:569-578`), the receiver wipes the entire slot (`resetRXBlock`) and NACKs all 128 chunks (`100%` retransmit).

### D. Single-Straggler Fleet Drag & Slow Eviction
- `mergeBitmask` (`internal/mcast/wave_window.go:219`) retransmits the union of all NACKs to the entire multicast group and feeds that count into the wave's single global `rateCtrl`.
- `MaxSilentRounds = 40` and `MaxBlockRetries = 60` (`internal/mcast/sender.go:123-128`). A flapping receiver that answers once resets `peer.silentRounds = 0` (`sender.go:730, 745`) and is not evicted.
- If any single receiver lacks `FlagPipelineW2`, the entire wave falls back to `W=1` (`sender.go:497-504`). Even under `W=2`, head block completion is strictly serialized (`sender.go:1032-1102`).

### E. Silent Linux `SO_RCVBUF` Clamping
- `internal/mcast/receiver.go:257` calls `dataConn.SetReadBuffer(4 << 20)` (4 MiB).
- On Linux, `SO_RCVBUF` (not `SO_RCVBUFFORCE`) is **silently capped** to `net.core.rmem_max` (default typically **208 KiB** = `212,992 B`) and returns `err == nil`, so the warning log never triggers.
- `208 KiB` holds only **1.16×** one 175 KiB block (`0.59×` of a W=2 350 KiB window). Minor receiver scheduling jitter causes silent kernel UDP drops → NACK → backoff spiral.
- Sender `dataConn.SetWriteBuffer(4 << 20)` (`internal/mcast/sender.go:304`) is similarly capped by `net.core.wmem_max`.

### F. Adaptive XOR FEC Overhead
- With `NetworkAutoTune: true`, `NewSender` enables `FECParity = DefaultFECParity = 8` (`internal/mcast/sender.go:132-133`), stepping immediately to `16` on any retransmit/timeout (`internal/mcast/fec.go:257-263`) — **`+12.5%` wire overhead** (not counted in `totalChunks` at `sender.go:880`).
- Cooldown requires `AdaptiveFECCooldown = 16` consecutive clean blocks (`fec.go:216, 265`).
- `fecDecoder.Recover` (`fec.go:322-380`) recovers only **1 missing chunk per stripe**; burst drops >16 packets still emit NACKs while paying parity overhead.

### G. Ruled Out (Verified Clean in Current Code)
- **Old 1 ms pacing floor bug**: Fixed in `bb497fe` (`internal/mcast/rate.go:135-147`). Previously `waitDur < 1ms` was clamped *up* to `1ms`, capping sends at `~1.4 MB/s`. Current code returns immediately when `waitDur < 1ms` and accumulates `r.next` cleanly.
- **IP fragmentation**: `DefaultChunkSize(1400) + HeaderSize(24) + IP/UDP(28) = 1452 B` (`PacketFEC` = `1454 B`) fits cleanly inside standard 1500-byte Ethernet MTU.
- **8× unit mismatch**: `ParseBitrate` (`protocol.go:167-205`) and `ComputeAutoMulticastCeilingBps` (`nic.go:120`) convert Mbps→B/s accurately. Note minor display difference only: `SpeedMBps` is binary MiB/s while `TargetBitrateMbps` / `ThroughputMbps` are decimal Mbps (`1 MiB/s ≈ 8.39 Mbps`).

### H. Key Git History
- `64a4d76` — Added `InitialBitrateBytesPerSec`, `AdaptiveBitrate` (original AIMD), and hardcoded `minRateBytes` floor `[1 MiB/s, 10 MiB/s]`.
- `8e9a9c9` — Tightened `RateLimiter` burst clamp to `[11 KiB, 22 KiB]` (`8–16` chunks).
- `bb497fe` — Fixed `RateLimiter` `1ms` floor bug (switched from token bucket to `r.next` deadline pacing).
- `6a21dac` — Replaced AIMD with BBR-style controller (`×0.88` backoff, `×1.05` after 4 clean blocks), added XOR FEC (`DefaultFECParity = 8`), double-buffered async reader.
- `f261847` — Added `W=2` pipelining and adaptive FEC (`0/4/8/16`).
- `6c5223a` — Extracted `rateController` and `waveWindow`, decoupled `ReceiveFile` disk flush from ACK, reused `ackTimer`, serviced `W=2` tail NACKs.

---

## 2. Network / Hardware Hypotheses (Require Empirical Verification)

1. **Switch multicast storm control / IGMP snooping rate-limit**: Many switches throttle unknown multicast (`239.255.100.x`) to ~1–10 Mbps.
2. **1 Gbps → 100 Mbps egress queue tail-drop**: Unmanaged/SOHO switches with small per-port buffers drop 10:1 micro-bursts (even the 8–16 packet `11–22 KiB` pacing burst).
3. **Physical cable fault / half-duplex fallback**: Damaged pair forces 100 Mbps or half-duplex, causing FCS/CRC drops and collisions.
4. **Windows/OS timer coalescing** on the sender turning `1 ms` waits into ~15 ms bursts if running the server on Windows under load.

---

## 3. Diagnostic Commands to Prove the Active Cause

Run on **sender and affected receiver(s)**:

```sh
# 1. Check NIC negotiated speed, duplex, and L1/L2 drops/CRC errors
ethtool <iface>
ethtool -S <iface> | grep -iE 'err|drop|crc|fcs|miss|fifo|over'
ip -s link show <iface>

# 2. Check Linux UDP socket buffer caps and silent kernel drops (RcvbufErrors)
sysctl net.core.rmem_max net.core.rmem_default net.core.wmem_max
nstat -az UdpInErrors UdpRcvbufErrors UdpInDatagrams

# 3. Isolate link/switch multicast limit vs. lan-deploy rateController/ackTimeout
#    (Compare UDP throughput at 10M vs 80M; if 10M drops or caps at ~1M -> switch/cable)
iperf3 -s # on receiver
iperf3 -c <rx_ip> -u -b 80M -l 1400 -t 10
#    Or multicast group test with packet capture:
tcpdump -i <iface> -n 'udp port 9000 or port 9001' -c 200
```

In `lan-deploy` server logs, grep for:
- `[Multicast][BBR] Điều chỉnh tốc độ phát` (confirms backoff spiral + shows exact `retPct` and `rttRatio`).
- `[Multicast][FEC] Điều chỉnh XOR FEC` (confirms FEC stepping `8 -> 16`).
- `Hoàn tất đợt` (confirms total retransmits and avg MB/s).

Quick A/B isolation in config: set `network_auto_tune: false` with explicit `multicast_max_bitrate: "60m"` (or `"40m"`) and re-run to separate BBR backoff from physical/switch loss.
