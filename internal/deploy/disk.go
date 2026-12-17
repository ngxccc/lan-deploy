package deploy

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"lan-deploy/internal/protocol"
)

const (
	sectorSizeBytes uint64 = 512
	mibBytes        uint64 = 1024 * 1024
	gibBytes        uint64 = 1024 * 1024 * 1024

	minSupportedDiskBytes uint64 = 32 * gibBytes
	minDynamicDiskBytes   uint64 = 2 * gibBytes
	minScaleDownDiskBytes uint64 = 40 * gibBytes
	minDataPartBytes      uint64 = 10 * gibBytes

	mbrStartSector     uint64 = 2048 // 1 MiB
	gptESPStartSector  uint64 = 2048 // 1 MiB
	gptESPSizeMiB      uint64 = 200
	gptMSRSizeMiB      uint64 = 16
	gptWinStartMiB     uint64 = 1 + gptESPSizeMiB + gptMSRSizeMiB // 217 MiB
	gptWinStartSector  uint64 = gptWinStartMiB * 2048             // 444416
	gptMSRStartSector  uint64 = (1 + gptESPSizeMiB) * 2048        // 411648
	trailingAlignBytes uint64 = 1 * mibBytes
)

// PartitionPlan defines the deterministic partition layout, disk identifiers, and
// exact shell-free commands to initialize a clean disk before restoring Windows.
type PartitionPlan struct {
	Firmware              protocol.FirmwareMode
	DiskPath              string
	DiskSignature         uint32 // 4-byte MBR signature (Legacy)
	DiskGUID              string // RFC 4122 UUID (UEFI GPT)
	ESPPartGUID           string // RFC 4122 UUID for EFI System Partition (UEFI GPT)
	WindowsPartGUID       string // RFC 4122 UUID for Windows C: partition (UEFI GPT)
	ESPPartPath           string
	WindowsPartPath       string
	DataPartPath          string
	WindowsPartIndex      int
	WindowsPartStartBytes uint64
	EffectiveLayout       protocol.PartitionLayoutMode
	EffectiveCSizeGB      int
	Warnings              []string
	Commands              []CommandSpec
}

// ProbeHardware gathers DMI hardware info, firmware/Secure Boot status, memory,
// network identity, and block devices on a Linux client.
func ProbeHardware(serverIP string) protocol.ClientRegistration {
	reg := protocol.ClientRegistration{
		Model:         readTrimmedFile("/sys/class/dmi/id/product_name"),
		Vendor:        readTrimmedFile("/sys/class/dmi/id/sys_vendor"),
		Serial:        readTrimmedFile("/sys/class/dmi/id/product_serial"),
		RAMBytes:      readMemTotalBytes("/proc/meminfo"),
		Firmware:      detectFirmware("/sys/firmware/efi"),
		SecureBoot:    detectSecureBoot("/sys/firmware/efi/efivars"),
		CIFSSupported: detectKernelFilesystem("/proc/filesystems", "cifs"),
		Arch:          runtime.GOARCH,
		Disks:         scanBlockDevices("/sys/block", "/dev"),
	}
	reg.IP, reg.MAC = detectNetworkIdentity(serverIP)
	return reg
}

func readTrimmedFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// HasKernelFilesystem reports whether fsName (for example, "cifs") appears in /proc/filesystems content.
func HasKernelFilesystem(procFilesystems, fsName string) bool {
	target := strings.TrimSpace(fsName)
	if target == "" {
		return false
	}
	for _, line := range strings.Split(procFilesystems, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[len(fields)-1] == target {
			return true
		}
	}
	return false
}

func detectKernelFilesystem(procPath, fsName string) bool {
	raw, err := os.ReadFile(procPath)
	if err != nil {
		return false
	}
	return HasKernelFilesystem(string(raw), fsName)
}

func detectFirmware(efiPath string) protocol.FirmwareMode {
	if fi, err := os.Stat(efiPath); err == nil && fi.IsDir() {
		return protocol.FirmwareUEFI
	}
	return protocol.FirmwareLegacy
}

