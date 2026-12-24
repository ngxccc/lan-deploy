package deploy

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"lan-deploy/internal/contract"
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

// PartitionPlanRequest contains all inputs needed to assess capacity and generate a deterministic disk plan.
type PartitionPlanRequest struct {
	Disk               contract.DiskInfo
	Firmware           contract.FirmwareMode
	LayoutMode         contract.PartitionLayoutMode
	CSizeGB            int
	CustomPartitions   []contract.PartitionSpec
	AllowScaleDown     bool
	AllowRemovableDisk bool
	ImageSizeBytes     int64
}

// ResolvedPartition describes one concrete NTFS partition in the computed plan.
type ResolvedPartition struct {
	Letter        string // C, D, E, F
	Label         string // NTFS volume label
	PartIndex     int    // 1..4 on MBR; 3..6 on UEFI GPT
	PartPath      string // e.g. /dev/sda1 or /dev/nvme0n1p3
	SizeBytes     uint64 // allocated bytes
	SizeGB        int    // whole GiB allocated
	FillRemaining bool
}

// DiskAssessment captures usable capacity, resolved partitions, non-blocking warnings, and any blocking error.
type DiskAssessment struct {
	UsableBytes      uint64
	UsableGiB        float64
	EffectiveLayout  contract.PartitionLayoutMode
	EffectiveCSizeGB int
	StartBytes       uint64
	Partitions       []ResolvedPartition
	Warnings         []string
	BlockingError    string
}

// PartitionPlan defines the deterministic partition layout, disk identifiers, and
// exact shell-free commands to initialize a clean disk before restoring Windows.
type PartitionPlan struct {
	Firmware              contract.FirmwareMode
	DiskPath              string
	DiskSignature         uint32 // 4-byte MBR signature (Legacy)
	DiskGUID              string // RFC 4122 UUID (UEFI GPT)
	ESPPartGUID           string // RFC 4122 UUID for EFI System Partition (UEFI GPT)
	WindowsPartGUID       string // RFC 4122 UUID for Windows C: partition (UEFI GPT)
	ESPPartPath           string
	WindowsPartPath       string
	StagingPartPath       string // largest non-C: NTFS partition for low-RAM image staging
	WindowsPartIndex      int
	WindowsPartStartBytes uint64
	EffectiveLayout       contract.PartitionLayoutMode
	EffectiveCSizeGB      int
	Partitions            []ResolvedPartition
	Warnings              []string
	Commands              []CommandSpec
}

// ProbeHardware gathers DMI hardware info, CPU/GPU/NIC specs, firmware/Secure Boot status,
// memory, network identity, all block devices with existing partitions, and existing Windows ComputerName.
func ProbeHardware(serverIP string) contract.ClientRegistration {
	cpuModel, cpuCores, cpuThreads := readCPUInfo("/proc/cpuinfo")
	blkidMap := probeBlkid(context.Background())
	disks := scanBlockDevicesWithBlkid("/sys/block", "/dev", blkidMap)
	ipAddr, macAddr, ifaceName := detectNetworkIdentity(serverIP)

	reg := contract.ClientRegistration{
		MAC:              macAddr,
		IP:               ipAddr,
		Model:            readCleanDMI("product_name"),
		Vendor:           readCleanDMI("sys_vendor"),
		Serial:           readCleanDMI("product_serial"),
		AssetTag:         readCleanDMI("chassis_asset_tag"),
		BoardVendor:      readCleanDMI("board_vendor"),
		BoardName:        readCleanDMI("board_name"),
		BIOSVersion:      readCleanDMI("bios_version"),
		CPUModel:         cpuModel,
		CPUCores:         cpuCores,
		CPUThreads:       cpuThreads,
		CPUHasAVX:        readCPUHasAVX("/proc/cpuinfo"),
		GPUs:             scanPCIGPUs("/sys/bus/pci/devices"),
		NIC:              detectNICInfo("/sys/class/net", ifaceName),
		RAMBytes:         readMemTotalBytes("/proc/meminfo"),
		Firmware:         detectFirmware("/sys/firmware/efi"),
		SecureBoot:       detectSecureBoot("/sys/firmware/efi/efivars"),
		CIFSSupported:    detectKernelFilesystem("/proc/filesystems", "cifs"),
		Arch:             runtime.GOARCH,
		Disks:            disks,
		ExistingHostname: probeExistingWindowsHostname(context.Background(), disks),
	}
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

func detectFirmware(efiPath string) contract.FirmwareMode {
	if fi, err := os.Stat(efiPath); err == nil && fi.IsDir() {
		return contract.FirmwareUEFI
	}
	return contract.FirmwareLegacy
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

func detectNetworkIdentity(serverIP string) (ipAddr string, macAddr string, ifaceName string) {
	var preferredIP string
	if strings.TrimSpace(serverIP) != "" {
		host := strings.TrimSpace(serverIP)
		if !strings.Contains(host, ":") {
			host = net.JoinHostPort(host, "80")
		}
		dialCtx, dialCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer dialCancel()
		if conn, err := (&net.Dialer{}).DialContext(dialCtx, "udp", host); err == nil {
			if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil {
				preferredIP = ua.IP.String()
			}
			_ = conn.Close()
		}
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return preferredIP, "", ""
	}

	var fallbackIP, fallbackMAC, fallbackIface string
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
				return ipStr, mac, iface.Name
			}
			if fallbackIP == "" {
				fallbackIP = ipStr
				fallbackMAC = mac
				fallbackIface = iface.Name
			}
		}
	}

	if preferredIP != "" {
		return preferredIP, fallbackMAC, fallbackIface
	}
	return fallbackIP, fallbackMAC, fallbackIface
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

