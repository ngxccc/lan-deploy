package deploy

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/protocol"
)

func TestEngineAdaptersBuildCommandAndProgress(t *testing.T) {
	// 1. TeraByteAdapter MBR partition 1 on /dev/sda (no scale down)
	tb, err := GetEngine(protocol.EngineTeraByte)
	if err != nil {
		t.Fatalf("GetEngine(terabyte): %v", err)
	}
	bin, args, err := tb.BuildCommand("/tmp/imagel", RestoreRequest{
		ImagePath:       "/tmp/NVT.TBI",
		TargetDisk:      "/dev/sda",
		TargetPartPath:  "/dev/sda1",
		TargetPartIndex: 1,
		ImagePartID:     "0x1",
		AllowScaleDown:  false,
		Firmware:        protocol.FirmwareLegacy,
	})
	if err != nil {
		t.Fatalf("TeraByte BuildCommand MBR: %v", err)
	}
	if bin != "/tmp/imagel" {
		t.Fatalf("expected binary /tmp/imagel, got %s", bin)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"-r", "-uy", "--f:/tmp/NVT.TBI", "--d:l0@0x1", "--sp:0x1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("MBR imagel args %q missing %q", joined, want)
		}
	}
	if strings.Contains(joined, "--rft") {
		t.Errorf("MBR imagel args %q should not include --rft when AllowScaleDown=false", joined)
	}

	// 2. TeraByteAdapter GPT partition 3 on /dev/nvme0n1 with AllowScaleDown=true
	_, argsGPT, err := tb.BuildCommand("", RestoreRequest{
		ImagePath:       "/tmp/NVT.TBI",
		TargetDisk:      "/dev/nvme0n1",
		TargetPartPath:  "/dev/nvme0n1p3",
		TargetPartIndex: 3,
		ImagePartID:     "0x1",
		AllowScaleDown:  true,
		Firmware:        protocol.FirmwareUEFI,
	})
	if err != nil {
		t.Fatalf("TeraByte BuildCommand GPT NVMe: %v", err)
	}
	joinedGPT := strings.Join(argsGPT, " ")
	for _, want := range []string{"--d:l0@0x3", "--sp:0x1", "--rft"} {
		if !strings.Contains(joinedGPT, want) {
			t.Errorf("GPT NVMe imagel args %q missing %q", joinedGPT, want)
		}
	}

	// Verify /dev/sdb -> l1 mapping
	if id, err := LinuxDiskToTeraByteID("/dev/sdb"); err != nil || id != "l1" {
		t.Errorf("LinuxDiskToTeraByteID(/dev/sdb) = %q, %v; want l1, nil", id, err)
	}
	if id, err := LinuxDiskToTeraByteID("/dev/nvme1n1"); err != nil || id != "l1" {
		t.Errorf("LinuxDiskToTeraByteID(/dev/nvme1n1) = %q, %v; want l1, nil", id, err)
	}

	// Progress parsing for TeraByte imagel
	tbCases := []struct {
		line      string
		wantPct   float64
		wantSpeed float64
		wantOK    bool
	}{
		{"Restoring partition 1: 45% complete (62.5 MB/s)", 45, 62.5, true},
		{"Progress: 45.2%  Rate: 120 MB/sec", 45.2, 120, true},
		{"100% done", 100, 0, true},
		{"Initializing TeraByte Image for Linux...", 0, 0, false},
	}
	for _, tc := range tbCases {
		pct, spd, ok := tb.ParseProgress(tc.line)
		if ok != tc.wantOK || math.Abs(pct-tc.wantPct) > 0.01 || math.Abs(spd-tc.wantSpeed) > 0.01 {
			t.Errorf("TeraByte ParseProgress(%q) = (%.2f, %.2f, %v); want (%.2f, %.2f, %v)",
				tc.line, pct, spd, ok, tc.wantPct, tc.wantSpeed, tc.wantOK)
		}
	}

	// 3. PartcloneAdapter (.img.zst pipeline + uncompressed .partclone)
	pc, err := GetEngine(protocol.EnginePartclone)
	if err != nil {
		t.Fatalf("GetEngine(partclone): %v", err)
	}
	pcBin, pcArgs, err := pc.BuildCommand("", RestoreRequest{
		ImagePath:      "/tmp/win10.img.zst",
		TargetPartPath: "/dev/nvme0n1p3",
	})
	if err != nil {
		t.Fatalf("Partclone BuildCommand zst: %v", err)
	}
	if pcBin != "sh" || len(pcArgs) != 2 || !strings.Contains(pcArgs[1], "zstd -dc") || !strings.Contains(pcArgs[1], "partclone.ntfs -r -s - -o '/dev/nvme0n1p3'") {
		t.Errorf("unexpected Partclone zst command: %s %v", pcBin, pcArgs)
	}
	pct, spd, ok := pc.ParseProgress("Elapsed: 00:01:12, Remaining: 00:01:28, Completed:  45.20%, Rate:   3.60GB/min,")
	if !ok || math.Abs(pct-45.20) > 0.01 || math.Abs(spd-(3.60*1024.0/60.0)) > 0.1 {
		t.Errorf("Partclone ParseProgress = (%.2f, %.2f, %v)", pct, spd, ok)
	}

	// 4. WimlibAdapter
	wl, err := GetEngine(protocol.EngineWimlib)
	if err != nil {
		t.Fatalf("GetEngine(wimlib): %v", err)
	}
	wlBin, wlArgs, err := wl.BuildCommand("", RestoreRequest{
		ImagePath:      "/tmp/install.wim",
		TargetPartPath: "/dev/nvme0n1p3",
		ImagePartID:    "1",
	})
	if err != nil {
		t.Fatalf("Wimlib BuildCommand: %v", err)
	}
	if wlBin != "wimlib-imagex" || strings.Join(wlArgs, " ") != "apply /tmp/install.wim 1 /dev/nvme0n1p3" {
		t.Errorf("unexpected Wimlib command: %s %v", wlBin, wlArgs)
	}
	pct, _, ok = wl.ParseProgress("Extracting file data: 2048 MiB of 4096 MiB (50%) done")
	if !ok || pct != 50 {
		t.Errorf("Wimlib ParseProgress = (%.2f, %v); want (50, true)", pct, ok)
	}

	// 5. Unknown engine rejected
	if _, err := GetEngine("unknown"); err == nil {
		t.Errorf("expected error for unknown engine")
	}
}