func detectSecureBoot(efivarsDir string) bool {
	matches, err := filepath.Glob(filepath.Join(efivarsDir, "SecureBoot-*"))
	if err != nil || len(matches) == 0 {
		return false
	}
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil || len(data) == 0 {
			continue
		}
		if data[len(data)-1] == 1 {
			return true
		}
	}
	return false
}

func readMemTotalBytes(meminfoPath string) uint64 {
	b, err := os.ReadFile(meminfoPath)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			kb, err := strconv.ParseUint(fields[1], 10, 64)
			if err == nil {
				return kb * 1024
			}
		}
	}
	return 0
}

func detectNetworkIdentity(serverIP string) (ipAddr string, macAddr string) {
	var preferredIP string
	if strings.TrimSpace(serverIP) != "" {
		host := strings.TrimSpace(serverIP)
		if !strings.Contains(host, ":") {
			host = net.JoinHostPort(host, "80")
		}
		if conn, err := net.Dial("udp", host); err == nil {
			if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil {
				preferredIP = ua.IP.String()
			}
			_ = conn.Close()
		}
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return preferredIP, ""
	}

	var fallbackIP, fallbackMAC string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		mac := strings.ToLower(iface.HardwareAddr.String())
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok || ipNet.IP == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil {
				continue
			}
			ipStr := v4.String()
			if preferredIP != "" && ipStr == preferredIP {
				return ipStr, mac
			}
			if fallbackIP == "" {
				fallbackIP = ipStr
				fallbackMAC = mac
			}
		}
	}

	if preferredIP != "" {
		return preferredIP, fallbackMAC
	}
	return fallbackIP, fallbackMAC
}

func shouldSkipBlockDevice(name string) bool {
	prefixes := []string{"loop", "ram", "sr", "zram", "dm-", "fd", "nbd", "pmem", "mtd"}
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func scanBlockDevices(sysBlockDir, devDir string) []protocol.DiskInfo {
	entries, err := os.ReadDir(sysBlockDir)
	if err != nil {
		return nil
	}

	var disks []protocol.DiskInfo
	for _, e := range entries {
		name := e.Name()
		if shouldSkipBlockDevice(name) {
			continue
		}

		blockDir := filepath.Join(sysBlockDir, name)
		sizeStr := readTrimmedFile(filepath.Join(blockDir, "size"))
		sectors, err := strconv.ParseUint(sizeStr, 10, 64)
		if err != nil || sectors == 0 {
			continue
		}

		remStr := readTrimmedFile(filepath.Join(blockDir, "removable"))
		removable := remStr == "1"

		model := readTrimmedFile(filepath.Join(blockDir, "device", "model"))
		if model == "" {
			model = readTrimmedFile(filepath.Join(blockDir, "device", "name"))
		}

		transport := detectDiskTransport(name, blockDir)
		devPath := filepath.Join(devDir, name)
		partTable := detectPartitionTable(devPath)

		disks = append(disks, protocol.DiskInfo{
			Path:      devPath,
			Model:     model,
			SizeBytes: sectors * sectorSizeBytes,
			Transport: transport,
			Removable: removable,
			PartTable: partTable,
		})
	}

	sort.Slice(disks, func(i, j int) bool {
		return disks[i].Path < disks[j].Path
	})
	return disks
}

func detectDiskTransport(name, blockDir string) string {
	resolved, _ := filepath.EvalSymlinks(blockDir)
	lowerResolved := strings.ToLower(resolved)
	if strings.Contains(lowerResolved, "/usb") {
		return "usb"
	}
	if strings.HasPrefix(name, "nvme") {
		return "nvme"
	}
	if strings.HasPrefix(name, "vd") {
		return "virtio"
	}
	if strings.Contains(lowerResolved, "/virtio") {
		return "virtio"
	}
	if strings.Contains(lowerResolved, "/ata") || strings.Contains(lowerResolved, "/sata") {
		return "sata"
	}
	if strings.HasPrefix(name, "sd") {
		return "sata"
	}
	return "scsi"
}

func detectPartitionTable(devPath string) string {
	f, err := os.Open(devPath)
	if err != nil {
		return "unknown"
	}
	defer f.Close()

	buf := make([]byte, 1024)
	n, err := io.ReadFull(f, buf)
	if err != nil && n < 512 {
		return "unknown"
	}
	if n >= 520 && string(buf[512:520]) == "EFI PART" {
		return "gpt"
	}
	if n >= 512 && buf[510] == 0x55 && buf[511] == 0xAA {
		return "mbr"
	}
	return "unknown"
}

// SelectInternalDisks strictly filters out removable media and USB storage devices.
func SelectInternalDisks(disks []protocol.DiskInfo) []protocol.DiskInfo {
	out := make([]protocol.DiskInfo, 0, len(disks))
	for _, d := range disks {
		if d.Removable || strings.EqualFold(strings.TrimSpace(d.Transport), "usb") {
			continue
		}
		out = append(out, d)
	}
	return out
}

// FormatPartitionDevice returns the Linux partition block device path for a disk and 1-based partition number.
// For disks ending in a digit (e.g. /dev/nvme0n1, /dev/mmcblk0) it inserts 'p' (/dev/nvme0n1p1);
// otherwise it appends the number directly (/dev/sda1).
func FormatPartitionDevice(diskPath string, partNum int) string {
	if diskPath == "" {
		return ""
	}
	last := diskPath[len(diskPath)-1]
	if last >= '0' && last <= '9' {
		return fmt.Sprintf("%sp%d", diskPath, partNum)
	}
	return fmt.Sprintf("%s%d", diskPath, partNum)
}

func randomNonZeroUint32() (uint32, error) {
	var b [4]byte
	for i := 0; i < 16; i++ {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		v := binary.LittleEndian.Uint32(b[:])
		if v != 0 {
			return v, nil
		}
	}
	return 0x1A2B3C4D, nil
}

func randomUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		binary.BigEndian.Uint32(b[0:4]),
		binary.BigEndian.Uint16(b[4:6]),
		binary.BigEndian.Uint16(b[6:8]),
		binary.BigEndian.Uint16(b[8:10]),
		b[10:16],
	), nil
}

