package deploy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

const (
	minWindowsProbePartBytes uint64 = 15 * gibBytes
	maxWindowsProbeParts            = 4
	windowsProbePerPartCap          = 2 * time.Second
	windowsProbeTotalCap            = 4 * time.Second
)

var dmiGarbageStrings = map[string]struct{}{
	"to be filled by o.e.m.":            {},
	"default string":                    {},
	"system product name":               {},
	"system manufacturer":               {},
	"system serial number":              {},
	"system version":                    {},
	"base board product name":           {},
	"base board manufacturer":           {},
	"chassis asset tag":                 {},
	"not specified":                     {},
	"not applicable":                    {},
	"none":                              {},
	"n/a":                               {},
	"o.e.m.":                            {},
	"oem":                               {},
	"invalid":                           {},
	"unknown":                           {},
	"00000000":                          {},
	"123456789":                         {},
	"type1productconfigid":              {},
	"filled by o.e.m.":                  {},
	"to be filled by oem":               {},
	"standard pc (i440fx + piix, 1996)": {},
}

// cleanDMIString strips whitespace and drops common OEM placeholder strings.
func cleanDMIString(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if _, junk := dmiGarbageStrings[strings.ToLower(s)]; junk {
		return ""
	}
	// Drop all-zero or all-F placeholder strings of length >= 4.
	if len(s) >= 4 {
		allSame := true
		for i := 1; i < len(s); i++ {
			if s[i] != s[0] {
				allSame = false
				break
			}
		}
		if allSame && (s[0] == '0' || s[0] == 'f' || s[0] == 'F' || s[0] == 'x' || s[0] == 'X') {
			return ""
		}
	}
	return s
}

func readCleanDMI(field string) string {
	return cleanDMIString(readTrimmedFile(filepath.Join("/sys/class/dmi/id", field)))
}

// readCPUHasAVX inspects /proc/cpuinfo flags and reports whether the CPU supports AVX.
// Returns nil when the file cannot be read or contains no flags line (e.g. non-x86 / mock).
func readCPUHasAVX(path string) *bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parseCPUHasAVX(string(b))
}

// parseCPUHasAVX parses /proc/cpuinfo content and returns &true if "avx" appears in the flags list,
// &false if a flags line exists without "avx", or nil if no flags line is present.
func parseCPUHasAVX(raw string) *bool {
	foundFlags := false
	for _, line := range strings.Split(raw, "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		if strings.ToLower(strings.TrimSpace(parts[0])) != "flags" {
			continue
		}
		foundFlags = true
		for _, tok := range strings.Fields(parts[1]) {
			if strings.EqualFold(tok, "avx") {
				v := true
				return &v
			}
		}
	}
	if !foundFlags {
		return nil
	}
	v := false
	return &v
}

// parseCPUInfo extracts CPU model name, physical core count, and logical thread count from /proc/cpuinfo content.
func parseCPUInfo(raw string) (model string, cores int, threads int) {
	type coreKey struct {
		phys string
		core string
	}
	uniqueCores := make(map[coreKey]struct{})
	var curPhys, curCore string
	var reportedCores int
	inBlock := false

	flushBlock := func() {
		if !inBlock {
			return
		}
		if curCore != "" {
			uniqueCores[coreKey{phys: curPhys, core: curCore}] = struct{}{}
		}
		curPhys = ""
		curCore = ""
		inBlock = false
	}

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flushBlock()
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(parts[0]))
		val := strings.TrimSpace(parts[1])
		switch key {
		case "processor":
			if inBlock {
				flushBlock()
			}
			inBlock = true
			threads++
		case "model name", "hardware":
			if model == "" && val != "" {
				model = strings.Join(strings.Fields(val), " ")
			}
		case "physical id":
			curPhys = val
		case "core id":
			curCore = val
		case "cpu cores":
			if reportedCores == 0 {
				if n, err := strconv.Atoi(val); err == nil && n > 0 {
					reportedCores = n
				}
			}
		}
	}
	flushBlock()

	switch {
	case len(uniqueCores) > 0:
		cores = len(uniqueCores)
	case reportedCores > 0:
		cores = reportedCores
	case threads > 0:
		cores = threads
	}
	return model, cores, threads
}

func readCPUInfo(procCPUInfoPath string) (string, int, int) {
	b, err := os.ReadFile(procCPUInfoPath)
	if err != nil {
		return "", 0, 0
	}
	return parseCPUInfo(string(b))
}