func TestPlanPartitionsScenarios(t *testing.T) {
	// FormatPartitionDevice check
	if got := FormatPartitionDevice("/dev/sda", 1); got != "/dev/sda1" {
		t.Errorf("FormatPartitionDevice(/dev/sda, 1) = %q, want /dev/sda1", got)
	}
	if got := FormatPartitionDevice("/dev/nvme0n1", 3); got != "/dev/nvme0n1p3" {
		t.Errorf("FormatPartitionDevice(/dev/nvme0n1, 3) = %q, want /dev/nvme0n1p3", got)
	}

	// SelectInternalDisks filters USB & removable
	filtered := SelectInternalDisks([]protocol.DiskInfo{
		{Path: "/dev/sda", Transport: "sata", Removable: false},
		{Path: "/dev/sdb", Transport: "usb", Removable: false},
		{Path: "/dev/sdc", Transport: "sata", Removable: true},
		{Path: "/dev/nvme0n1", Transport: "nvme", Removable: false},
	})
	if len(filtered) != 2 || filtered[0].Path != "/dev/sda" || filtered[1].Path != "/dev/nvme0n1" {
		t.Fatalf("SelectInternalDisks returned unexpected result: %+v", filtered)
	}

	// 1. 120 GB SSD (~111.7 GiB decimal) -> auto scale-down to Full C: with warning
	ssd120 := protocol.DiskInfo{
		Path:      "/dev/sda",
		Model:     "Kingston 120GB SSD",
		SizeBytes: 120 * 1000 * 1000 * 1000, // ~111.76 GiB
		Transport: "sata",
	}
	plan120, err := PlanPartitions(ssd120, protocol.FirmwareLegacy, protocol.LayoutSplitCD, 100, true)
	if err != nil {
		t.Fatalf("PlanPartitions 120GB SSD failed: %v", err)
	}
	if plan120.EffectiveLayout != protocol.LayoutFullC {
		t.Errorf("120GB SSD expected EffectiveLayout=full_c, got %s", plan120.EffectiveLayout)
	}
	if plan120.DataPartPath != "" {
		t.Errorf("120GB SSD scaled-down should not create D: partition, got %s", plan120.DataPartPath)
	}
	if len(plan120.Warnings) == 0 {
		t.Errorf("120GB SSD scale-down should emit a warning")
	}
	if plan120.WindowsPartStartBytes != 1048576 || plan120.WindowsPartIndex != 1 || plan120.DiskSignature == 0 {
		t.Errorf("unexpected MBR fields: start=%d idx=%d sig=0x%x",
			plan120.WindowsPartStartBytes, plan120.WindowsPartIndex, plan120.DiskSignature)
	}

	// 2. 250 GB HDD Legacy MBR -> Split C+D
	hdd250 := protocol.DiskInfo{
		Path:      "/dev/sda",
		Model:     "WDC WD2500AAKX",
		SizeBytes: 250 * 1000 * 1000 * 1000,
		Transport: "sata",
	}
	plan250, err := PlanPartitions(hdd250, protocol.FirmwareLegacy, protocol.LayoutSplitCD, 100, true)
	if err != nil {
		t.Fatalf("PlanPartitions 250GB HDD failed: %v", err)
	}
	if plan250.EffectiveLayout != protocol.LayoutSplitCD {
		t.Errorf("250GB HDD expected split_cd, got %s", plan250.EffectiveLayout)
	}
	if plan250.WindowsPartPath != "/dev/sda1" || plan250.DataPartPath != "/dev/sda2" {
		t.Errorf("250GB HDD partitions = C:%s D:%s; want /dev/sda1, /dev/sda2",
			plan250.WindowsPartPath, plan250.DataPartPath)
	}
	if plan250.WindowsPartStartBytes != 1048576 {
		t.Errorf("250GB MBR C: start = %d, want 1048576", plan250.WindowsPartStartBytes)
	}

	// 3. 500 GB NVMe UEFI GPT -> ESP(1) + MSR(2) + C:(3) + D:(4)
	nvme500 := protocol.DiskInfo{
		Path:      "/dev/nvme0n1",
		Model:     "Samsung 970 EVO 500GB",
		SizeBytes: 500 * 1000 * 1000 * 1000,
		Transport: "nvme",
	}
	plan500, err := PlanPartitions(nvme500, protocol.FirmwareUEFI, protocol.LayoutSplitCD, 100, true)
	if err != nil {
		t.Fatalf("PlanPartitions 500GB NVMe failed: %v", err)
	}
	if plan500.ESPPartPath != "/dev/nvme0n1p1" ||
		plan500.WindowsPartPath != "/dev/nvme0n1p3" ||
		plan500.DataPartPath != "/dev/nvme0n1p4" ||
		plan500.WindowsPartIndex != 3 {
		t.Errorf("500GB NVMe GPT paths mismatch: ESP=%s C=%s (idx %d) D=%s",
			plan500.ESPPartPath, plan500.WindowsPartPath, plan500.WindowsPartIndex, plan500.DataPartPath)
	}
	if plan500.DiskGUID == "" || plan500.WindowsPartGUID == "" || plan500.DiskGUID == plan500.WindowsPartGUID {
		t.Errorf("invalid GPT GUIDs: disk=%q win=%q", plan500.DiskGUID, plan500.WindowsPartGUID)
	}
	var foundSgdisk, foundVfat bool
	for _, cmd := range plan500.Commands {
		joined := strings.Join(cmd, " ")
		if strings.HasPrefix(joined, "sgdisk --disk-guid=") {
			foundSgdisk = true
			for _, token := range []string{"1:2048:+200M", "1:EF00", "2:411648:+16M", "2:0C01", "3:0700", "4:0700", "--partition-guid=3:" + plan500.WindowsPartGUID} {
				if !strings.Contains(joined, token) {
					t.Errorf("sgdisk command %q missing %q", joined, token)
				}
			}
		}
		if strings.Contains(joined, "mkfs.vfat -F 32") && strings.Contains(joined, "/dev/nvme0n1p1") {
			foundVfat = true
		}
	}
	if !foundSgdisk || !foundVfat {
		t.Errorf("500GB NVMe commands missing sgdisk (%v) or mkfs.vfat (%v)", foundSgdisk, foundVfat)
	}

	// 4. Full C mode on 500 GB NVMe (no D: partition)
	planFullC, err := PlanPartitions(nvme500, protocol.FirmwareUEFI, protocol.LayoutFullC, 100, true)
	if err != nil {
		t.Fatalf("PlanPartitions Full C failed: %v", err)
	}
	if planFullC.DataPartPath != "" || planFullC.EffectiveLayout != protocol.LayoutFullC {
		t.Errorf("Full C mode should not create D:, got layout=%s data=%s", planFullC.EffectiveLayout, planFullC.DataPartPath)
	}

	// 5. Reject 16 GB disk (< 32 GiB)
	smallDisk := protocol.DiskInfo{
		Path:      "/dev/sda",
		SizeBytes: 16 * 1024 * 1024 * 1024,
		Transport: "sata",
	}
	if _, err := PlanPartitions(smallDisk, protocol.FirmwareLegacy, protocol.LayoutFullC, 100, true); err == nil {
		t.Errorf("expected error for 16 GiB disk")
	}

	// 6. Reject removable and USB disks
	usbDisk := protocol.DiskInfo{
		Path:      "/dev/sdb",
		SizeBytes: 256 * 1024 * 1024 * 1024,
		Transport: "usb",
		Removable: false,
	}
	if _, err := PlanPartitions(usbDisk, protocol.FirmwareUEFI, protocol.LayoutFullC, 100, true); err == nil {
		t.Errorf("expected error for USB disk")
	}
	remDisk := protocol.DiskInfo{
		Path:      "/dev/sdc",
		SizeBytes: 256 * 1024 * 1024 * 1024,
		Transport: "sata",
		Removable: true,
	}
	if _, err := PlanPartitions(remDisk, protocol.FirmwareUEFI, protocol.LayoutFullC, 100, true); err == nil {
		t.Errorf("expected error for removable disk")
	}

	// Verify ExecutePlan in dryRun mode logs steps without error
	var logs []string
	if err := ExecutePlan(plan500, true, func(format string, args ...interface{}) {
		logs = append(logs, format)
	}); err != nil {
		t.Fatalf("ExecutePlan dryRun failed: %v", err)
	}
	if len(logs) < len(plan500.Commands) {
		t.Errorf("expected at least %d dry-run log lines, got %d", len(plan500.Commands), len(logs))
	}
}