func scanBlockDevicesWithBlkid(sysBlockDir, devDir string, blkidMap map[string]BlkidEntry) []contract.DiskInfo {
	entries, err := os.ReadDir(sysBlockDir)
	if err != nil {
		return nil
	}

	var disks []contract.DiskInfo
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
		devFSPath := filepath.Join(devDir, name)
		devPath := filepath.ToSlash(devFSPath)
		partTable := detectPartitionTable(devFSPath)

		disks = append(disks, contract.DiskInfo{
			Path:       devPath,
			Model:      model,
			Serial:     readDiskSerial(blockDir),
			SizeBytes:  sectors * sectorSizeBytes,
			Transport:  transport,
			MediaType:  detectDiskMediaType(blockDir, transport),
			Removable:  removable,
			PartTable:  partTable,
			Partitions: scanDiskPartitions(name, blockDir, devDir, blkidMap),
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
	defer func() { _ = f.Close() }()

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

// IsRemovableDisk reports whether a disk is flagged removable or connected over USB.
func IsRemovableDisk(d contract.DiskInfo) bool {
	return d.Removable || strings.EqualFold(strings.TrimSpace(d.Transport), "usb")
}

// SelectInternalDisks filters out removable media and USB storage devices.
func SelectInternalDisks(disks []contract.DiskInfo) []contract.DiskInfo {
	out := make([]contract.DiskInfo, 0, len(disks))
	for _, d := range disks {
		if IsRemovableDisk(d) {
			continue
		}
		out = append(out, d)
	}
	return out
}

// FormatPartitionDevice returns the Linux partition block device path for a disk and 1-based partition number.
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

// UsableDiskBytes returns the Windows partition start offset and exact usable NTFS capacity
// after subtracting firmware partition table / EFI / MSR / trailing alignment overhead.
func UsableDiskBytes(diskSizeBytes uint64, fw contract.FirmwareMode) (startBytes uint64, usableBytes uint64) {
	if fw == contract.FirmwareUEFI {
		startBytes = gptWinStartSector * sectorSizeBytes // 217 MiB
	} else {
		startBytes = mbrStartSector * sectorSizeBytes // 1 MiB
	}
	overhead := startBytes + trailingAlignBytes
	if diskSizeBytes <= overhead {
		return startBytes, 0
	}
	return startBytes, diskSizeBytes - overhead
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func partIndexBase(fw contract.FirmwareMode) int {
	if fw == contract.FirmwareUEFI {
		return 3
	}
	return 1
}

// AssessDiskPlan evaluates usable capacity, partition layout validity, and removable-disk safety
// using the exact same rules across Web UI, Server approval, and Agent execution.
func AssessDiskPlan(req PartitionPlanRequest) DiskAssessment {
	fw := req.Firmware
	if fw != contract.FirmwareUEFI {
		fw = contract.FirmwareLegacy
	}
	startBytes, usableBytes := UsableDiskBytes(req.Disk.SizeBytes, fw)
	usableGiB := round1(float64(usableBytes) / float64(gibBytes))

	out := DiskAssessment{
		UsableBytes:     usableBytes,
		UsableGiB:       usableGiB,
		EffectiveLayout: req.LayoutMode,
		StartBytes:      startBytes,
	}

	if strings.TrimSpace(req.Disk.Path) == "" {
		out.BlockingError = "chưa chọn ổ đĩa đích"
		return out
	}
	if IsRemovableDisk(req.Disk) && !req.AllowRemovableDisk {
		out.BlockingError = fmt.Sprintf("ổ đĩa %s là thiết bị USB/di động — cần tích xác nhận cho phép ghi đè ổ USB trước khi duyệt", req.Disk.Path)
		return out
	}

	minRequired := MinRequiredDiskBytes(req.ImageSizeBytes)
	if req.Disk.SizeBytes < minRequired {
		out.BlockingError = fmt.Sprintf("ổ đĩa %s quá nhỏ (%.1f GiB); dung lượng tối thiểu cần %.0f GiB",
			req.Disk.Path, float64(req.Disk.SizeBytes)/float64(gibBytes), float64(minRequired)/float64(gibBytes))
		return out
	}

	layout := req.LayoutMode
	if layout == "" {
		layout = contract.LayoutSplitCD
	}
	out.EffectiveLayout = layout

	switch layout {
	case contract.LayoutCustom:
		parts := contract.NormalizeCustomPartitions(req.CustomPartitions)
		if err := contract.ValidateCustomPartitions(parts); err != nil {
			out.BlockingError = err.Error()
			return out
		}

		var fixedGiB int
		hasFill := false
		for _, p := range parts {
			if p.FillRemaining {
				hasFill = true
			} else {
				fixedGiB += p.SizeGB
			}
		}
		fixedBytes := uint64(fixedGiB) * gibBytes

		if hasFill {
			minNeeded := fixedBytes + gibBytes
			if usableBytes < minNeeded {
				shortfallGiB := float64(minNeeded-usableBytes) / float64(gibBytes)
				out.BlockingError = fmt.Sprintf(
					"tổng phân vùng tùy chỉnh cần tối thiểu %d GiB (bao gồm tối thiểu 1 GiB cho phần còn lại) nhưng ổ %s chỉ có %.1f GiB khả dụng (thiếu %.1f GiB)",
					fixedGiB+1, req.Disk.Path, float64(usableBytes)/float64(gibBytes), shortfallGiB,
				)
				return out
			}
		} else if usableBytes < fixedBytes {
			shortfallGiB := float64(fixedBytes-usableBytes) / float64(gibBytes)
			out.BlockingError = fmt.Sprintf(
				"tổng phân vùng tùy chỉnh (%d GiB) vượt quá dung lượng khả dụng của ổ %s (%.1f GiB, thiếu %.1f GiB)",
				fixedGiB, req.Disk.Path, float64(usableBytes)/float64(gibBytes), shortfallGiB,
			)
			return out
		}

		baseIdx := partIndexBase(fw)
		resolved := make([]ResolvedPartition, len(parts))
		for i, p := range parts {
			partIdx := baseIdx + i
			var szBytes uint64
			var szGB int
			if p.FillRemaining {
				szBytes = usableBytes - fixedBytes
				szGB = int(szBytes / gibBytes)
			} else {
				szBytes = uint64(p.SizeGB) * gibBytes
				szGB = p.SizeGB
			}
			resolved[i] = ResolvedPartition{
				Letter:        contract.PartitionLetter(i),
				Label:         p.Label,
				PartIndex:     partIdx,
				PartPath:      FormatPartitionDevice(req.Disk.Path, partIdx),
				SizeBytes:     szBytes,
				SizeGB:        szGB,
				FillRemaining: p.FillRemaining,
			}
		}
		if req.ImageSizeBytes > 0 {
			cBytes := resolved[0].SizeBytes
			if cBytes < uint64(req.ImageSizeBytes) {
				out.BlockingError = fmt.Sprintf(
					"phân vùng C: (%d GiB) nhỏ hơn dung lượng tệp ảnh (%.1f GiB)",
					resolved[0].SizeGB, float64(req.ImageSizeBytes)/float64(gibBytes),
				)
				return out
			}
			if cBytes < minRequired {
				out.Warnings = append(out.Warnings, fmt.Sprintf(
					"phân vùng C: (%d GiB) khá sát so với dung lượng ước tính giải nén của ảnh (khuyến nghị >= %.0f GiB)",
					resolved[0].SizeGB, float64(minRequired)/float64(gibBytes),
				))
			}
		}
		out.EffectiveCSizeGB = resolved[0].SizeGB
		out.Partitions = resolved
		return out

	case contract.LayoutSplitCD, contract.LayoutFullC:
		cSizeGB := req.CSizeGB
		if cSizeGB <= 0 {
			cSizeGB = 100
		}
		requestedCBytes := uint64(cSizeGB) * gibBytes
		effectiveLayout := layout
		effectiveCSizeGB := cSizeGB

		canScaleDown := req.AllowScaleDown && (req.Disk.SizeBytes >= minScaleDownDiskBytes || (req.ImageSizeBytes > 0 && req.Disk.SizeBytes >= minRequired))
		isDefaultSplit := layout == contract.LayoutSplitCD && cSizeGB == 100 && req.ImageSizeBytes > 0

		if usableBytes < requestedCBytes {
			if canScaleDown {
				effectiveLayout = contract.LayoutFullC
				effectiveCSizeGB = int(usableBytes / gibBytes)
				if !isDefaultSplit {
					out.Warnings = append(out.Warnings, fmt.Sprintf(
						"ổ %s khả dụng (%.1f GiB) nhỏ hơn ổ C: yêu cầu (%d GiB); tự động chuyển sang Full C: (%d GiB)",
						req.Disk.Path, float64(usableBytes)/float64(gibBytes), cSizeGB, effectiveCSizeGB,
					))
				}
			} else {
				shortfallGiB := float64(requestedCBytes-usableBytes) / float64(gibBytes)
				out.BlockingError = fmt.Sprintf(
					"ổ %s chỉ có %.1f GiB khả dụng, nhỏ hơn ổ C: yêu cầu (%d GiB, thiếu %.1f GiB) và đang tắt tự động thu gọn",
					req.Disk.Path, float64(usableBytes)/float64(gibBytes), cSizeGB, shortfallGiB,
				)
				return out
			}
		} else if layout == contract.LayoutSplitCD {
			remaining := usableBytes - requestedCBytes
			notEnoughForD := remaining < minDataPartBytes || (cSizeGB == 100 && req.Disk.SizeBytes <= 120*1000*1000*1000+gibBytes && remaining < 15*gibBytes)
			if notEnoughForD {
				if canScaleDown {
					effectiveLayout = contract.LayoutFullC
					effectiveCSizeGB = int(usableBytes / gibBytes)
					out.Warnings = append(out.Warnings, fmt.Sprintf(
						"ổ %s (%.1f GiB) không đủ dung lượng tách ổ D: sau khi dành %d GiB cho C: (còn %.1f GiB); tự động chuyển sang Full C:",
						req.Disk.Path, float64(req.Disk.SizeBytes)/float64(gibBytes), cSizeGB, float64(remaining)/float64(gibBytes),
					))
				} else if remaining < minDataPartBytes {
					out.BlockingError = fmt.Sprintf(
						"ổ %s chỉ còn %.1f GiB cho ổ D: (tối thiểu cần 10 GiB); hãy bật tự động thu gọn, giảm ổ C:, hoặc chọn Full C:",
						req.Disk.Path, float64(remaining)/float64(gibBytes),
					)
					return out
				} else {
					out.Warnings = append(out.Warnings, fmt.Sprintf(
						"ổ %s (%.1f GiB) chỉ còn %.1f GiB cho ổ D: sau khi dành %d GiB cho C:; khuyến nghị bật tự động thu gọn cho SSD 120 GB",
						req.Disk.Path, float64(req.Disk.SizeBytes)/float64(gibBytes), float64(remaining)/float64(gibBytes), cSizeGB,
					))
				}
			}
		} else {
			effectiveCSizeGB = int(usableBytes / gibBytes)
		}

		baseIdx := partIndexBase(fw)
		out.EffectiveLayout = effectiveLayout
		out.EffectiveCSizeGB = effectiveCSizeGB
		if effectiveLayout == contract.LayoutFullC {
			out.Partitions = []ResolvedPartition{
				{
					Letter:        "C",
					Label:         "Windows",
					PartIndex:     baseIdx,
					PartPath:      FormatPartitionDevice(req.Disk.Path, baseIdx),
					SizeBytes:     usableBytes,
					SizeGB:        effectiveCSizeGB,
					FillRemaining: true,
				},
			}
		} else {
			cBytes := uint64(effectiveCSizeGB) * gibBytes
			dBytes := usableBytes - cBytes
			out.Partitions = []ResolvedPartition{
				{
					Letter:    "C",
					Label:     "Windows",
					PartIndex: baseIdx,
					PartPath:  FormatPartitionDevice(req.Disk.Path, baseIdx),
					SizeBytes: cBytes,
					SizeGB:    effectiveCSizeGB,
				},
				{
					Letter:        "D",
					Label:         "Data",
					PartIndex:     baseIdx + 1,
					PartPath:      FormatPartitionDevice(req.Disk.Path, baseIdx+1),
					SizeBytes:     dBytes,
					SizeGB:        int(dBytes / gibBytes),
					FillRemaining: true,
				},
			}
		}
		return out

	default:
		out.BlockingError = fmt.Sprintf("chế độ chia ổ đĩa không hỗ trợ: %q", layout)
		return out
	}
}

// PlanDiskPartitions computes a safe, deterministic MBR or GPT partition plan (1..4 NTFS partitions)
// and exact shell-free partitioning/formatting commands for the target disk.
func PlanDiskPartitions(req PartitionPlanRequest) (*PartitionPlan, error) {
	if req.Firmware != contract.FirmwareLegacy && req.Firmware != contract.FirmwareUEFI {
		return nil, fmt.Errorf("unsupported firmware mode: %q", req.Firmware)
	}
	if req.LayoutMode != contract.LayoutSplitCD && req.LayoutMode != contract.LayoutFullC && req.LayoutMode != contract.LayoutCustom {
		return nil, fmt.Errorf("unsupported partition layout mode: %q", req.LayoutMode)
	}

	assess := AssessDiskPlan(req)
	if assess.BlockingError != "" {
		return nil, fmt.Errorf("%s", assess.BlockingError)
	}
	if len(assess.Partitions) == 0 {
		return nil, fmt.Errorf("partition plan produced no partitions")
	}

	// Pick the largest non-C: NTFS partition as staging target for low-RAM hosts without SMB.
	stagingPath := ""
	var maxStagingBytes uint64
	for _, p := range assess.Partitions[1:] {
		if p.SizeBytes > maxStagingBytes {
			maxStagingBytes = p.SizeBytes
			stagingPath = p.PartPath
		}
	}

	plan := &PartitionPlan{
		Firmware:              req.Firmware,
		DiskPath:              req.Disk.Path,
		WindowsPartIndex:      assess.Partitions[0].PartIndex,
		WindowsPartPath:       assess.Partitions[0].PartPath,
		StagingPartPath:       stagingPath,
		WindowsPartStartBytes: assess.StartBytes,
		EffectiveLayout:       assess.EffectiveLayout,
		EffectiveCSizeGB:      assess.EffectiveCSizeGB,
		Partitions:            assess.Partitions,
		Warnings:              assess.Warnings,
	}

	switch req.Firmware {
	case contract.FirmwareLegacy:
		sig, err := randomNonZeroUint32()
		if err != nil {
			return nil, fmt.Errorf("generate MBR disk signature: %w", err)
		}
		plan.DiskSignature = sig

		var sfdiskBuf strings.Builder
		fmt.Fprintf(&sfdiskBuf, "label: dos\nlabel-id: 0x%08x\nunit: sectors\n\n", sig)

		curStart := mbrStartSector
		for i, p := range assess.Partitions {
			bootFlag := ""
			if i == 0 {
				bootFlag = ", bootable"
			}
			if p.FillRemaining {
				fmt.Fprintf(&sfdiskBuf, "start=%d, type=7%s\n", curStart, bootFlag)
			} else {
				partSectors := p.SizeBytes / sectorSizeBytes
				fmt.Fprintf(&sfdiskBuf, "start=%d, size=%d, type=7%s\n", curStart, partSectors, bootFlag)
				curStart += partSectors
			}
		}

		plan.Commands = []CommandSpec{
			{Name: "wipefs", Args: []string{"-a", req.Disk.Path}},
			{Name: "sfdisk", Args: []string{"--wipe", "always", req.Disk.Path}, Stdin: sfdiskBuf.String()},
			{Name: "partprobe", Args: []string{req.Disk.Path}},
		}
		for _, p := range assess.Partitions {
			plan.Commands = append(plan.Commands, CommandSpec{
				Name: "mkfs.ntfs",
				Args: []string{"-Q", "-L", p.Label, p.PartPath},
			})
		}

	case contract.FirmwareUEFI:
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
		plan.ESPPartPath = FormatPartitionDevice(req.Disk.Path, 1)

		sgdiskArgs := []string{
			fmt.Sprintf("--disk-guid=%s", diskGUID),
			"-n", fmt.Sprintf("1:%d:+%dM", gptESPStartSector, gptESPSizeMiB),
			"-t", "1:EF00",
			"-c", "1:EFI System Partition",
			fmt.Sprintf("--partition-guid=1:%s", espPartGUID),
			"-n", fmt.Sprintf("2:%d:+%dM", gptMSRStartSector, gptMSRSizeMiB),
			"-t", "2:0C01",
			"-c", "2:Microsoft Reserved",
		}

		for i, p := range assess.Partitions {
			startSpec := "0"
			if i == 0 {
				startSpec = fmt.Sprintf("%d", gptWinStartSector)
			}
			sizeSpec := "0"
			if !p.FillRemaining {
				sizeSpec = fmt.Sprintf("+%dG", p.SizeGB)
			}
			sgdiskArgs = append(sgdiskArgs,
				"-n", fmt.Sprintf("%d:%s:%s", p.PartIndex, startSpec, sizeSpec),
				"-t", fmt.Sprintf("%d:0700", p.PartIndex),
				"-c", fmt.Sprintf("%d:%s", p.PartIndex, p.Label),
			)
			if i == 0 {
				sgdiskArgs = append(sgdiskArgs, fmt.Sprintf("--partition-guid=%d:%s", p.PartIndex, winPartGUID))
			}
		}
		sgdiskArgs = append(sgdiskArgs, req.Disk.Path)

		plan.Commands = []CommandSpec{
			{Name: "wipefs", Args: []string{"-a", req.Disk.Path}},
			{Name: "sgdisk", Args: []string{"--zap-all", req.Disk.Path}},
			{Name: "sgdisk", Args: sgdiskArgs},
			{Name: "partprobe", Args: []string{req.Disk.Path}},
			{Name: "mkfs.vfat", Args: []string{"-F", "32", "-n", "EFI", plan.ESPPartPath}},
		}
		for _, p := range assess.Partitions {
			plan.Commands = append(plan.Commands, CommandSpec{
				Name: "mkfs.ntfs",
				Args: []string{"-Q", "-L", p.Label, p.PartPath},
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

// ParseSgdiskMultiGUIDs extracts the GPT Disk identifier and all Partition unique GUIDs
// in emission order from `sgdisk -p -i <p1> [-i <p2> ...] <disk>` output (lowercased RFC 4122 strings).
func ParseSgdiskMultiGUIDs(output string) (diskGUID string, partGUIDs []string) {
	isUUID := func(s string) bool {
		return len(s) == 36 && strings.Count(s, "-") == 4
	}
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Disk identifier (GUID):") {
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "Disk identifier (GUID):")))
			if isUUID(v) {
				diskGUID = v
			}
		} else if strings.HasPrefix(trimmed, "Partition unique GUID:") {
			v := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "Partition unique GUID:")))
			if isUUID(v) {
				partGUIDs = append(partGUIDs, v)
			}
		}
	}
	return diskGUID, partGUIDs
}

// ParseSgdiskGUIDs extracts the GPT Disk identifier and Partition unique GUID
// from `sgdisk -p -i <part> <disk>` output (lowercased RFC 4122 strings).
func ParseSgdiskGUIDs(output string) (diskGUID, partGUID string) {
	diskGUID, parts := ParseSgdiskMultiGUIDs(output)
	if len(parts) > 0 {
		partGUID = parts[len(parts)-1]
	}
	return diskGUID, partGUID
}
