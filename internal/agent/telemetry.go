package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type cpuStatSample struct {
	total  uint64
	idle   uint64
	iowait uint64
}

type procStatSnapshot struct {
	agg   cpuStatSample
	cores []cpuStatSample
}

type diskStatSample struct {
	readsCompleted  uint64
	sectorsRead     uint64
	writesCompleted uint64
	sectorsWritten  uint64
	msDoingIO       uint64
}

// deployTelemetrySnapshot holds a single delta-sampled view of client CPU,
// target disk throughput/utilization, NIC RX/TX rate, and available RAM.
type deployTelemetrySnapshot struct {
	HasCPU         bool
	CPUBusyPct     float64
	MaxCoreBusyPct float64
	IOWaitPct      float64

	HasDisk       bool
	DiskReadMBps  float64
	DiskReadIOPS  float64
	DiskWriteMBps float64
	DiskWriteIOPS float64
	DiskUtilPct   float64

	HasNICRx  bool
	NICRxMBps float64

	HasNICTx  bool
	NICTxMBps float64

	HasMem          bool
	MemAvailableMiB uint64
}

// Format renders the sampled telemetry into a compact log suffix.
func (s deployTelemetrySnapshot) Format(includeNICRx bool) string {
	var parts []string
	if s.HasDisk {
		parts = append(parts, fmt.Sprintf("wr %.1f MB/s (util %.0f%%, %.0f iops)",
			s.DiskWriteMBps, s.DiskUtilPct, s.DiskWriteIOPS))
	}
	if s.HasCPU {
		if s.MaxCoreBusyPct > 0 {
			parts = append(parts, fmt.Sprintf("cpu %.0f%% (max_core %.0f%%, iowait %.0f%%)",
				s.CPUBusyPct, s.MaxCoreBusyPct, s.IOWaitPct))
		} else {
			parts = append(parts, fmt.Sprintf("cpu %.0f%% (iowait %.0f%%)",
				s.CPUBusyPct, s.IOWaitPct))
		}
	}
	if includeNICRx && s.HasNICRx {
		parts = append(parts, fmt.Sprintf("nic_rx %.1f MB/s", s.NICRxMBps))
	}
	return strings.Join(parts, " | ")
}

// FormatCapture renders sampled telemetry for capture operations (disk read,
// CPU, NIC TX upload rate, and available RAM).
func (s deployTelemetrySnapshot) FormatCapture() string {
	var parts []string
	if s.HasDisk {
		parts = append(parts, fmt.Sprintf("rd %.1f MB/s (util %.0f%%, %.0f iops)",
			s.DiskReadMBps, s.DiskUtilPct, s.DiskReadIOPS))
	}
	if s.HasCPU {
		if s.MaxCoreBusyPct > 0 {
			parts = append(parts, fmt.Sprintf("cpu %.0f%% (max_core %.0f%%, iowait %.0f%%)",
				s.CPUBusyPct, s.MaxCoreBusyPct, s.IOWaitPct))
		} else {
			parts = append(parts, fmt.Sprintf("cpu %.0f%% (iowait %.0f%%)",
				s.CPUBusyPct, s.IOWaitPct))
		}
	}
	if s.HasNICTx {
		parts = append(parts, fmt.Sprintf("nic_tx %.1f MB/s", s.NICTxMBps))
	}
	if s.HasMem {
		parts = append(parts, fmt.Sprintf("mem_avail %d MiB", s.MemAvailableMiB))
	}
	return strings.Join(parts, " | ")
}

type deployTelemetrySampler struct {
	mu             sync.Mutex
	diskDev        string
	readProcStat   func() (string, error)
	readDiskStats  func() (string, error)
	readNICRxBytes func() (uint64, error)
	readNICTxBytes func() (uint64, error)
	readMemInfo    func() (string, error)

	initialized bool
	prevTime    time.Time
	hasPrevCPU  bool
	prevCPU     procStatSnapshot
	hasPrevDisk bool
	prevDisk    diskStatSample
	hasPrevNIC  bool
	prevNICRx   uint64
	hasPrevTx   bool
	prevNICTx   uint64
}

func newLiveDeployTelemetrySampler(diskPath, nicName string) *deployTelemetrySampler {
	if runtime.GOOS != "linux" {
		return nil
	}
	dev := filepath.Base(strings.TrimSpace(diskPath))
	if dev == "." || dev == "/" {
		dev = ""
	}
	nic := strings.TrimSpace(nicName)
	var readNICRx, readNICTx func() (uint64, error)
	if nic != "" && !strings.ContainsAny(nic, "/\\") {
		rxPath := filepath.Join("/sys/class/net", nic, "statistics", "rx_bytes")
		txPath := filepath.Join("/sys/class/net", nic, "statistics", "tx_bytes")
		readNICRx = func() (uint64, error) {
			raw, err := os.ReadFile(rxPath)
			if err != nil {
				return 0, err
			}
			return strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		}
		readNICTx = func() (uint64, error) {
			raw, err := os.ReadFile(txPath)
			if err != nil {
				return 0, err
			}
			return strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
		}
	}
	return &deployTelemetrySampler{
		diskDev: dev,
		readProcStat: func() (string, error) {
			raw, err := os.ReadFile("/proc/stat")
			return string(raw), err
		},
		readDiskStats: func() (string, error) {
			raw, err := os.ReadFile("/proc/diskstats")
			return string(raw), err
		},
		readNICRxBytes: readNICRx,
		readNICTxBytes: readNICTx,
		readMemInfo: func() (string, error) {
			raw, err := os.ReadFile("/proc/meminfo")
			return string(raw), err
		},
	}
}