func TestEncodeWindowsGUID(t *testing.T) {
	// Known Microsoft mixed-endian GUID test vector
	got, err := EncodeWindowsGUID("11223344-5566-7788-99aa-bbccddeeff00")
	if err != nil {
		t.Fatalf("EncodeWindowsGUID error: %v", err)
	}
	want := [16]byte{
		0x44, 0x33, 0x22, 0x11, // Data1 LE
		0x66, 0x55, // Data2 LE
		0x88, 0x77, // Data3 LE
		0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x00, // Data4 BE
	}
	if got != want {
		t.Fatalf("EncodeWindowsGUID mismatch:\ngot:  %x\nwant: %x", got, want)
	}

	// Verify curly-braced and uppercase input
	gotBraced, err := EncodeWindowsGUID("{11223344-5566-7788-99AA-BBCCDDEEFF00}")
	if err != nil || gotBraced != want {
		t.Fatalf("EncodeWindowsGUID with braces failed: %x, %v", gotBraced, err)
	}

	// Invalid UUID rejected
	if _, err := EncodeWindowsGUID("not-a-valid-guid"); err == nil {
		t.Errorf("expected error for invalid UUID")
	}
}

func buildSyntheticREGFHive(body []byte) []byte {
	hive := make([]byte, 4096+len(body))
	copy(hive[0:4], "regf")
	// Populate realistic header fields (sequence numbers, version 1.3, root cell offset)
	binary.LittleEndian.PutUint32(hive[4:8], 1)
	binary.LittleEndian.PutUint32(hive[8:12], 1)
	binary.LittleEndian.PutUint32(hive[20:24], 1)
	binary.LittleEndian.PutUint32(hive[24:28], 3)
	binary.LittleEndian.PutUint32(hive[36:40], 0x20)
	copy(hive[4096:], body)
	if err := UpdateREGFChecksum(hive); err != nil {
		panic(err)
	}
	return hive
}