func readUint64File(path string) uint64 {
	s := readTrimmedFile(path)
	if s == "" {
		return 0
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func detectNICInfo(sysClassNetDir, ifaceName string) *contract.NICInfo {
	ifaceName = strings.TrimSpace(ifaceName)
	if ifaceName == "" {
		return nil
	}
	nicDir := filepath.Join(sysClassNetDir, ifaceName)
	info := &contract.NICInfo{Name: ifaceName}

	if speedStr := readTrimmedFile(filepath.Join(nicDir, "speed")); speedStr != "" {
		if spd, err := strconv.Atoi(speedStr); err == nil && spd > 0 {
			info.SpeedMbps = spd
		}
	}
	if dup := strings.ToLower(readTrimmedFile(filepath.Join(nicDir, "duplex"))); dup == "full" || dup == "half" {
		info.Duplex = dup
	}
	if mtuStr := readTrimmedFile(filepath.Join(nicDir, "mtu")); mtuStr != "" {
		if mtu, err := strconv.Atoi(mtuStr); err == nil && mtu > 0 {
			info.MTU = mtu
		}
	}
	if oper := strings.ToLower(readTrimmedFile(filepath.Join(nicDir, "operstate"))); oper != "" {
		info.LinkUp = oper == "up" || oper == "unknown"
	} else if info.SpeedMbps > 0 {
		info.LinkUp = true
	}
	if st, err := os.Stat(filepath.Join(nicDir, "wireless")); err == nil && st.IsDir() {
		info.IsWireless = true
	}
	if driverLink, err := filepath.EvalSymlinks(filepath.Join(nicDir, "device", "driver")); err == nil && driverLink != "" {
		info.Driver = filepath.Base(driverLink)
	}
	statsDir := filepath.Join(nicDir, "statistics")
	info.RXErrors = readUint64File(filepath.Join(statsDir, "rx_errors"))
	info.TXErrors = readUint64File(filepath.Join(statsDir, "tx_errors"))
	info.RXDropped = readUint64File(filepath.Join(statsDir, "rx_dropped"))
	info.TXDropped = readUint64File(filepath.Join(statsDir, "tx_dropped"))
	return info
}

// ProbeNICStats reads fresh sysfs link and error counters for ifaceName on Linux.
func ProbeNICStats(ifaceName string) *contract.NICInfo {
	return detectNICInfo("/sys/class/net", ifaceName)
}

// scanPCIGPUs reads PCI VGA/3D/Display controllers directly from /sys/bus/pci/devices without lspci/pci.ids.
func scanPCIGPUs(sysBusPCIDir string) []contract.GPUInfo {
	entries, err := os.ReadDir(sysBusPCIDir)
	if err != nil {
		return nil
	}
	var gpus []contract.GPUInfo
	for _, entry := range entries {
		devDir := filepath.Join(sysBusPCIDir, entry.Name())
		classStr := strings.ToLower(strings.TrimSpace(readTrimmedFile(filepath.Join(devDir, "class"))))
		if !strings.HasPrefix(classStr, "0x03") {
			continue
		}
		vendorID := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(readTrimmedFile(filepath.Join(devDir, "vendor"))), "0x"))
		deviceID := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(readTrimmedFile(filepath.Join(devDir, "device"))), "0x"))
		if vendorID == "" && deviceID == "" {
			continue
		}
		gpus = append(gpus, contract.GPUInfo{
			VendorID: vendorID,
			DeviceID: deviceID,
			Name:     ResolveGPUName(vendorID, deviceID),
		})
	}
	return gpus
}

func detectDiskMediaType(blockDir, transport string) string {
	if strings.EqualFold(transport, "nvme") {
		return "ssd"
	}
	rot := readTrimmedFile(filepath.Join(blockDir, "queue", "rotational"))
	switch rot {
	case "0":
		return "ssd"
	case "1":
		return "hdd"
	default:
		return "unknown"
	}
}

func readDiskSerial(blockDir string) string {
	candidates := []string{
		filepath.Join(blockDir, "device", "serial"),
		filepath.Join(blockDir, "serial"),
	}
	for _, p := range candidates {
		if s := cleanDMIString(readTrimmedFile(p)); s != "" {
			return s
		}
	}
	return ""
}

type blkidEntry struct {
	FSType string
	Label  string
}

func parseBlkidExport(raw string) map[string]blkidEntry {
	out := make(map[string]blkidEntry)
	var curDev string
	var cur blkidEntry

	flush := func() {
		if curDev != "" {
			out[curDev] = cur
		}
		curDev = ""
		cur = blkidEntry{}
	}

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := line[:eq]
		v := line[eq+1:]
		switch k {
		case "DEVNAME":
			if curDev != "" {
				flush()
			}
			curDev = v
		case "TYPE":
			cur.FSType = strings.ToLower(strings.TrimSpace(v))
		case "LABEL":
			cur.Label = strings.TrimSpace(v)
		}
	}
	flush()
	return out
}

func probeBlkid(ctx context.Context) map[string]blkidEntry {
	bin, err := exec.LookPath("blkid")
	if err != nil {
		return nil
	}
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(runCtx, bin, "-o", "export").Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	return parseBlkidExport(string(out))
}

