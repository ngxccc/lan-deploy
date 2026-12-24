package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func TestPlanDiskPartitionsCustomMBRAndGPT(t *testing.T) {
	const gib = 1024 * 1024 * 1024

	// 1. 4-partition Custom UEFI GPT on 500 GiB NVMe; D=60G, E=200G (largest non-C!), F=remaining (~140G)
	nvme500 := contract.DiskInfo{
		Path:      "/dev/nvme0n1",
		Model:     "WD Blue SN570 500GB",
		SizeBytes: 500 * gib,
		Transport: "nvme",
		MediaType: "ssd",
	}
	planGPT, err := PlanDiskPartitions(PartitionPlanRequest{
		Disk:       nvme500,
		Firmware:   contract.FirmwareUEFI,
		LayoutMode: contract.LayoutCustom,
		CustomPartitions: []contract.PartitionSpec{
			{Label: "Win11", SizeGB: 100},
			{Label: "Apps", SizeGB: 60},
			{Label: "BigData", SizeGB: 200},
			{Label: "Backup", FillRemaining: true},
		},
	})
	if err != nil {
		t.Fatalf("PlanDiskPartitions custom GPT failed: %v", err)
	}
	if len(planGPT.Partitions) != 4 {
		t.Fatalf("expected 4 partitions, got %d", len(planGPT.Partitions))
	}
	if planGPT.WindowsPartPath != "/dev/nvme0n1p3" || planGPT.WindowsPartIndex != 3 {
		t.Fatalf("unexpected Windows partition: %s (idx %d)", planGPT.WindowsPartPath, planGPT.WindowsPartIndex)
	}
	// Largest non-C: partition is E: (200 GiB at /dev/nvme0n1p5), NOT D: (60 GiB) or F: (~139 GiB)
	if planGPT.StagingPartPath != "/dev/nvme0n1p5" {
		t.Fatalf("expected largest non-C staging partition /dev/nvme0n1p5, got %s", planGPT.StagingPartPath)
	}
	// Verify sgdisk and mkfs.ntfs labels
	var sgdiskStr string
	var mkfsCount int
	for _, cmd := range planGPT.Commands {
		if err := cmd.Validate(); err != nil {
			t.Fatalf("invalid command %+v: %v", cmd, err)
		}
		if cmd.Name == "sgdisk" && len(cmd.Args) > 2 {
			sgdiskStr = cmd.String()
		}
		if cmd.Name == "mkfs.ntfs" {
			mkfsCount++
		}
	}
	if mkfsCount != 4 {
		t.Fatalf("expected 4 mkfs.ntfs commands, got %d", mkfsCount)
	}
	for _, tok := range []string{"3:444416:+100G", "4:0:+60G", "5:0:+200G", "6:0:0", "3:Win11", "4:Apps", "5:BigData", "6:Backup"} {
		if !strings.Contains(sgdiskStr, tok) {
			t.Errorf("sgdisk command %q missing %q", sgdiskStr, tok)
		}
	}

	// 2. 3-partition Custom Legacy MBR without FillRemaining (leaving unallocated tail space)
	sata256 := contract.DiskInfo{
		Path:      "/dev/sda",
		Model:     "Crucial MX500",
		SizeBytes: 256 * gib,
		Transport: "sata",
		MediaType: "ssd",
	}
	planMBR, err := PlanDiskPartitions(PartitionPlanRequest{
		Disk:       sata256,
		Firmware:   contract.FirmwareLegacy,
		LayoutMode: contract.LayoutCustom,
		CustomPartitions: []contract.PartitionSpec{
			{Label: "Windows", SizeGB: 100},
			{Label: "Data", SizeGB: 80},
			{Label: "Cache", SizeGB: 40},
		},
	})
	if err != nil {
		t.Fatalf("PlanDiskPartitions custom MBR failed: %v", err)
	}
	if len(planMBR.Partitions) != 3 {
		t.Fatalf("expected 3 partitions, got %d", len(planMBR.Partitions))
	}
	if planMBR.StagingPartPath != "/dev/sda2" {
		t.Fatalf("expected largest non-C staging /dev/sda2 (80G > 40G), got %s", planMBR.StagingPartPath)
	}
	var sfdiskStdin string
	for _, cmd := range planMBR.Commands {
		if cmd.Name == "sfdisk" {
			sfdiskStdin = cmd.Stdin
		}
	}
	lines := strings.Split(strings.TrimSpace(sfdiskStdin), "\n")
	partLines := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "start=") {
			partLines++
		}
	}
	if partLines != 3 {
		t.Fatalf("expected 3 partition lines in sfdisk stdin, got %d:\n%s", partLines, sfdiskStdin)
	}

	// 3. Hard-block when custom partitions exceed usable capacity
	ssd120 := contract.DiskInfo{
		Path:      "/dev/sda",
		SizeBytes: 120 * 1000 * 1000 * 1000, // ~111.7 GiB usable
		Transport: "sata",
	}
	assessOver := AssessDiskPlan(PartitionPlanRequest{
		Disk:       ssd120,
		Firmware:   contract.FirmwareUEFI,
		LayoutMode: contract.LayoutCustom,
		CustomPartitions: []contract.PartitionSpec{
			{Label: "Windows", SizeGB: 80},
			{Label: "Data", SizeGB: 40}, // total 120 GiB > ~111.5 GiB usable
		},
	})
	if assessOver.BlockingError == "" {
		t.Fatal("expected hard blocking error when custom partitions exceed usable disk capacity")
	}
	if _, err := PlanDiskPartitions(PartitionPlanRequest{
		Disk:       ssd120,
		Firmware:   contract.FirmwareUEFI,
		LayoutMode: contract.LayoutCustom,
		CustomPartitions: []contract.PartitionSpec{
			{Label: "Windows", SizeGB: 80},
			{Label: "Data", SizeGB: 40},
		},
	}); err == nil {
		t.Fatal("PlanDiskPartitions must fail on custom capacity overflow")
	}

	// 4. Hard-block when FillRemaining partition has < 1 GiB remaining
	disk100 := contract.DiskInfo{
		Path:      "/dev/sda",
		SizeBytes: 100 * gib, // usable ~99.8 GiB on UEFI
		Transport: "sata",
	}
	assessTightFill := AssessDiskPlan(PartitionPlanRequest{
		Disk:       disk100,
		Firmware:   contract.FirmwareUEFI,
		LayoutMode: contract.LayoutCustom,
		CustomPartitions: []contract.PartitionSpec{
			{Label: "Windows", SizeGB: 99},
			{Label: "Data", FillRemaining: true}, // < 1 GiB left!
		},
	})
	if assessTightFill.BlockingError == "" {
		t.Fatal("expected blocking error when FillRemaining has < 1 GiB left")
	}

	// 5. Removable USB disk blocked by default, permitted with explicit AllowRemovableDisk=true
	usb256 := contract.DiskInfo{
		Path:      "/dev/sdb",
		Model:     "SanDisk Extreme Pro",
		SizeBytes: 256 * gib,
		Transport: "usb",
		Removable: true,
	}
	if _, err := PlanDiskPartitions(PartitionPlanRequest{
		Disk:       usb256,
		Firmware:   contract.FirmwareUEFI,
		LayoutMode: contract.LayoutFullC,
	}); err == nil {
		t.Fatal("USB disk must be blocked when AllowRemovableDisk=false")
	}
	if _, err := PlanDiskPartitions(PartitionPlanRequest{
		Disk:               usb256,
		Firmware:           contract.FirmwareUEFI,
		LayoutMode:         contract.LayoutFullC,
		AllowRemovableDisk: true,
	}); err != nil {
		t.Fatalf("USB disk should be allowed when AllowRemovableDisk=true, got %v", err)
	}
}