func TestPatchUEFIBCDAndChecksum(t *testing.T) {
	phDisk, _ := EncodeWindowsGUID(PlaceholderUEFIDiskGUID)
	phPart, _ := EncodeWindowsGUID(PlaceholderUEFIPartGUID)

	// Simulate two BCD device entries (e.g. device & osdevice) inside hive body
	var body bytes.Buffer
	body.WriteString("hbin")
	body.Write(make([]byte, 32))
	// Entry 1: partition GUID + disk GUID
	body.Write(phPart[:])
	body.Write(make([]byte, 16))
	body.Write(phDisk[:])
	body.Write(make([]byte, 64))
	// Entry 2: partition GUID + disk GUID
	body.Write(phPart[:])
	body.Write(make([]byte, 16))
	body.Write(phDisk[:])

	tpl := buildSyntheticREGFHive(body.Bytes())
	if err := VerifyREGFChecksum(tpl); err != nil {
		t.Fatalf("template checksum invalid before patch: %v", err)
	}
	tplCopy := append([]byte(nil), tpl...)

	newDiskGUID := "a1b2c3d4-e5f6-4789-9abc-def012345678"
	newPartGUID := "99887766-5544-4322-8100-fedcba987654"

	patched, err := PatchUEFIBCD(tpl, newDiskGUID, newPartGUID)
	if err != nil {
		t.Fatalf("PatchUEFIBCD failed: %v", err)
	}

	// Ensure original template slice was not mutated
	if !bytes.Equal(tpl, tplCopy) {
		t.Errorf("PatchUEFIBCD mutated original template slice")
	}

	// Verify checksum after patch
	if err := VerifyREGFChecksum(patched); err != nil {
		t.Fatalf("patched UEFI BCD checksum invalid: %v", err)
	}

	// Verify all placeholders were replaced with exact mixed-endian target GUIDs
	wantDisk, _ := EncodeWindowsGUID(newDiskGUID)
	wantPart, _ := EncodeWindowsGUID(newPartGUID)

	if bytes.Contains(patched, phDisk[:]) || bytes.Contains(patched, phPart[:]) {
		t.Errorf("patched UEFI BCD still contains placeholder GUID bytes")
	}
	if c := bytes.Count(patched, wantDisk[:]); c != 2 {
		t.Errorf("expected 2 occurrences of new disk GUID, got %d", c)
	}
	if c := bytes.Count(patched, wantPart[:]); c != 2 {
		t.Errorf("expected 2 occurrences of new partition GUID, got %d", c)
	}

	// Missing placeholder should return clear error
	emptyHive := buildSyntheticREGFHive(make([]byte, 128))
	if _, err := PatchUEFIBCD(emptyHive, newDiskGUID, newPartGUID); err == nil {
		t.Errorf("expected error when UEFI placeholder GUIDs are missing")
	}
}