type diskCapacityResult struct {
	startBytes       uint64
	effectiveLayout  protocol.PartitionLayoutMode
	effectiveCSizeGB int
	warnings         []string
}

// MinRequiredDiskBytes computes the minimum disk size required for an image.
// When imageSizeBytes > 0, it uses max(2 GiB, imageSizeBytes * 2.5) to account
// for decompression overhead; otherwise it falls back to 32 GiB.
func MinRequiredDiskBytes(imageSizeBytes int64) uint64 {
	if imageSizeBytes <= 0 {
		return minSupportedDiskBytes
	}
	scaled := uint64(imageSizeBytes) * 5 / 2
	if scaled < minDynamicDiskBytes {
		return minDynamicDiskBytes
	}
	return scaled
}

func evaluateDiskCapacity(
	disk protocol.DiskInfo,
	fw protocol.FirmwareMode,
	layout protocol.PartitionLayoutMode,
	cSizeGB int,
	allowScaleDown bool,
	imageSizeBytes int64,
) (diskCapacityResult, error) {
	if cSizeGB <= 0 {
		cSizeGB = 100
	}
	if fw != protocol.FirmwareUEFI {
		fw = protocol.FirmwareLegacy
	}
	if layout != protocol.LayoutFullC {
		layout = protocol.LayoutSplitCD
	}

	var startBytes uint64
	if fw == protocol.FirmwareLegacy {
		startBytes = mbrStartSector * sectorSizeBytes // 1 MiB = 1048576
	} else {
		startBytes = gptWinStartSector * sectorSizeBytes // 217 MiB
	}

	minRequired := MinRequiredDiskBytes(imageSizeBytes)
	if disk.SizeBytes < minRequired {
		return diskCapacityResult{}, fmt.Errorf("disk %s is too small (%.1f GiB); minimum required is %.0f GiB",
			disk.Path, float64(disk.SizeBytes)/float64(gibBytes), float64(minRequired)/float64(gibBytes))
	}
	usableBytes := disk.SizeBytes - startBytes - trailingAlignBytes
	requestedCBytes := uint64(cSizeGB) * gibBytes

	res := diskCapacityResult{
		startBytes:       startBytes,
		effectiveLayout:  layout,
		effectiveCSizeGB: cSizeGB,
	}

	canScaleDown := allowScaleDown && (disk.SizeBytes >= minScaleDownDiskBytes || (imageSizeBytes > 0 && disk.SizeBytes >= minRequired))
	isDefaultSplit := layout == protocol.LayoutSplitCD && cSizeGB == 100 && imageSizeBytes > 0

	// Handle 120 GB SSD (~111 GiB real capacity) and smaller drives gracefully when AllowScaleDown is enabled.
	if usableBytes < requestedCBytes {
		if canScaleDown {
			res.effectiveLayout = protocol.LayoutFullC
			res.effectiveCSizeGB = int(usableBytes / gibBytes)
			if !isDefaultSplit {
				res.warnings = append(res.warnings, fmt.Sprintf(
					"disk %s usable capacity (%.1f GiB) is smaller than requested C: (%d GiB); automatically adjusted to Full C: (%d GiB)",
					disk.Path, float64(usableBytes)/float64(gibBytes), cSizeGB, res.effectiveCSizeGB,
				))
			}
		} else {
			return diskCapacityResult{}, fmt.Errorf("disk %s usable capacity (%.1f GiB) is smaller than requested C: (%d GiB) and scale-down is not permitted",
				disk.Path, float64(usableBytes)/float64(gibBytes), cSizeGB)
		}
	} else if layout == protocol.LayoutSplitCD {
		remaining := usableBytes - requestedCBytes
		// Treat a nominal 120 GB SSD (~111 GiB) with cSizeGB==100 or any disk leaving < 10 GiB
		// for D: as having insufficient room for a separate Data partition.
		notEnoughForD := remaining < minDataPartBytes || (cSizeGB == 100 && disk.SizeBytes <= 120*1000*1000*1000+gibBytes && remaining < 15*gibBytes)
		if notEnoughForD {
			if canScaleDown {
				res.effectiveLayout = protocol.LayoutFullC
				res.effectiveCSizeGB = int(usableBytes / gibBytes)
				res.warnings = append(res.warnings, fmt.Sprintf(
					"disk %s (%.1f GiB) does not leave sufficient space for D: after %d GiB C: (%.1f GiB remaining); automatically adjusted to Full C:",
					disk.Path, float64(disk.SizeBytes)/float64(gibBytes), cSizeGB, float64(remaining)/float64(gibBytes),
				))
			} else if remaining < minDataPartBytes {
				return diskCapacityResult{}, fmt.Errorf("disk %s leaves only %.1f GiB for D: (minimum 10 GiB required); enable allow_scale_down or use full_c",
					disk.Path, float64(remaining)/float64(gibBytes))
			} else {
				res.warnings = append(res.warnings, fmt.Sprintf(
					"disk %s (%.1f GiB) leaves tight space (%.1f GiB) for D: after %d GiB C:; enable allow_scale_down for 120 GB SSDs",
					disk.Path, float64(disk.SizeBytes)/float64(gibBytes), float64(remaining)/float64(gibBytes), cSizeGB,
				))
			}
		}
	} else {
		res.effectiveCSizeGB = int(usableBytes / gibBytes)
	}

	return res, nil
}