func scanDiskPartitions(diskName, blockDir, devDir string, blkidMap map[string]blkidEntry) []contract.DiskPartitionInfo {
	entries, err := os.ReadDir(blockDir)
	if err != nil {
		return nil
	}
	var parts []contract.DiskPartitionInfo
	for _, e := range entries {
		pname := e.Name()
		if !strings.HasPrefix(pname, diskName) || pname == diskName {
			continue
		}
		pDir := filepath.Join(blockDir, pname)
		if _, err := os.Stat(filepath.Join(pDir, "partition")); err != nil {
			continue
		}
		sizeStr := readTrimmedFile(filepath.Join(pDir, "size"))
		sectors, err := strconv.ParseUint(sizeStr, 10, 64)
		if err != nil || sectors == 0 {
			continue
		}
		devPath := filepath.ToSlash(filepath.Join(devDir, pname))
		info := contract.DiskPartitionInfo{
			Path:      devPath,
			SizeBytes: sectors * sectorSizeBytes,
		}
		if blk, ok := blkidMap[devPath]; ok {
			info.FSType = blk.FSType
			info.Label = blk.Label
		}
		parts = append(parts, info)
	}
	sort.Slice(parts, func(i, j int) bool {
		return parts[i].Path < parts[j].Path
	})
	return parts
}

// probeExistingWindowsHostname performs a bounded, read-only boot-time probe on existing NTFS
// partitions (>= 15 GiB, max 4 partitions, 2s/part, 4s total cap) to read the installed Windows
// ComputerName from Windows/System32/config/SYSTEM. Returns "" silently on any error or timeout.
func probeExistingWindowsHostname(ctx context.Context, disks []contract.DiskInfo) string {
	ntfsBin, err := exec.LookPath("ntfs-3g")
	if err != nil {
		return ""
	}
	hivexBin, err := exec.LookPath("hivexget")
	if err != nil {
		return ""
	}

	var candidates []string
	for _, d := range disks {
		if IsRemovableDisk(d) {
			continue
		}
		for _, p := range d.Partitions {
			if p.SizeBytes < minWindowsProbePartBytes {
				continue
			}
			if p.FSType != "" && !strings.EqualFold(p.FSType, "ntfs") {
				continue
			}
			candidates = append(candidates, p.Path)
			if len(candidates) >= maxWindowsProbeParts {
				break
			}
		}
		if len(candidates) >= maxWindowsProbeParts {
			break
		}
	}
	if len(candidates) == 0 {
		return ""
	}

	totalCtx, cancelTotal := context.WithTimeout(ctx, windowsProbeTotalCap)
	defer cancelTotal()

	for _, partPath := range candidates {
		if totalCtx.Err() != nil {
			return ""
		}
		if name := probeSingleNTFSHostname(totalCtx, ntfsBin, hivexBin, partPath); name != "" {
			return name
		}
	}
	return ""
}

func probeSingleNTFSHostname(parentCtx context.Context, ntfsBin, hivexBin, partPath string) string {
	partCtx, cancel := context.WithTimeout(parentCtx, windowsProbePerPartCap)
	defer cancel()

	mntDir, err := os.MkdirTemp("", "lan-deploy-hostprobe-*")
	if err != nil {
		return ""
	}
	mounted := false
	defer func() {
		if mounted {
			uCtx, uCancel := context.WithTimeout(context.Background(), 2*time.Second)
			uErr := exec.CommandContext(uCtx, "umount", mntDir).Run()
			uCancel()
			if uErr != nil {
				lCtx, lCancel := context.WithTimeout(context.Background(), 2*time.Second)
				uErr = exec.CommandContext(lCtx, "umount", "-l", mntDir).Run()
				lCancel()
			}
			if uErr != nil {
				return
			}
		}
		_ = os.RemoveAll(mntDir)
	}()

	mountCmd := exec.CommandContext(partCtx, ntfsBin, "-o", "ro,norecover", partPath, mntDir)
	if err := mountCmd.Run(); err != nil {
		return ""
	}
	mounted = true

	hivePath := findCaseInsensitivePath(mntDir, []string{"Windows", "System32", "config", "SYSTEM"})
	if hivePath == "" {
		return ""
	}

	// Try ControlSet001 first, then ControlSet002.
	for _, cs := range []string{"ControlSet001", "ControlSet002"} {
		out, err := exec.CommandContext(partCtx, hivexBin, hivePath, cs+`\Control\ComputerName\ComputerName`, "ComputerName").Output()
		if err != nil {
			continue
		}
		candidate := strings.TrimSpace(strings.Trim(string(out), "\"\r\n\x00"))
		if candidate != "" && contract.ValidateNetBIOSHostname(candidate) == nil {
			return candidate
		}
	}
	return ""
}

func findCaseInsensitivePath(base string, segments []string) string {
	cur := base
	for _, seg := range segments {
		entries, err := os.ReadDir(cur)
		if err != nil {
			return ""
		}
		matched := ""
		for _, e := range entries {
			if strings.EqualFold(e.Name(), seg) {
				matched = filepath.Join(cur, e.Name())
				break
			}
		}
		if matched == "" {
			return ""
		}
		cur = matched
	}
	return cur
}