func TestPatchLegacyBCDAndChecksum(t *testing.T) {
	// Build two realistic 88-byte Windows BCD MBR Partition elements
	buildMBRElement := func(offset uint64, sig uint32) []byte {
		elem := make([]byte, 88)
		binary.LittleEndian.PutUint32(elem[0x10:0x14], 0x00000006) // Partition device type
		binary.LittleEndian.PutUint32(elem[0x18:0x1C], 0x00000048) // DataSize = 72
		binary.LittleEndian.PutUint64(elem[0x20:0x28], offset)     // Partition byte offset
		binary.LittleEndian.PutUint32(elem[0x30:0x34], 0x00000001) // DiskType = MBR (1)
		binary.LittleEndian.PutUint32(elem[0x38:0x3C], sig)        // MBR 4-byte disk signature
		return elem
	}

	var body bytes.Buffer
	body.WriteString("hbin")
	body.Write(make([]byte, 28))
	body.Write(buildMBRElement(PlaceholderMBROffset, PlaceholderMBRSignature))
	body.Write(make([]byte, 48))
	body.Write(buildMBRElement(PlaceholderMBROffset, PlaceholderMBRSignature))

	tpl := buildSyntheticREGFHive(body.Bytes())
	if err := VerifyREGFChecksum(tpl); err != nil {
		t.Fatalf("Legacy template checksum invalid before patch: %v", err)
	}

	newSig := uint32(0xCAFEBABE)
	newOffset := uint64(0x0000000000200000) // 2 MiB

	patched, err := PatchLegacyBCD(tpl, newSig, newOffset)
	if err != nil {
		t.Fatalf("PatchLegacyBCD failed: %v", err)
	}
	if err := VerifyREGFChecksum(patched); err != nil {
		t.Fatalf("patched Legacy BCD checksum invalid: %v", err)
	}

	var oldSigBytes, newSigBytes [4]byte
	binary.LittleEndian.PutUint32(oldSigBytes[:], PlaceholderMBRSignature)
	binary.LittleEndian.PutUint32(newSigBytes[:], newSig)

	var oldOffBytes, newOffBytes [8]byte
	binary.LittleEndian.PutUint64(oldOffBytes[:], PlaceholderMBROffset)
	binary.LittleEndian.PutUint64(newOffBytes[:], newOffset)

	if bytes.Contains(patched[regfHeaderSize:], oldSigBytes[:]) {
		t.Errorf("patched Legacy BCD still contains placeholder MBR signature")
	}
	if bytes.Contains(patched[regfHeaderSize:], oldOffBytes[:]) {
		t.Errorf("patched Legacy BCD still contains placeholder MBR offset")
	}
	if c := bytes.Count(patched[regfHeaderSize:], newSigBytes[:]); c != 2 {
		t.Errorf("expected 2 occurrences of new MBR signature, got %d", c)
	}
	if c := bytes.Count(patched[regfHeaderSize:], newOffBytes[:]); c != 2 {
		t.Errorf("expected 2 occurrences of new MBR offset, got %d", c)
	}

	// Missing placeholder should error
	emptyHive := buildSyntheticREGFHive(make([]byte, 128))
	if _, err := PatchLegacyBCD(emptyHive, newSig, newOffset); err == nil {
		t.Errorf("expected error when Legacy placeholders are missing")
	}
}