// AssessDiskCapacity evaluates disk capacity against the exact same thresholds used by
// PlanPartitions so server UI warnings never drift from agent partitioning decisions.
func AssessDiskCapacity(
	disk protocol.DiskInfo,
	fw protocol.FirmwareMode,
	layout protocol.PartitionLayoutMode,
	cSizeGB int,
	allowScaleDown bool,
) []string {
	return AssessDiskCapacityForImage(disk, fw, layout, cSizeGB, allowScaleDown, 0)
}

// AssessDiskCapacityForImage evaluates disk capacity using imageSizeBytes to size the minimum threshold.
func AssessDiskCapacityForImage(
	disk protocol.DiskInfo,
	fw protocol.FirmwareMode,
	layout protocol.PartitionLayoutMode,
	cSizeGB int,
	allowScaleDown bool,
	imageSizeBytes int64,
) []string {
	if disk.SizeBytes == 0 {
		return nil
	}
	res, err := evaluateDiskCapacity(disk, fw, layout, cSizeGB, allowScaleDown, imageSizeBytes)
	if err != nil {
		return []string{err.Error()}
	}
	return res.warnings
}

// PlanPartitions computes a safe, deterministic MBR or GPT partition plan and exact
// shell-free partitioning/formatting commands for the target disk.
func PlanPartitions(
	disk protocol.DiskInfo,
	fw protocol.FirmwareMode,
	layout protocol.PartitionLayoutMode,
	cSizeGB int,
	allowScaleDown bool,
) (*PartitionPlan, error) {
	return PlanPartitionsForImage(disk, fw, layout, cSizeGB, allowScaleDown, 0)
}