func TestHardwareProbeParsersAndSysfs(t *testing.T) {
	// 1. DMI garbage filtering
	for _, junk := range []string{"To be filled by O.E.M.", "Default string", "Not Specified", "00000000", "FFFF", "  "} {
		if got := cleanDMIString(junk); got != "" {
			t.Errorf("cleanDMIString(%q) = %q, want empty", junk, got)
		}
	}
	if got := cleanDMIString("  ASSET-LAB3-05  "); got != "ASSET-LAB3-05" {
		t.Errorf("cleanDMIString valid = %q", got)
	}

	// 2. /proc/cpuinfo parsing
	cpuSample := `processor	: 0
model name	: Intel(R) Core(TM) i5-10400  CPU @ 2.90GHz
physical id	: 0
core id		: 0
cpu cores	: 2

processor	: 1
model name	: Intel(R) Core(TM) i5-10400  CPU @ 2.90GHz
physical id	: 0
core id		: 0
cpu cores	: 2

processor	: 2
model name	: Intel(R) Core(TM) i5-10400  CPU @ 2.90GHz
physical id	: 0
core id		: 1
cpu cores	: 2

processor	: 3
model name	: Intel(R) Core(TM) i5-10400  CPU @ 2.90GHz
physical id	: 0
core id		: 1
cpu cores	: 2
`
	model, cores, threads := parseCPUInfo(cpuSample)
	if model != "Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz" || cores != 2 || threads != 4 {
		t.Fatalf("parseCPUInfo got (%q, %d, %d)", model, cores, threads)
	}

	// 3. blkid -o export parsing
	blkidSample := `DEVNAME=/dev/sda1
LABEL=System Reserved
TYPE=ntfs

DEVNAME=/dev/sda2
LABEL=Windows
TYPE=ntfs
`
	bmap := ParseBlkidExport(blkidSample)
	if bmap["/dev/sda2"].FSType != "ntfs" || bmap["/dev/sda2"].Label != "Windows" {
		t.Fatalf("unexpected blkid parse: %+v", bmap)
	}

	// 4. PCI GPU scanning + ResolveGPUName
	pciDir := t.TempDir()
	// Use filesystem-portable names (no colons) so this test also passes on Windows CI runners.
	gpuDir := filepath.Join(pciDir, "pci-0000-01-00.0")
	nicDir := filepath.Join(pciDir, "pci-0000-02-00.0")
	if err := os.MkdirAll(gpuDir, 0o755); err != nil {
		t.Fatalf("mkdir gpuDir: %v", err)
	}
	if err := os.MkdirAll(nicDir, 0o755); err != nil {
		t.Fatalf("mkdir nicDir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(gpuDir, "class"), []byte("0x030000\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gpuDir, "vendor"), []byte("0x10de\n"), 0o644)
	_ = os.WriteFile(filepath.Join(gpuDir, "device"), []byte("0x1c82\n"), 0o644)
	_ = os.WriteFile(filepath.Join(nicDir, "class"), []byte("0x020000\n"), 0o644)

	gpus := scanPCIGPUs(pciDir)
	if len(gpus) != 1 || gpus[0].Name != "NVIDIA GeForce GTX 1050 Ti" {
		t.Fatalf("unexpected GPUs: %+v", gpus)
	}
	if unknown := ResolveGPUName("10de", "ffff"); !strings.Contains(unknown, "NVIDIA") {
		t.Errorf("expected vendor fallback for unknown NVIDIA PCI ID, got %q", unknown)
	}

	// 5. Block device media type + existing partition scanning
	sysBlock := t.TempDir()
	sdaDir := filepath.Join(sysBlock, "sda")
	_ = os.MkdirAll(filepath.Join(sdaDir, "device"), 0o755)
	_ = os.MkdirAll(filepath.Join(sdaDir, "queue"), 0o755)
	_ = os.MkdirAll(filepath.Join(sdaDir, "sda1"), 0o755)
	_ = os.WriteFile(filepath.Join(sdaDir, "size"), []byte("488397168\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sdaDir, "removable"), []byte("0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sdaDir, "device", "model"), []byte("Samsung SSD 860\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sdaDir, "device", "serial"), []byte("S3Z1NB0K123456\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sdaDir, "queue", "rotational"), []byte("0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sdaDir, "sda1", "partition"), []byte("1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sdaDir, "sda1", "size"), []byte("209715200\n"), 0o644)

	disks := scanBlockDevicesWithBlkid(sysBlock, "/dev", map[string]BlkidEntry{
		"/dev/sda1": {FSType: "ntfs", Label: "Windows"},
	})
	if len(disks) != 1 {
		t.Fatalf("expected 1 disk, got %d", len(disks))
	}
	d := disks[0]
	if d.MediaType != "ssd" || d.Serial != "S3Z1NB0K123456" || len(d.Partitions) != 1 || d.Partitions[0].Label != "Windows" {
		t.Fatalf("unexpected scanned disk: %+v", d)
	}
}