func TestREGFChecksumSpecialCases(t *testing.T) {
	// Construct a 512-byte REGF header whose XOR of words 0..126 is 0x00000000 -> must become 0x00000001
	hiveZero := make([]byte, 512)
	copy(hiveZero[0:4], "regf")
	copy(hiveZero[4:8], "regf") // XORs with bytes 0..3 to produce 0x00000000
	if err := UpdateREGFChecksum(hiveZero); err != nil {
		t.Fatalf("UpdateREGFChecksum zero case: %v", err)
	}
	if got := binary.LittleEndian.Uint32(hiveZero[508:512]); got != 0x00000001 {
		t.Errorf("zero XOR checksum = 0x%08X, want 0x00000001", got)
	}

	// Construct header whose XOR of words 0..126 is 0xFFFFFFFF -> must become 0xFFFFFFFE
	hiveAllOnes := make([]byte, 512)
	copy(hiveAllOnes[0:4], "regf")
	copy(hiveAllOnes[4:8], "regf")
	binary.LittleEndian.PutUint32(hiveAllOnes[8:12], 0xFFFFFFFF)
	if err := UpdateREGFChecksum(hiveAllOnes); err != nil {
		t.Fatalf("UpdateREGFChecksum 0xFFFFFFFF case: %v", err)
	}
	if got := binary.LittleEndian.Uint32(hiveAllOnes[508:512]); got != 0xFFFFFFFE {
		t.Errorf("0xFFFFFFFF XOR checksum = 0x%08X, want 0xFFFFFFFE", got)
	}
}

func TestInstallBootloaderUEFIOnTempDir(t *testing.T) {
	tmp := t.TempDir()
	winMount := filepath.Join(tmp, "win")
	espMount := filepath.Join(tmp, "esp")

	efiSrc := filepath.Join(winMount, "Windows", "Boot", "EFI")
	fontsSrc := filepath.Join(winMount, "Windows", "Boot", "Fonts")
	if err := os.MkdirAll(efiSrc, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fontsSrc, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(efiSrc, "bootmgfw.efi"), []byte("FAKE_EFI_BIN"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fontsSrc, "segoe_boot.ttf"), []byte("FAKE_FONT"), 0644); err != nil {
		t.Fatal(err)
	}

	patchedBCD := buildSyntheticREGFHive([]byte("test-bcd"))
	plan := &PartitionPlan{
		Firmware:        protocol.FirmwareUEFI,
		DiskPath:        "/dev/nvme0n1",
		ESPPartPath:     "/dev/nvme0n1p1",
		WindowsPartPath: "/dev/nvme0n1p3",
	}

	if err := InstallBootloader(plan, winMount, espMount, patchedBCD, false, nil); err != nil {
		t.Fatalf("InstallBootloader UEFI failed: %v", err)
	}

	checkFiles := []string{
		filepath.Join(espMount, "EFI", "Microsoft", "Boot", "bootmgfw.efi"),
		filepath.Join(espMount, "EFI", "Boot", "bootx64.efi"),
		filepath.Join(espMount, "EFI", "Microsoft", "Boot", "Fonts", "segoe_boot.ttf"),
		filepath.Join(espMount, "EFI", "Microsoft", "Boot", "BCD"),
	}
	for _, p := range checkFiles {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected installed boot file %s: %v", p, err)
		}
	}
}