// PlanPartitionsForImage computes a partition plan using imageSizeBytes for minimum capacity checks.
func PlanPartitionsForImage(
	disk protocol.DiskInfo,
	fw protocol.FirmwareMode,
	layout protocol.PartitionLayoutMode,
	cSizeGB int,
	allowScaleDown bool,
	imageSizeBytes int64,
) (*PartitionPlan, error) {
	if strings.TrimSpace(disk.Path) == "" {
		return nil, fmt.Errorf("target disk path is empty")
	}
	if disk.Removable || strings.EqualFold(strings.TrimSpace(disk.Transport), "usb") {
		return nil, fmt.Errorf("refusing to partition removable/USB disk %s (transport=%s, removable=%v)",
			disk.Path, disk.Transport, disk.Removable)
	}
	if fw != protocol.FirmwareLegacy && fw != protocol.FirmwareUEFI {
		return nil, fmt.Errorf("unsupported firmware mode: %q", fw)
	}
	if layout != protocol.LayoutSplitCD && layout != protocol.LayoutFullC {
		return nil, fmt.Errorf("unsupported partition layout mode: %q", layout)
	}

	capEval, err := evaluateDiskCapacity(disk, fw, layout, cSizeGB, allowScaleDown, imageSizeBytes)
	if err != nil {
		return nil, err
	}
	startBytes := capEval.startBytes
	effectiveLayout := capEval.effectiveLayout
	effectiveCSizeGB := capEval.effectiveCSizeGB
	warnings := capEval.warnings

	plan := &PartitionPlan{
		Firmware:              fw,
		DiskPath:              disk.Path,
		WindowsPartStartBytes: startBytes,
		EffectiveLayout:       effectiveLayout,
		EffectiveCSizeGB:      effectiveCSizeGB,
		Warnings:              warnings,
	}

	switch fw {
	case protocol.FirmwareLegacy:
		sig, err := randomNonZeroUint32()
		if err != nil {
			return nil, fmt.Errorf("generate MBR disk signature: %w", err)
		}
		plan.DiskSignature = sig
		plan.WindowsPartIndex = 1
		plan.WindowsPartPath = FormatPartitionDevice(disk.Path, 1)

		var sfdiskBuf strings.Builder
		fmt.Fprintf(&sfdiskBuf, "label: dos\nlabel-id: 0x%08x\nunit: sectors\n\n", sig)
		if effectiveLayout == protocol.LayoutSplitCD {
			cSectors := (uint64(effectiveCSizeGB) * gibBytes) / sectorSizeBytes
			fmt.Fprintf(&sfdiskBuf, "start=%d, size=%d, type=7, bootable\n", mbrStartSector, cSectors)
			fmt.Fprintf(&sfdiskBuf, "type=7\n")
			plan.DataPartPath = FormatPartitionDevice(disk.Path, 2)
		} else {
			fmt.Fprintf(&sfdiskBuf, "start=%d, type=7, bootable\n", mbrStartSector)
		}

		plan.Commands = []CommandSpec{
			{Name: "wipefs", Args: []string{"-a", disk.Path}},
			{Name: "sfdisk", Args: []string{"--wipe", "always", disk.Path}, Stdin: sfdiskBuf.String()},
			{Name: "partprobe", Args: []string{disk.Path}},
			{Name: "mkfs.ntfs", Args: []string{"-Q", "-L", "Windows", plan.WindowsPartPath}},
		}
		if plan.DataPartPath != "" {
			plan.Commands = append(plan.Commands, CommandSpec{
				Name: "mkfs.ntfs",
				Args: []string{"-Q", "-L", "Data", plan.DataPartPath},
			})
		}

	case protocol.FirmwareUEFI:
		diskGUID, err := randomUUIDv4()
		if err != nil {
			return nil, fmt.Errorf("generate GPT disk GUID: %w", err)
		}
		espPartGUID, err := randomUUIDv4()
		if err != nil {
			return nil, fmt.Errorf("generate GPT ESP partition GUID: %w", err)
		}
		winPartGUID, err := randomUUIDv4()
		if err != nil {
			return nil, fmt.Errorf("generate GPT Windows partition GUID: %w", err)
		}
		plan.DiskGUID = diskGUID
		plan.ESPPartGUID = espPartGUID
		plan.WindowsPartGUID = winPartGUID
		plan.ESPPartPath = FormatPartitionDevice(disk.Path, 1)
		plan.WindowsPartIndex = 3
		plan.WindowsPartPath = FormatPartitionDevice(disk.Path, 3)

		cSizeSpec := "0"
		if effectiveLayout == protocol.LayoutSplitCD {
			cSizeSpec = fmt.Sprintf("+%dG", effectiveCSizeGB)
			plan.DataPartPath = FormatPartitionDevice(disk.Path, 4)
		}

		sgdiskArgs := []string{
			fmt.Sprintf("--disk-guid=%s", diskGUID),
			"-n", fmt.Sprintf("1:%d:+%dM", gptESPStartSector, gptESPSizeMiB),
			"-t", "1:EF00",
			"-c", "1:EFI System Partition",
			fmt.Sprintf("--partition-guid=1:%s", espPartGUID),
			"-n", fmt.Sprintf("2:%d:+%dM", gptMSRStartSector, gptMSRSizeMiB),
			"-t", "2:0C01",
			"-c", "2:Microsoft Reserved",
			"-n", fmt.Sprintf("3:%d:%s", gptWinStartSector, cSizeSpec),
			"-t", "3:0700",
			"-c", "3:Windows",
			fmt.Sprintf("--partition-guid=3:%s", winPartGUID),
		}
		if plan.DataPartPath != "" {
			sgdiskArgs = append(sgdiskArgs,
				"-n", "4:0:0",
				"-t", "4:0700",
				"-c", "4:Data",
			)
		}
		sgdiskArgs = append(sgdiskArgs, disk.Path)

		plan.Commands = []CommandSpec{
			{Name: "wipefs", Args: []string{"-a", disk.Path}},
			{Name: "sgdisk", Args: []string{"--zap-all", disk.Path}},
			{Name: "sgdisk", Args: sgdiskArgs},
			{Name: "partprobe", Args: []string{disk.Path}},
			{Name: "mkfs.vfat", Args: []string{"-F", "32", "-n", "EFI", plan.ESPPartPath}},
			{Name: "mkfs.ntfs", Args: []string{"-Q", "-L", "Windows", plan.WindowsPartPath}},
		}
		if plan.DataPartPath != "" {
			plan.Commands = append(plan.Commands, CommandSpec{
				Name: "mkfs.ntfs",
				Args: []string{"-Q", "-L", "Data", plan.DataPartPath},
			})
		}
	}

	return plan, nil
}

// ExecutePlan runs every command in a PartitionPlan sequentially through runner
// (defaulting to OSCommandRunner when runner is nil).
func ExecutePlan(ctx context.Context, runner CommandRunner, plan *PartitionPlan, logf func(string, ...interface{})) error {
	if plan == nil {
		return fmt.Errorf("partition plan is nil")
	}
	r := commandRunnerOrDefault(runner)
	log := func(format string, args ...interface{}) {
		if logf != nil {
			logf(format, args...)
		}
	}

	for _, w := range plan.Warnings {
		log("[WARN] %s", w)
	}

	for i, spec := range plan.Commands {
		if err := spec.Validate(); err != nil {
			return fmt.Errorf("step %d/%d invalid command: %w", i+1, len(plan.Commands), err)
		}
		log("[DISK] step %d/%d: %s", i+1, len(plan.Commands), spec.String())
		if _, err := r.Run(ctx, spec); err != nil {
			return err
		}
	}
	return nil
}