// Sample captures current /proc and /sys counters and returns deltas since the
// previous sample. The first call establishes the baseline and returns (_, false).
func (s *deployTelemetrySampler) Sample(now time.Time) (deployTelemetrySnapshot, bool) {
	if s == nil {
		return deployTelemetrySnapshot{}, false
	}

	var (
		curCPU     procStatSnapshot
		hasCurCPU  bool
		curDisk    diskStatSample
		hasCurDisk bool
		curNICRx   uint64
		hasCurNIC  bool
		curNICTx   uint64
		hasCurTx   bool
		memAvail   uint64
		hasMem     bool
	)
	if s.readProcStat != nil {
		if raw, err := s.readProcStat(); err == nil {
			curCPU, hasCurCPU = parseProcStat(raw)
		}
	}
	if s.readDiskStats != nil && s.diskDev != "" {
		if raw, err := s.readDiskStats(); err == nil {
			curDisk, hasCurDisk = parseProcDiskStats(raw, s.diskDev)
		}
	}
	if s.readNICRxBytes != nil {
		if rx, err := s.readNICRxBytes(); err == nil {
			curNICRx = rx
			hasCurNIC = true
		}
	}
	if s.readNICTxBytes != nil {
		if tx, err := s.readNICTxBytes(); err == nil {
			curNICTx = tx
			hasCurTx = true
		}
	}
	if s.readMemInfo != nil {
		if raw, err := s.readMemInfo(); err == nil {
			memAvail, hasMem = parseMemAvailableMiB(raw)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.initialized {
		s.initialized = true
		s.prevTime = now
		s.hasPrevCPU, s.prevCPU = hasCurCPU, curCPU
		s.hasPrevDisk, s.prevDisk = hasCurDisk, curDisk
		s.hasPrevNIC, s.prevNICRx = hasCurNIC, curNICRx
		s.hasPrevTx, s.prevNICTx = hasCurTx, curNICTx
		return deployTelemetrySnapshot{}, false
	}

	dt := now.Sub(s.prevTime).Seconds()
	if dt <= 0.05 {
		return deployTelemetrySnapshot{}, false
	}

	var out deployTelemetrySnapshot
	if hasCurCPU && s.hasPrevCPU {
		if busy, iowait, ok := diffCPUStat(s.prevCPU.agg, curCPU.agg); ok {
			out.HasCPU = true
			out.CPUBusyPct = busy
			out.IOWaitPct = iowait
			if len(curCPU.cores) > 0 && len(curCPU.cores) == len(s.prevCPU.cores) {
				var maxCore float64
				for i := range curCPU.cores {
					if cb, _, cok := diffCPUStat(s.prevCPU.cores[i], curCPU.cores[i]); cok && cb > maxCore {
						maxCore = cb
					}
				}
				out.MaxCoreBusyPct = maxCore
			}
		}
	}
	if hasCurDisk && s.hasPrevDisk &&
		curDisk.sectorsRead >= s.prevDisk.sectorsRead &&
		curDisk.readsCompleted >= s.prevDisk.readsCompleted &&
		curDisk.sectorsWritten >= s.prevDisk.sectorsWritten &&
		curDisk.writesCompleted >= s.prevDisk.writesCompleted &&
		curDisk.msDoingIO >= s.prevDisk.msDoingIO {
		dReadSectors := curDisk.sectorsRead - s.prevDisk.sectorsRead
		dReads := curDisk.readsCompleted - s.prevDisk.readsCompleted
		dSectors := curDisk.sectorsWritten - s.prevDisk.sectorsWritten
		dWrites := curDisk.writesCompleted - s.prevDisk.writesCompleted
		dMsIO := curDisk.msDoingIO - s.prevDisk.msDoingIO
		util := (float64(dMsIO) / (dt * 1000.0)) * 100.0
		if util > 100 {
			util = 100
		}
		out.HasDisk = true
		out.DiskReadMBps = (float64(dReadSectors) * 512.0 / (1024.0 * 1024.0)) / dt
		out.DiskReadIOPS = float64(dReads) / dt
		out.DiskWriteMBps = (float64(dSectors) * 512.0 / (1024.0 * 1024.0)) / dt
		out.DiskWriteIOPS = float64(dWrites) / dt
		out.DiskUtilPct = util
	}
	if hasCurNIC && s.hasPrevNIC && curNICRx >= s.prevNICRx {
		out.HasNICRx = true
		out.NICRxMBps = (float64(curNICRx-s.prevNICRx) / (1024.0 * 1024.0)) / dt
	}
	if hasCurTx && s.hasPrevTx && curNICTx >= s.prevNICTx {
		out.HasNICTx = true
		out.NICTxMBps = (float64(curNICTx-s.prevNICTx) / (1024.0 * 1024.0)) / dt
	}
	if hasMem {
		out.HasMem = true
		out.MemAvailableMiB = memAvail
	}

	s.prevTime = now
	s.hasPrevCPU, s.prevCPU = hasCurCPU, curCPU
	s.hasPrevDisk, s.prevDisk = hasCurDisk, curDisk
	s.hasPrevNIC, s.prevNICRx = hasCurNIC, curNICRx
	s.hasPrevTx, s.prevNICTx = hasCurTx, curNICTx

	return out, out.HasCPU || out.HasDisk || out.HasNICRx || out.HasNICTx || out.HasMem
}

func parseCPUStatLine(fields []string) (cpuStatSample, bool) {
	// Fields: label user nice system idle [iowait irq softirq steal ...]
	if len(fields) < 5 {
		return cpuStatSample{}, false
	}
	var vals [8]uint64
	limit := len(fields) - 1
	if limit > len(vals) {
		limit = len(vals)
	}
	var total uint64
	for i := 0; i < limit; i++ {
		v, err := strconv.ParseUint(fields[i+1], 10, 64)
		if err != nil {
			return cpuStatSample{}, false
		}
		vals[i] = v
		total += v
	}
	return cpuStatSample{
		total:  total,
		idle:   vals[3],
		iowait: vals[4],
	}, true
}

func parseProcStat(raw string) (procStatSnapshot, bool) {
	var snap procStatSnapshot
	var hasAgg bool
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		sample, ok := parseCPUStatLine(fields)
		if !ok {
			continue
		}
		if fields[0] == "cpu" {
			snap.agg = sample
			hasAgg = true
		} else if len(fields[0]) > 3 && fields[0][3] >= '0' && fields[0][3] <= '9' {
			snap.cores = append(snap.cores, sample)
		}
	}
	return snap, hasAgg
}

func diffCPUStat(prev, cur cpuStatSample) (busyPct, iowaitPct float64, ok bool) {
	if cur.total <= prev.total || cur.idle < prev.idle || cur.iowait < prev.iowait {
		return 0, 0, false
	}
	dTotal := cur.total - prev.total
	dIdle := cur.idle - prev.idle
	dIOWait := cur.iowait - prev.iowait
	dIdleAll := dIdle + dIOWait
	if dIdleAll > dTotal {
		dIdleAll = dTotal
	}
	busyPct = (float64(dTotal-dIdleAll) / float64(dTotal)) * 100.0
	iowaitPct = (float64(dIOWait) / float64(dTotal)) * 100.0
	return busyPct, iowaitPct, true
}

func parseProcDiskStats(raw, devName string) (diskStatSample, bool) {
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		// /proc/diskstats has at least 14 fields; index 2 is device name,
		// 3 is reads completed, 5 is sectors read, 7 is writes completed,
		// 9 is sectors written, 12 is ms spent doing I/Os.
		if len(fields) < 13 || fields[2] != devName {
			continue
		}
		readsCompleted, errR1 := strconv.ParseUint(fields[3], 10, 64)
		sectorsRead, errR2 := strconv.ParseUint(fields[5], 10, 64)
		writesCompleted, err1 := strconv.ParseUint(fields[7], 10, 64)
		sectorsWritten, err2 := strconv.ParseUint(fields[9], 10, 64)
		msDoingIO, err3 := strconv.ParseUint(fields[12], 10, 64)
		if errR1 != nil || errR2 != nil || err1 != nil || err2 != nil || err3 != nil {
			return diskStatSample{}, false
		}
		return diskStatSample{
			readsCompleted:  readsCompleted,
			sectorsRead:     sectorsRead,
			writesCompleted: writesCompleted,
			sectorsWritten:  sectorsWritten,
			msDoingIO:       msDoingIO,
		}, true
	}
	return diskStatSample{}, false
}

func parseMemAvailableMiB(raw string) (uint64, bool) {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0, false
		}
		return kb / 1024, true
	}
	return 0, false
}

// parseSMBMountOptions extracts negotiated vers, rsize, wsize, and cache mount
// options for mountPoint from /proc/mounts content.
func parseSMBMountOptions(procMounts, mountPoint string) string {
	target := filepath.Clean(strings.TrimSpace(mountPoint))
	if target == "" || target == "." {
		return ""
	}
	var matchedOpts string
	for _, line := range strings.Split(procMounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		mp := strings.ReplaceAll(fields[1], `\040`, " ")
		if filepath.Clean(mp) == target {
			matchedOpts = fields[3]
		}
	}
	if matchedOpts == "" {
		return ""
	}
	kv := make(map[string]string)
	for _, opt := range strings.Split(matchedOpts, ",") {
		k, v, ok := strings.Cut(opt, "=")
		if !ok {
			continue
		}
		switch k {
		case "vers", "rsize", "wsize", "cache":
			kv[k] = v
		}
	}
	var out []string
	for _, k := range []string{"vers", "rsize", "wsize", "cache"} {
		if v, ok := kv[k]; ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	return strings.Join(out, " ")
}