func TestHostnameValidationAndRegFile(t *testing.T) {
	validNames := []string{"PC-01", "LAB204-A", "A", "WORKSTATION-123"}
	for _, name := range validNames {
		if err := ValidateHostname(name); err != nil {
			t.Errorf("ValidateHostname(%q) unexpected error: %v", name, err)
		}
	}

	invalidNames := []string{
		"",
		"TOO-LONG-HOSTNAME-16",
		"-LEADING",
		"TRAILING-",
		"BAD NAME",
		"BAD_UNDERSCORE",
		"PC.01",
	}
	for _, name := range invalidNames {
		if err := ValidateHostname(name); err == nil {
			t.Errorf("ValidateHostname(%q) expected error, got nil", name)
		}
	}

	// EncodeUTF16LE check
	gotUTF16 := EncodeUTF16LE("PC-01")
	wantUTF16 := []byte{'P', 0, 'C', 0, '-', 0, '0', 0, '1', 0}
	if !bytes.Equal(gotUTF16, wantUTF16) {
		t.Fatalf("EncodeUTF16LE(\"PC-01\") = %x, want %x", gotUTF16, wantUTF16)
	}

	// GenerateHostnameRegFile check
	reg := GenerateHostnameRegFile("PC-01")
	wantHex := "hex(1):50,00,43,00,2d,00,30,00,31,00,00,00"
	expectedSubstrings := []string{
		"Windows Registry Editor Version 5.00",
		`[ControlSet001\Control\ComputerName\ComputerName]`,
		`[ControlSet001\Control\ComputerName\ActiveComputerName]`,
		`[ControlSet001\Services\Tcpip\Parameters]`,
		`"ComputerName"=` + wantHex,
		`"Hostname"=` + wantHex,
		`"NV Hostname"=` + wantHex,
	}
	for _, sub := range expectedSubstrings {
		if !strings.Contains(reg, sub) {
			t.Errorf("GenerateHostnameRegFile missing %q\nfull output:\n%s", sub, reg)
		}
	}

	// Dry-run PatchOfflineHostname succeeds for valid hostname and rejects invalid
	if err := PatchOfflineHostname("", "PC-01", true); err != nil {
		t.Errorf("PatchOfflineHostname dry-run valid failed: %v", err)
	}
	if err := PatchOfflineHostname("", "INVALID_NAME!", true); err == nil {
		t.Errorf("PatchOfflineHostname dry-run invalid should fail")
	}

	// Dry-run SyncRTC
	if err := SyncRTC(1734300000, true); err != nil {
		t.Errorf("SyncRTC dry-run valid failed: %v", err)
	}
	if err := SyncRTC(0, true); err == nil {
		t.Errorf("SyncRTC invalid timestamp should fail")
	}
}

func TestAssessDiskCapacityMatchesPlanPartitions(t *testing.T) {
	ssd120 := protocol.DiskInfo{
		Path:      "/dev/sda",
		Model:     "Kingston 120GB",
		SizeBytes: 120 * 1000 * 1000 * 1000,
		Transport: "sata",
	}
	wScale := AssessDiskCapacity(ssd120, protocol.FirmwareUEFI, protocol.LayoutSplitCD, 100, true)
	plan, err := PlanPartitions(ssd120, protocol.FirmwareUEFI, protocol.LayoutSplitCD, 100, true)
	if err != nil {
		t.Fatalf("PlanPartitions failed: %v", err)
	}
	if len(wScale) == 0 || len(plan.Warnings) == 0 || wScale[0] != plan.Warnings[0] {
		t.Fatalf("AssessDiskCapacity warning %v drifted from PlanPartitions %v", wScale, plan.Warnings)
	}

	tiny := protocol.DiskInfo{Path: "/dev/sda", SizeBytes: 16 * 1024 * 1024 * 1024, Transport: "sata"}
	wTiny := AssessDiskCapacity(tiny, protocol.FirmwareLegacy, protocol.LayoutSplitCD, 100, true)
	if len(wTiny) == 0 {
		t.Fatalf("expected warning for <32 GiB disk")
	}
}
