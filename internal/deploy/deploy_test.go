package deploy

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func TestEngineAdaptersBuildCommandAndProgress(t *testing.T) {
	// 1. TeraByteAdapter MBR partition 1 on /dev/sda (no scale down)
	tb, err := GetEngine(contract.EngineTeraByte)
	if err != nil {
		t.Fatalf("GetEngine(terabyte): %v", err)
	}
	specMBR, err := tb.BuildCommand("/tmp/imagel", RestoreRequest{
		ImagePath:       "/tmp/NVT.TBI",
		TargetDisk:      "/dev/sda",
		TargetPartPath:  "/dev/sda1",
		TargetPartIndex: 1,
		ImagePartID:     "0x1",
		AllowScaleDown:  false,
		Firmware:        contract.FirmwareLegacy,
	})
	if err != nil {
		t.Fatalf("TeraByte BuildCommand MBR: %v", err)
	}
	if specMBR.Name != "/tmp/imagel" || specMBR.PipeFrom != nil {
		t.Fatalf("expected direct /tmp/imagel spec, got %+v", specMBR)
	}
	joined := strings.Join(specMBR.Args, " ")
	for _, want := range []string{"-r", "--con", "--uy", "-o", "--rb:0", "--f:/tmp/NVT.TBI", "--d:/dev/sda@0x1", "--sp:0x1", "-x"} {
		if !strings.Contains(joined, want) {
			t.Errorf("MBR imagel args %q missing %q", joined, want)
		}
	}
	for _, bad := range []string{"--rft", "--cd"} {
		if strings.Contains(" "+joined, bad) {
			t.Errorf("MBR imagel args %q must not include %q when AllowScaleDown=false", joined, bad)
		}
	}

	// 2. TeraByteAdapter GPT partition 3 on /dev/nvme0n1 with AllowScaleDown=true
	specGPT, err := tb.BuildCommand("", RestoreRequest{
		ImagePath:       "/tmp/NVT.TBI",
		TargetDisk:      "/dev/nvme0n1",
		TargetPartPath:  "/dev/nvme0n1p3",
		TargetPartIndex: 3,
		ImagePartID:     "0x1",
		AllowScaleDown:  true,
		Firmware:        contract.FirmwareUEFI,
	})
	if err != nil {
		t.Fatalf("TeraByte BuildCommand GPT NVMe: %v", err)
	}
	joinedGPT := strings.Join(specGPT.Args, " ")
	for _, want := range []string{"--con", "--d:/dev/nvme0n1@0x3", "--sp:0x1", "--cd", "-x"} {
		if !strings.Contains(joinedGPT, want) {
			t.Errorf("GPT NVMe imagel args %q missing %q", joinedGPT, want)
		}
	}
	if strings.Contains(joinedGPT, "--rft") {
		t.Errorf("GPT imagel args %q must never include --rft (would overwrite the agent-made partition table)", joinedGPT)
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
		{" 45%", 45, 0, true},
		{"100%", 100, 0, true},
		{"100% done", 100, 0, true},
		{"Initializing TeraByte Image for Linux...", 0, 0, false},
	}
	for _, tc := range tbCases {
		pct, spd, ok := ParseProgress(tc.line)
		if ok != tc.wantOK || math.Abs(pct-tc.wantPct) > 0.01 || math.Abs(spd-tc.wantSpeed) > 0.01 {
			t.Errorf("TeraByte ParseProgress(%q) = (%.2f, %.2f, %v); want (%.2f, %.2f, %v)",
				tc.line, pct, spd, ok, tc.wantPct, tc.wantSpeed, tc.wantOK)
		}
	}

	// 3. PartcloneAdapter (.img.zst shell-free pipeline + uncompressed .partclone)
	pc, err := GetEngine(contract.EnginePartclone)
	if err != nil {
		t.Fatalf("GetEngine(partclone): %v", err)
	}
	pcSpec, err := pc.BuildCommand("", RestoreRequest{
		ImagePath:      "/tmp/win10.img.zst",
		TargetPartPath: "/dev/nvme0n1p3",
	})
	if err != nil {
		t.Fatalf("Partclone BuildCommand zst: %v", err)
	}
	if pcSpec.Name != "partclone.ntfs" || pcSpec.PipeFrom == nil || pcSpec.PipeFrom.Name != "zstd" {
		t.Fatalf("expected zstd | partclone.ntfs pipeline without sh, got %+v", pcSpec)
	}
	if strings.Join(pcSpec.PipeFrom.Args, " ") != "-dc /tmp/win10.img.zst" {
		t.Errorf("unexpected zstd args: %v", pcSpec.PipeFrom.Args)
	}
	if strings.Join(pcSpec.Args, " ") != "-r -s - -o /dev/nvme0n1p3" {
		t.Errorf("unexpected partclone args: %v", pcSpec.Args)
	}
	pcRawSpec, err := pc.BuildCommand("", RestoreRequest{
		ImagePath:      "/tmp/win10.partclone",
		TargetPartPath: "/dev/sda1",
	})
	if err != nil {
		t.Fatalf("Partclone BuildCommand raw: %v", err)
	}
	if pcRawSpec.PipeFrom != nil || strings.Join(pcRawSpec.Args, " ") != "-r -s /tmp/win10.partclone -o /dev/sda1" {
		t.Errorf("unexpected raw partclone spec: %+v", pcRawSpec)
	}
	pct, spd, ok := ParseProgress("Elapsed: 00:01:12, Remaining: 00:01:28, Completed:  45.20%, Rate:   3.60GB/min,")
	if !ok || math.Abs(pct-45.20) > 0.01 || math.Abs(spd-(3.60*1024.0/60.0)) > 0.1 {
		t.Errorf("Partclone ParseProgress = (%.2f, %.2f, %v)", pct, spd, ok)
	}

	// 4. WimlibAdapter
	wl, err := GetEngine(contract.EngineWimlib)
	if err != nil {
		t.Fatalf("GetEngine(wimlib): %v", err)
	}
	wlSpec, err := wl.BuildCommand("", RestoreRequest{
		ImagePath:      "/tmp/install.wim",
		TargetPartPath: "/dev/nvme0n1p3",
		ImagePartID:    "1",
	})
	if err != nil {
		t.Fatalf("Wimlib BuildCommand: %v", err)
	}
	if wlSpec.Name != "wimlib-imagex" || wlSpec.PipeFrom != nil || strings.Join(wlSpec.Args, " ") != "apply /tmp/install.wim 1 /dev/nvme0n1p3" {
		t.Errorf("unexpected Wimlib spec: %+v", wlSpec)
	}
	pct, _, ok = ParseProgress("Extracting file data: 2048 MiB of 4096 MiB (50%) done")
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
	filtered := SelectInternalDisks([]contract.DiskInfo{
		{Path: "/dev/sda", Transport: "sata", Removable: false},
		{Path: "/dev/sdb", Transport: "usb", Removable: false},
		{Path: "/dev/sdc", Transport: "sata", Removable: true},
		{Path: "/dev/nvme0n1", Transport: "nvme", Removable: false},
	})
	if len(filtered) != 2 || filtered[0].Path != "/dev/sda" || filtered[1].Path != "/dev/nvme0n1" {
		t.Fatalf("SelectInternalDisks returned unexpected result: %+v", filtered)
	}

	// 1. 120 GB SSD (~111.7 GiB decimal) -> auto scale-down to Full C: with warning
	ssd120 := contract.DiskInfo{
		Path:      "/dev/sda",
		Model:     "Kingston 120GB SSD",
		SizeBytes: 120 * 1000 * 1000 * 1000, // ~111.76 GiB
		Transport: "sata",
	}
	plan120, err := PlanDiskPartitions(PartitionPlanRequest{Disk: ssd120, Firmware: contract.FirmwareLegacy, LayoutMode: contract.LayoutSplitCD, CSizeGB: 100, AllowScaleDown: true})
	if err != nil {
		t.Fatalf("PlanPartitions 120GB SSD failed: %v", err)
	}
	if plan120.EffectiveLayout != contract.LayoutFullC {
		t.Errorf("120GB SSD expected EffectiveLayout=full_c, got %s", plan120.EffectiveLayout)
	}
	if plan120.StagingPartPath != "" {
		t.Errorf("120GB SSD scaled-down should not create D: partition, got %s", plan120.StagingPartPath)
	}
	if len(plan120.Warnings) == 0 {
		t.Errorf("120GB SSD scale-down should emit a warning")
	}
	if plan120.WindowsPartStartBytes != 1048576 || plan120.WindowsPartIndex != 1 || plan120.DiskSignature == 0 {
		t.Errorf("unexpected MBR fields: start=%d idx=%d sig=0x%x",
			plan120.WindowsPartStartBytes, plan120.WindowsPartIndex, plan120.DiskSignature)
	}

	// 2. 250 GB HDD Legacy MBR -> Split C+D
	hdd250 := contract.DiskInfo{
		Path:      "/dev/sda",
		Model:     "WDC WD2500AAKX",
		SizeBytes: 250 * 1000 * 1000 * 1000,
		Transport: "sata",
	}
	plan250, err := PlanDiskPartitions(PartitionPlanRequest{Disk: hdd250, Firmware: contract.FirmwareLegacy, LayoutMode: contract.LayoutSplitCD, CSizeGB: 100, AllowScaleDown: true})
	if err != nil {
		t.Fatalf("PlanPartitions 250GB HDD failed: %v", err)
	}
	if plan250.EffectiveLayout != contract.LayoutSplitCD {
		t.Errorf("250GB HDD expected split_cd, got %s", plan250.EffectiveLayout)
	}
	if plan250.WindowsPartPath != "/dev/sda1" || plan250.StagingPartPath != "/dev/sda2" {
		t.Errorf("250GB HDD partitions = C:%s D:%s; want /dev/sda1, /dev/sda2",
			plan250.WindowsPartPath, plan250.StagingPartPath)
	}
	if plan250.WindowsPartStartBytes != 1048576 {
		t.Errorf("250GB MBR C: start = %d, want 1048576", plan250.WindowsPartStartBytes)
	}

	// 3. 500 GB NVMe UEFI GPT -> ESP(1) + MSR(2) + C:(3) + D:(4)
	nvme500 := contract.DiskInfo{
		Path:      "/dev/nvme0n1",
		Model:     "Samsung 970 EVO 500GB",
		SizeBytes: 500 * 1000 * 1000 * 1000,
		Transport: "nvme",
	}
	plan500, err := PlanDiskPartitions(PartitionPlanRequest{Disk: nvme500, Firmware: contract.FirmwareUEFI, LayoutMode: contract.LayoutSplitCD, CSizeGB: 100, AllowScaleDown: true})
	if err != nil {
		t.Fatalf("PlanPartitions 500GB NVMe failed: %v", err)
	}
	if plan500.ESPPartPath != "/dev/nvme0n1p1" ||
		plan500.WindowsPartPath != "/dev/nvme0n1p3" ||
		plan500.StagingPartPath != "/dev/nvme0n1p4" ||
		plan500.WindowsPartIndex != 3 {
		t.Errorf("500GB NVMe GPT paths mismatch: ESP=%s C=%s (idx %d) D=%s",
			plan500.ESPPartPath, plan500.WindowsPartPath, plan500.WindowsPartIndex, plan500.StagingPartPath)
	}
	if plan500.DiskGUID == "" || plan500.WindowsPartGUID == "" || plan500.DiskGUID == plan500.WindowsPartGUID {
		t.Errorf("invalid GPT GUIDs: disk=%q win=%q", plan500.DiskGUID, plan500.WindowsPartGUID)
	}
	// Verify Legacy sfdisk uses direct Stdin instead of sh -c
	var foundSfdisk bool
	for _, cmd := range plan250.Commands {
		if cmd.Name == "sh" {
			t.Errorf("Legacy plan must not invoke shell: %+v", cmd)
		}
		if cmd.Name == "sfdisk" {
			foundSfdisk = true
			if !strings.Contains(cmd.Stdin, "label: dos") || !strings.Contains(cmd.Stdin, "bootable") {
				t.Errorf("sfdisk Stdin missing expected layout: %q", cmd.Stdin)
			}
		}
	}
	if !foundSfdisk {
		t.Errorf("Legacy plan missing sfdisk CommandSpec")
	}

	var foundSgdisk, foundVfat bool
	for _, cmd := range plan500.Commands {
		if cmd.Name == "sh" {
			t.Errorf("UEFI plan must not invoke shell: %+v", cmd)
		}
		joined := cmd.String()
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
	planFullC, err := PlanDiskPartitions(PartitionPlanRequest{Disk: nvme500, Firmware: contract.FirmwareUEFI, LayoutMode: contract.LayoutFullC, CSizeGB: 100, AllowScaleDown: true})
	if err != nil {
		t.Fatalf("PlanPartitions Full C failed: %v", err)
	}
	if planFullC.StagingPartPath != "" || planFullC.EffectiveLayout != contract.LayoutFullC {
		t.Errorf("Full C mode should not create D:, got layout=%s data=%s", planFullC.EffectiveLayout, planFullC.StagingPartPath)
	}

	// 5. Reject 16 GB disk (< 32 GiB)
	smallDisk := contract.DiskInfo{
		Path:      "/dev/sda",
		SizeBytes: 16 * 1024 * 1024 * 1024,
		Transport: "sata",
	}
	if _, err := PlanDiskPartitions(PartitionPlanRequest{Disk: smallDisk, Firmware: contract.FirmwareLegacy, LayoutMode: contract.LayoutFullC, CSizeGB: 100, AllowScaleDown: true}); err == nil {
		t.Errorf("expected error for 16 GiB disk")
	}

	// 6. Reject removable and USB disks
	usbDisk := contract.DiskInfo{
		Path:      "/dev/sdb",
		SizeBytes: 256 * 1024 * 1024 * 1024,
		Transport: "usb",
		Removable: false,
	}
	if _, err := PlanDiskPartitions(PartitionPlanRequest{Disk: usbDisk, Firmware: contract.FirmwareUEFI, LayoutMode: contract.LayoutFullC, CSizeGB: 100, AllowScaleDown: true}); err == nil {
		t.Errorf("expected error for USB disk")
	}
	remDisk := contract.DiskInfo{
		Path:      "/dev/sdc",
		SizeBytes: 256 * 1024 * 1024 * 1024,
		Transport: "sata",
		Removable: true,
	}
	if _, err := PlanDiskPartitions(PartitionPlanRequest{Disk: remDisk, Firmware: contract.FirmwareUEFI, LayoutMode: contract.LayoutFullC, CSizeGB: 100, AllowScaleDown: true}); err == nil {
		t.Errorf("expected error for removable disk")
	}

	// Verify every command in both plans validates cleanly
	for _, cmd := range plan500.Commands {
		if err := cmd.Validate(); err != nil {
			t.Errorf("UEFI plan command %+v invalid: %v", cmd, err)
		}
	}
	if err := ExecutePlan(context.Background(), nil, nil, nil); err == nil {
		t.Errorf("ExecutePlan(nil) expected error")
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
	phESP, _ := EncodeWindowsGUID(PlaceholderUEFIESPGUID)

	// Simulate {bootmgr} (ESP + disk) and two {default} entries (Windows part + disk) inside hive body
	var body bytes.Buffer
	body.WriteString("hbin")
	body.Write(make([]byte, 32))
	// Entry 0 ({bootmgr}): ESP GUID + disk GUID
	body.Write(phESP[:])
	body.Write(make([]byte, 16))
	body.Write(phDisk[:])
	body.Write(make([]byte, 64))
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
	newESPGUID := "4b6176a2-94d4-49e0-83a0-2f0f968961c6"

	patched, err := PatchUEFIBCDWithESP(tpl, newDiskGUID, newPartGUID, newESPGUID)
	if err != nil {
		t.Fatalf("PatchUEFIBCDWithESP failed: %v", err)
	}

	// Ensure original template slice was not mutated
	if !bytes.Equal(tpl, tplCopy) {
		t.Errorf("PatchUEFIBCDWithESP mutated original template slice")
	}

	// Verify checksum after patch
	if err := VerifyREGFChecksum(patched); err != nil {
		t.Fatalf("patched UEFI BCD checksum invalid: %v", err)
	}

	// Verify all placeholders were replaced with exact mixed-endian target GUIDs
	wantDisk, _ := EncodeWindowsGUID(newDiskGUID)
	wantPart, _ := EncodeWindowsGUID(newPartGUID)
	wantESP, _ := EncodeWindowsGUID(newESPGUID)

	if bytes.Contains(patched, phDisk[:]) || bytes.Contains(patched, phPart[:]) || bytes.Contains(patched, phESP[:]) {
		t.Errorf("patched UEFI BCD still contains placeholder GUID bytes")
	}
	if c := bytes.Count(patched, wantDisk[:]); c != 3 {
		t.Errorf("expected 3 occurrences of new disk GUID, got %d", c)
	}
	if c := bytes.Count(patched, wantPart[:]); c != 2 {
		t.Errorf("expected 2 occurrences of new partition GUID, got %d", c)
	}
	if c := bytes.Count(patched, wantESP[:]); c != 1 {
		t.Errorf("expected 1 occurrence of new ESP GUID, got %d", c)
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
		binary.LittleEndian.PutUint32(elem[0x34:0x38], 0x00000001) // PartitionStyle = MBR (1)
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
	if err := os.MkdirAll(efiSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fontsSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(efiSrc, "bootmgfw.efi"), []byte("FAKE_EFI_BIN"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fontsSrc, "segoe_boot.ttf"), []byte("FAKE_FONT"), 0o644); err != nil {
		t.Fatal(err)
	}

	patchedBCD := buildSyntheticREGFHive([]byte("test-bcd"))
	plan := &PartitionPlan{
		Firmware:        contract.FirmwareUEFI,
		DiskPath:        "/dev/nvme0n1",
		ESPPartPath:     "/dev/nvme0n1p1",
		WindowsPartPath: "/dev/nvme0n1p3",
	}

	if err := InstallBootloader(context.Background(), nil, plan, winMount, espMount, patchedBCD, nil); err != nil {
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

	// PatchOfflineHostname rejects invalid hostnames and missing hive paths
	if err := PatchOfflineHostname(context.Background(), nil, "", "INVALID_NAME!"); err == nil {
		t.Errorf("PatchOfflineHostname invalid hostname should fail")
	}
	if err := PatchOfflineHostname(context.Background(), nil, "", "PC-01"); err == nil {
		t.Errorf("PatchOfflineHostname empty hive path should fail")
	}

	// SyncRTC rejects invalid timestamps
	if err := SyncRTC(context.Background(), nil, 0); err == nil {
		t.Errorf("SyncRTC invalid timestamp should fail")
	}
}

func TestAssessDiskCapacityMatchesPlanPartitions(t *testing.T) {
	ssd120 := contract.DiskInfo{
		Path:      "/dev/sda",
		Model:     "Kingston 120GB",
		SizeBytes: 120 * 1000 * 1000 * 1000,
		Transport: "sata",
	}
	reqScale := PartitionPlanRequest{Disk: ssd120, Firmware: contract.FirmwareUEFI, LayoutMode: contract.LayoutSplitCD, CSizeGB: 100, AllowScaleDown: true}
	aScale := AssessDiskPlan(reqScale)
	plan, err := PlanDiskPartitions(reqScale)
	if err != nil {
		t.Fatalf("PlanDiskPartitions failed: %v", err)
	}
	if len(aScale.Warnings) == 0 || len(plan.Warnings) == 0 || aScale.Warnings[0] != plan.Warnings[0] {
		t.Fatalf("AssessDiskPlan warning %v drifted from PlanDiskPartitions %v", aScale.Warnings, plan.Warnings)
	}

	tiny := contract.DiskInfo{Path: "/dev/sda", SizeBytes: 16 * 1024 * 1024 * 1024, Transport: "sata"}
	aTiny := AssessDiskPlan(PartitionPlanRequest{Disk: tiny, Firmware: contract.FirmwareLegacy, LayoutMode: contract.LayoutSplitCD, CSizeGB: 100, AllowScaleDown: true})
	if aTiny.BlockingError == "" {
		t.Fatalf("expected blocking error for <32 GiB disk")
	}
}

func TestResolveTeraByteDiskID(t *testing.T) {
	// 1. Direct Linux /dev/ block device paths resolve verbatim (supported natively by imagel 4.13)
	for _, dev := range []string{"/dev/sda", "/dev/sdb", "/dev/nvme0n1", "/dev/nvme0n2", "/dev/mmcblk0", "/dev/vda"} {
		if id, err := ResolveTeraByteDiskID(dev, nil); err != nil || id != dev {
			t.Fatalf("ResolveTeraByteDiskID(%q, nil) = %q, %v; want %q", dev, id, err, dev)
		}
	}

	// 2. Multi-bus machines (USB/SATA + NVMe) resolve cleanly without ambiguous l0/l1 guessing
	usbPlusNVMe := []contract.DiskInfo{
		{Path: "/dev/sda", Transport: "usb", Removable: true},
		{Path: "/dev/nvme0n1", Transport: "nvme", Removable: false},
	}
	if id, err := ResolveTeraByteDiskID("/dev/nvme0n1", usbPlusNVMe); err != nil || id != "/dev/nvme0n1" {
		t.Fatalf("USB /dev/sda + internal /dev/nvme0n1: got %q, %v; want /dev/nvme0n1", id, err)
	}
	if id, err := ResolveTeraByteDiskID("/dev/sda", usbPlusNVMe); err != nil || id != "/dev/sda" {
		t.Fatalf("mixed bus /dev/sda: got %q, %v; want /dev/sda", id, err)
	}

	// 3. Invalid or non-/dev/ paths fail closed
	for _, bad := range []string{"", "sda", "/tmp/sda", "/dev/loop0", "/dev/nvme0n0"} {
		if id, err := ResolveTeraByteDiskID(bad, nil); err == nil {
			t.Errorf("ResolveTeraByteDiskID(%q) unexpectedly succeeded with %q", bad, id)
		}
	}
}

func TestCommandSpecHelperProcess(t *testing.T) {
	if os.Getenv("LAN_DEPLOY_HELPER_MODE") == "" {
		return
	}
	mode := os.Getenv("LAN_DEPLOY_HELPER_MODE")
	// Extract mode argument after "--"
	for i, arg := range os.Args {
		if arg == "--" && i+1 < len(os.Args) {
			mode = os.Args[i+1]
			break
		}
	}
	switch mode {
	case "upper":
		b, _ := io.ReadAll(os.Stdin)
		fmt.Print(strings.ToUpper(string(b)))
		os.Exit(0)
	case "prefix":
		b, _ := io.ReadAll(os.Stdin)
		fmt.Printf("OUT:%s", string(b))
		os.Exit(0)
	case "fail-upstream":
		fmt.Fprintln(os.Stderr, "upstream boom")
		os.Exit(2)
	case "progress":
		fmt.Print("Progress: 25%\rProgress: 60%\nProgress: 100%\n")
		os.Exit(0)
	case "huge-line":
		fmt.Print(strings.Repeat("x", 300*1024))
		fmt.Println("")
		os.Exit(0)
	default:
		os.Exit(3)
	}
}

func helperSpec(mode string, stdin string, pipeFrom *CommandSpec) CommandSpec {
	return CommandSpec{
		Name:     os.Args[0],
		Args:     []string{"-test.run=TestCommandSpecHelperProcess", "--", mode},
		Stdin:    stdin,
		PipeFrom: pipeFrom,
	}
}

func TestCommandSpecExecutionAndPipelines(t *testing.T) {
	t.Setenv("LAN_DEPLOY_HELPER_MODE", "1")

	// 1. Validate rejects empty name, Stdin+PipeFrom, and cycles
	if err := (CommandSpec{}).Validate(); err == nil {
		t.Errorf("expected empty CommandSpec validation error")
	}
	if err := (CommandSpec{Name: "a", Stdin: "x", PipeFrom: &CommandSpec{Name: "b"}}).Validate(); err == nil {
		t.Errorf("expected Stdin+PipeFrom validation error")
	}
	c1 := &CommandSpec{Name: "a"}
	c2 := &CommandSpec{Name: "b", PipeFrom: c1}
	c1.PipeFrom = c2
	if err := c1.Validate(); err == nil {
		t.Errorf("expected cyclic pipeline validation error")
	}

	// 2. Single-stage command with Stdin
	out, err := RunCommand(context.Background(), helperSpec("upper", "hello world", nil))
	if err != nil {
		t.Fatalf("RunCommand single stage failed: %v", err)
	}
	if !strings.Contains(string(out), "HELLO WORLD") {
		t.Fatalf("unexpected single-stage output: %q", string(out))
	}

	// 3. Multi-stage pipeline (upper | prefix)
	up := helperSpec("upper", "lan-deploy", nil)
	pipeSpec := helperSpec("prefix", "", &up)
	out, err = RunCommand(context.Background(), pipeSpec)
	if err != nil {
		t.Fatalf("RunCommand pipeline failed: %v", err)
	}
	if !strings.Contains(string(out), "OUT:LAN-DEPLOY") {
		t.Fatalf("unexpected pipeline output: %q", string(out))
	}

	failUp := helperSpec("fail-upstream", "", nil)
	failPipe := helperSpec("prefix", "", &failUp)
	if _, err := RunCommand(context.Background(), failPipe); err == nil {
		t.Fatalf("expected error when upstream stage exits non-zero")
	} else {
		if !strings.Contains(err.Error(), "upstream boom") {
			t.Errorf("expected upstream stderr in error, got: %v", err)
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Errorf("expected wrapped *exec.ExitError via %%w, got %T: %v", err, err)
		}
	}

	// 5. RunCommandStream splits both CR and LF progress lines
	var lines []string
	if err := RunCommandStream(context.Background(), helperSpec("progress", "", nil), func(line string) {
		if strings.HasPrefix(line, "Progress:") {
			lines = append(lines, line)
		}
	}); err != nil {
		t.Fatalf("RunCommandStream failed: %v", err)
	}
	if len(lines) != 3 || lines[0] != "Progress: 25%" || lines[1] != "Progress: 60%" || lines[2] != "Progress: 100%" {
		t.Fatalf("unexpected streamed progress lines: %v", lines)
	}

	if err := RunCommandStream(context.Background(), helperSpec("huge-line", "", nil), nil); err != nil {
		t.Fatalf("RunCommandStream must drain oversized >256KiB lines without deadlock, got: %v", err)
	}
}

func TestPartcloneStreamingAndMulticastCommands(t *testing.T) {
	pc := &PartcloneAdapter{}

	// 1. Direct HTTP stream for compressed .img.zst -> zstd -dc | partclone.ntfs -r -s - -o /dev/sda1
	stream := strings.NewReader("fake-zst-stream")
	specZst, err := pc.BuildStreamCommand("", RestoreRequest{
		ImagePath:      "win10.img.zst",
		TargetPartPath: "/dev/sda1",
	}, stream)
	if err != nil {
		t.Fatalf("BuildStreamCommand(.img.zst): %v", err)
	}
	if err := specZst.Validate(); err != nil {
		t.Fatalf("Validate(.img.zst stream): %v", err)
	}
	if specZst.Name != "partclone.ntfs" || specZst.PipeFrom == nil || specZst.PipeFrom.Name != "zstd" {
		t.Fatalf("expected zstd -> partclone.ntfs pipeline, got %+v", specZst)
	}
	if specZst.PipeFrom.StdinReader != stream {
		t.Fatalf("expected StdinReader attached to zstd stage")
	}
	if got := strings.Join(specZst.PipeFrom.Args, " "); got != "-dc" {
		t.Fatalf("expected zstd args '-dc', got %q", got)
	}

	// 2. Direct HTTP stream for uncompressed .partclone -> partclone.ntfs -r -s - -o /dev/nvme0n1p3
	streamRaw := strings.NewReader("fake-raw-stream")
	specRaw, err := pc.BuildStreamCommand("", RestoreRequest{
		ImagePath:      "win11.partclone",
		TargetPartPath: "/dev/nvme0n1p3",
	}, streamRaw)
	if err != nil {
		t.Fatalf("BuildStreamCommand(.partclone): %v", err)
	}
	if specRaw.PipeFrom != nil || specRaw.StdinReader != streamRaw {
		t.Fatalf("expected single-stage StdinReader on partclone.ntfs, got %+v", specRaw)
	}

	// 3. Reject conflicting StdinReader + Stdin or StdinReader + PipeFrom
	badSpec := CommandSpec{Name: "cat", Stdin: "a", StdinReader: strings.NewReader("b")}
	if err := badSpec.Validate(); err == nil {
		t.Fatalf("expected Validate error when combining Stdin and StdinReader")
	}

	// 4. Live execution of StdinReader pipeline via OS pipe (cat -> tr) on Unix
	if runtime.GOOS != "windows" {
		if _, err := RunCommand(context.Background(), CommandSpec{
			Name: "tr",
			Args: []string{"a-z", "A-Z"},
			PipeFrom: &CommandSpec{
				Name:        "cat",
				StdinReader: strings.NewReader("stream-ok"),
			},
		}); err != nil {
			t.Fatalf("RunCommand StdinReader pipeline failed: %v", err)
		}
	}

	// 5. Native Go Multicast bitrate validation
	for _, valid := range []string{"", "80m", "800M", "100000k", "1g"} {
		if err := ValidateMulticastBitrate(valid); err != nil {
			t.Errorf("ValidateMulticastBitrate(%q) unexpected error: %v", valid, err)
		}
	}
	for _, invalid := range []string{"0m", "80mb", "80m;rm", "-10m", "abc"} {
		if err := ValidateMulticastBitrate(invalid); err == nil {
			t.Errorf("ValidateMulticastBitrate(%q) expected error, got nil", invalid)
		}
	}
}

type stubCommandRunner struct {
	runs    []CommandSpec
	runFunc func(ctx context.Context, spec CommandSpec) ([]byte, error)
}

func (s *stubCommandRunner) Run(ctx context.Context, spec CommandSpec) ([]byte, error) {
	s.runs = append(s.runs, spec)
	if s.runFunc != nil {
		return s.runFunc(ctx, spec)
	}
	return nil, nil
}

func (s *stubCommandRunner) RunStream(context.Context, CommandSpec, func(string)) error {
	return nil
}

func TestPlanRestoreTransportsAndPartitionOrder(t *testing.T) {
	plan := &PartitionPlan{
		DiskPath:         "/dev/sda",
		Firmware:         contract.FirmwareUEFI,
		WindowsPartPath:  "/dev/sda3",
		WindowsPartIndex: 3,
		StagingPartPath:  "/dev/sda4",
	}

	cases := []struct {
		name           string
		task           *contract.DeployTask
		wantTransport  RestoreTransport
		wantPartBefore bool
	}{
		{
			name: "partclone multicast stream",
			task: &contract.DeployTask{
				Engine:    contract.EnginePartclone,
				ImageName: "win11.img.zst",
				Multicast: &contract.MulticastTask{SessionID: "w1", PortBase: 9000, ServerIP: "192.168.1.10", StreamToEngine: true},
			},
			wantTransport:  RestoreTransportMulticastStream,
			wantPartBefore: false,
		},
		{
			name: "partclone direct HTTP stream",
			task: &contract.DeployTask{
				Engine:    contract.EnginePartclone,
				ImageName: "win11.img.zst",
				ImageURL:  "/images/win11.img.zst",
			},
			wantTransport:  RestoreTransportHTTPStream,
			wantPartBefore: false,
		},
		{
			name: "partclone prefers SMB zero-copy over HTTP stream when SMBShareURL is configured",
			task: &contract.DeployTask{
				Engine:      contract.EnginePartclone,
				ImageName:   "win11.img.zst",
				ImageURL:    "/images/win11.img.zst",
				SMBShareURL: "//192.168.1.10/images",
			},
			wantTransport:  RestoreTransportSMB,
			wantPartBefore: false,
		},
		{
			name: "wimlib keeps SMB zero-copy when both ImageURL and SMBShareURL are present",
			task: &contract.DeployTask{
				Engine:      contract.EngineWimlib,
				ImageName:   "install.wim",
				ImageURL:    "/images/install.wim",
				SMBShareURL: "//192.168.1.10/images",
			},
			wantTransport:  RestoreTransportSMB,
			wantPartBefore: false,
		},
		{
			name: "terabyte multicast file wave falls back even if StreamToEngine is true",
			task: &contract.DeployTask{
				Engine:    contract.EngineTeraByte,
				ImageName: "NVT.TBI",
				Multicast: &contract.MulticastTask{SessionID: "w2", PortBase: 9002, ServerIP: "192.168.1.10", StreamToEngine: true},
			},
			wantTransport:  RestoreTransportMulticastFile,
			wantPartBefore: true,
		},
		{
			name: "wimlib HTTP file download",
			task: &contract.DeployTask{
				Engine:    contract.EngineWimlib,
				ImageName: "install.wim",
				ImageURL:  "/images/install.wim",
			},
			wantTransport:  RestoreTransportHTTPFile,
			wantPartBefore: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rp, err := PlanRestore(tc.task, plan, nil, "")
			if err != nil {
				t.Fatalf("PlanRestore failed: %v", err)
			}
			if rp.Transport != tc.wantTransport {
				t.Fatalf("Transport = %s, want %s", rp.Transport, tc.wantTransport)
			}
			if rp.PartitionBeforeAcquire != tc.wantPartBefore {
				t.Fatalf("PartitionBeforeAcquire = %v, want %v", rp.PartitionBeforeAcquire, tc.wantPartBefore)
			}
		})
	}
}

func TestPlanStagingTarget(t *testing.T) {
	// 1. Sufficient tmpfs space stays under workDir/images
	st, err := PlanStagingTarget("/tmp/work", 16*1024*1024*1024, 4*1024*1024*1024, "win10.wim", "/dev/sda4")
	if err != nil {
		t.Fatalf("PlanStagingTarget sufficient RAM: %v", err)
	}
	if st.UseDataPartition || st.ImagePath != filepath.Join("/tmp/work", "images", "win10.wim") {
		t.Fatalf("unexpected staging plan: %+v", st)
	}

	// 2. Low RAM + Split C:+D: redirects to D: mount
	stD, err := PlanStagingTarget("/tmp/work", 512*1024*1024, 8*1024*1024*1024, "big.tbi", "/dev/sda4")
	if err != nil {
		t.Fatalf("PlanStagingTarget D: fallback: %v", err)
	}
	if !stD.UseDataPartition || !strings.Contains(stD.ImagePath, "mnt-stage-d") {
		t.Fatalf("expected D: staging plan, got %+v", stD)
	}

	// 3. Low RAM + Full C: fails clearly
	if _, err := PlanStagingTarget("/tmp/work", 512*1024*1024, 8*1024*1024*1024, "big.tbi", ""); err == nil || !strings.Contains(err.Error(), "insufficient RAM/tmpfs") {
		t.Fatalf("expected insufficient RAM/tmpfs error, got %v", err)
	}
}

func TestDeployCommandsUseCommandRunnerSeam(t *testing.T) {
	ctx := context.Background()

	// 1. SyncRTC invokes date and hwclock via CommandRunner
	rtcRunner := &stubCommandRunner{}
	if err := SyncRTC(ctx, rtcRunner, 1734300095); err != nil {
		t.Fatalf("SyncRTC: %v", err)
	}
	if len(rtcRunner.runs) != 2 || rtcRunner.runs[0].String() != "date -s @1734300095" || rtcRunner.runs[1].String() != "hwclock --systohc --utc" {
		t.Fatalf("unexpected SyncRTC commands: %+v", rtcRunner.runs)
	}

	// 2. PatchOfflineHostname routes hivexregedit --merge via CommandRunner with valid temp .reg file
	hivePath := filepath.Join(t.TempDir(), "SYSTEM")
	if err := os.WriteFile(hivePath, []byte("regf"), 0o644); err != nil {
		t.Fatal(err)
	}
	var mergedReg string
	hostRunner := &stubCommandRunner{
		runFunc: func(_ context.Context, spec CommandSpec) ([]byte, error) {
			if spec.Name == "hivexregedit" && len(spec.Args) == 3 {
				raw, err := os.ReadFile(spec.Args[2])
				if err != nil {
					return nil, err
				}
				mergedReg = string(raw)
			}
			return nil, nil
		},
	}
	if err := PatchOfflineHostname(ctx, hostRunner, hivePath, "LAB-PC07"); err != nil {
		t.Fatalf("PatchOfflineHostname: %v", err)
	}
	if len(hostRunner.runs) != 1 || hostRunner.runs[0].Name != "hivexregedit" || hostRunner.runs[0].Args[1] != hivePath {
		t.Fatalf("unexpected PatchOfflineHostname command: %+v", hostRunner.runs)
	}
	if !strings.Contains(mergedReg, "Windows Registry Editor Version 5.00") || !strings.Contains(mergedReg, `"ComputerName"=hex(1):`) {
		t.Fatalf("unexpected merged reg content: %q", mergedReg)
	}

	// 3. InstallBootloader Legacy runs ms-sys -7 and ms-sys -n through CommandRunner
	winMount := t.TempDir()
	if err := os.MkdirAll(filepath.Join(winMount, "Windows", "Boot", "PCAT"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(winMount, "Windows", "Boot", "PCAT", "bootmgr"), []byte("BOOTMGR"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyPlan := &PartitionPlan{
		DiskPath:        "/dev/sda",
		Firmware:        contract.FirmwareLegacy,
		WindowsPartPath: "/dev/sda1",
	}
	validHive := make([]byte, 4096)
	copy(validHive[0:4], "regf")
	if err := UpdateREGFChecksum(validHive); err != nil {
		t.Fatal(err)
	}
	bootRunner := &stubCommandRunner{}
	if err := InstallBootloader(ctx, bootRunner, legacyPlan, winMount, "", validHive, nil); err != nil {
		t.Fatalf("InstallBootloader Legacy: %v", err)
	}
	if len(bootRunner.runs) != 2 || bootRunner.runs[0].String() != "ms-sys -7 /dev/sda" || bootRunner.runs[1].String() != "ms-sys -n /dev/sda1" {
		t.Fatalf("unexpected Legacy bootloader commands: %+v", bootRunner.runs)
	}

	// 4. InstallBootloader UEFI runs efibootmgr via CommandRunner and tolerates missing binary cleanly
	uefiWin := t.TempDir()
	uefiESP := t.TempDir()
	if err := os.MkdirAll(filepath.Join(uefiWin, "Windows", "Boot", "EFI"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uefiWin, "Windows", "Boot", "EFI", "bootmgfw.efi"), []byte("EFI"), 0o644); err != nil {
		t.Fatal(err)
	}
	uefiPlan := &PartitionPlan{
		DiskPath:        "/dev/nvme0n1",
		Firmware:        contract.FirmwareUEFI,
		WindowsPartPath: "/dev/nvme0n1p3",
		ESPPartPath:     "/dev/nvme0n1p1",
	}
	efiRunner := &stubCommandRunner{
		runFunc: func(_ context.Context, _ CommandSpec) ([]byte, error) {
			return nil, fmt.Errorf("missing: %w", exec.ErrNotFound)
		},
	}
	if err := InstallBootloader(ctx, efiRunner, uefiPlan, uefiWin, uefiESP, validHive, nil); err != nil {
		t.Fatalf("InstallBootloader UEFI should tolerate missing efibootmgr: %v", err)
	}
	if len(efiRunner.runs) != 1 || efiRunner.runs[0].Name != "efibootmgr" {
		t.Fatalf("expected efibootmgr invocation, got %+v", efiRunner.runs)
	}
}

func TestMinRequiredDiskBytesAndImageAwarePlanning(t *testing.T) {
	const gib = 1024 * 1024 * 1024

	// 1. MinRequiredDiskBytes clamps small images to 2 GiB and scales larger images by 2.5x.
	if got := MinRequiredDiskBytes(0); got != 32*gib {
		t.Fatalf("MinRequiredDiskBytes(0) = %d, want 32 GiB", got)
	}
	if got := MinRequiredDiskBytes(50 * 1024 * 1024); got != 2*gib {
		t.Fatalf("MinRequiredDiskBytes(50 MiB) = %d, want 2 GiB", got)
	}
	if got := MinRequiredDiskBytes(10 * gib); got != 25*gib {
		t.Fatalf("MinRequiredDiskBytes(10 GiB) = %d, want 25 GiB", got)
	}

	// 2. Light 50 MiB image on 20 GiB disk with default Split C/D (100 GiB) silently scales to Full C: with 0 warnings.
	disk20 := contract.DiskInfo{Path: "/dev/vda", SizeBytes: 20 * gib, Transport: "virtio"}
	plan20, err := PlanDiskPartitions(PartitionPlanRequest{Disk: disk20, Firmware: contract.FirmwareLegacy, LayoutMode: contract.LayoutSplitCD, CSizeGB: 100, AllowScaleDown: true, ImageSizeBytes: 50 * 1024 * 1024})
	if err != nil {
		t.Fatalf("PlanPartitionsForImage 20GiB + 50MiB failed: %v", err)
	}
	if plan20.EffectiveLayout != contract.LayoutFullC {
		t.Fatalf("expected LayoutFullC, got %s", plan20.EffectiveLayout)
	}
	if len(plan20.Warnings) != 0 {
		t.Fatalf("expected 0 warnings for default Split C/D auto-fit on light image, got %v", plan20.Warnings)
	}
	if a := AssessDiskPlan(PartitionPlanRequest{Disk: disk20, Firmware: contract.FirmwareLegacy, LayoutMode: contract.LayoutSplitCD, CSizeGB: 100, AllowScaleDown: true, ImageSizeBytes: 50 * 1024 * 1024}); len(a.Warnings) != 0 || a.BlockingError != "" {
		t.Fatalf("expected AssessDiskPlan 0 warnings/errors, got warnings=%v err=%q", a.Warnings, a.BlockingError)
	}

	// 3. Explicit non-default CSizeGB (e.g. 60 GiB) on 20 GiB disk still emits scale-down warning.
	planCustom, err := PlanDiskPartitions(PartitionPlanRequest{Disk: disk20, Firmware: contract.FirmwareLegacy, LayoutMode: contract.LayoutSplitCD, CSizeGB: 60, AllowScaleDown: true, ImageSizeBytes: 50 * 1024 * 1024})
	if err != nil {
		t.Fatalf("PlanPartitionsForImage custom CSizeGB failed: %v", err)
	}
	if len(planCustom.Warnings) == 0 {
		t.Fatalf("expected warning when explicit CSizeGB=60 exceeds disk capacity")
	}

	// 4. Reject 1 GiB disk even for tiny image (< 2 GiB floor).
	disk1 := contract.DiskInfo{Path: "/dev/vda", SizeBytes: 1 * gib, Transport: "virtio"}
	if _, err := PlanDiskPartitions(PartitionPlanRequest{Disk: disk1, Firmware: contract.FirmwareLegacy, LayoutMode: contract.LayoutFullC, CSizeGB: 100, AllowScaleDown: true, ImageSizeBytes: 50 * 1024 * 1024}); err == nil {
		t.Fatal("expected error for 1 GiB disk (< 2 GiB minimum)")
	}

	// 5. Reject 40 GiB disk when 20 GiB image requires 50 GiB (2.5x).
	disk40 := contract.DiskInfo{Path: "/dev/vda", SizeBytes: 40 * gib, Transport: "virtio"}
	if _, err := PlanDiskPartitions(PartitionPlanRequest{Disk: disk40, Firmware: contract.FirmwareUEFI, LayoutMode: contract.LayoutFullC, CSizeGB: 100, AllowScaleDown: true, ImageSizeBytes: 20 * gib}); err == nil {
		t.Fatal("expected error for 40 GiB disk with 20 GiB image (50 GiB required)")
	}
}

func TestRealBCDTemplatesPatchable(t *testing.T) {
	uefiTpl := strings.TrimSpace(os.Getenv("LAN_DEPLOY_UEFI_BCD_TEMPLATE"))
	legacyTpl := strings.TrimSpace(os.Getenv("LAN_DEPLOY_LEGACY_BCD_TEMPLATE"))
	if uefiTpl == "" && legacyTpl == "" {
		t.Skip("set LAN_DEPLOY_UEFI_BCD_TEMPLATE / LAN_DEPLOY_LEGACY_BCD_TEMPLATE to verify real BCD templates")
	}

	vhdMarker := []byte{'.', 0, 'v', 0, 'h', 0, 'd', 0}

	if uefiTpl != "" {
		raw, err := os.ReadFile(uefiTpl)
		if err != nil {
			t.Fatalf("read UEFI BCD template %s: %v", uefiTpl, err)
		}
		if bytes.Contains(raw, vhdMarker) {
			t.Fatalf("UEFI BCD template %s unexpectedly contains a .vhd device reference", uefiTpl)
		}
		if err := VerifyBCDSystemStoreDescription(raw); err != nil {
			t.Fatalf("UEFI BCD template %s failed system store Description check: %v", uefiTpl, err)
		}
		if err := VerifyBCDDeviceDescriptors(raw, contract.FirmwareUEFI); err != nil {
			t.Fatalf("UEFI BCD template %s failed device descriptor check: %v", uefiTpl, err)
		}
		if bmPath, ok, err := ReadBCDBootMgrPath(raw); err != nil {
			t.Fatalf("ReadBCDBootMgrPath(UEFI) failed: %v", err)
		} else if !ok || !strings.EqualFold(bmPath, `\EFI\Microsoft\Boot\bootmgfw.efi`) {
			t.Fatalf("UEFI BCD {bootmgr} path = %q (present=%v), want %q", bmPath, ok, `\EFI\Microsoft\Boot\bootmgfw.efi`)
		}
		patched, err := PatchUEFIBCDWithESP(raw, "a91ce4d2-a1dc-4c62-bd3c-2da56143bfe0", "9dbde752-16c4-41d9-b63f-7ef3928f4a59", "4b6176a2-94d4-49e0-83a0-2f0f968961c6")
		if err != nil {
			t.Fatalf("PatchUEFIBCDWithESP failed: %v", err)
		}
		if err := VerifyBCDSystemStoreDescription(patched); err != nil {
			t.Fatalf("VerifyBCDSystemStoreDescription(patched UEFI) failed: %v", err)
		}
		if err := VerifyBCDDeviceDescriptors(patched, contract.FirmwareUEFI); err != nil {
			t.Fatalf("VerifyBCDDeviceDescriptors(patched UEFI) failed: %v", err)
		}
		oldDisk, _ := EncodeWindowsGUID(PlaceholderUEFIDiskGUID)
		oldPart, _ := EncodeWindowsGUID(PlaceholderUEFIPartGUID)
		oldESP, _ := EncodeWindowsGUID(PlaceholderUEFIESPGUID)
		if bytes.Contains(patched, oldDisk[:]) {
			t.Fatalf("patched UEFI BCD still contains placeholder disk GUID %s", PlaceholderUEFIDiskGUID)
		}
		if bytes.Contains(patched, oldPart[:]) {
			t.Fatalf("patched UEFI BCD still contains placeholder partition GUID %s", PlaceholderUEFIPartGUID)
		}
		if bytes.Contains(patched, oldESP[:]) {
			t.Fatalf("patched UEFI BCD still contains placeholder ESP GUID %s", PlaceholderUEFIESPGUID)
		}
		if outPath := strings.TrimSpace(os.Getenv("LAN_DEPLOY_PATCHED_UEFI_BCD_OUT")); outPath != "" {
			if err := os.WriteFile(outPath, patched, 0o644); err != nil {
				t.Fatalf("write patched UEFI BCD %s: %v", outPath, err)
			}
		}
	}

	if legacyTpl != "" {
		raw, err := os.ReadFile(legacyTpl)
		if err != nil {
			t.Fatalf("read Legacy BCD template %s: %v", legacyTpl, err)
		}
		if bytes.Contains(raw, vhdMarker) {
			t.Fatalf("Legacy BCD template %s unexpectedly contains a .vhd device reference", legacyTpl)
		}
		if err := VerifyBCDSystemStoreDescription(raw); err != nil {
			t.Fatalf("Legacy BCD template %s failed system store Description check: %v", legacyTpl, err)
		}
		if err := VerifyBCDDeviceDescriptors(raw, contract.FirmwareLegacy); err != nil {
			t.Fatalf("Legacy BCD template %s failed device descriptor check: %v", legacyTpl, err)
		}
		if bmPath, ok, err := ReadBCDBootMgrPath(raw); err != nil {
			t.Fatalf("ReadBCDBootMgrPath(Legacy) failed: %v", err)
		} else if ok && strings.Contains(strings.ToLower(bmPath), ".efi") {
			t.Fatalf("Legacy BCD {bootmgr} unexpectedly kept UEFI path %q", bmPath)
		}
		patched, err := PatchLegacyBCD(raw, 0x12345678, 1048576)
		if err != nil {
			t.Fatalf("PatchLegacyBCD failed: %v", err)
		}
		if err := VerifyBCDSystemStoreDescription(patched); err != nil {
			t.Fatalf("VerifyBCDSystemStoreDescription(patched Legacy) failed: %v", err)
		}
		if err := VerifyBCDDeviceDescriptors(patched, contract.FirmwareLegacy); err != nil {
			t.Fatalf("VerifyBCDDeviceDescriptors(patched Legacy) failed: %v", err)
		}
		var oldSig [4]byte
		binary.LittleEndian.PutUint32(oldSig[:], PlaceholderMBRSignature)
		if bytes.Contains(patched, oldSig[:]) {
			t.Fatalf("patched Legacy BCD still contains placeholder MBR signature 0x%08X", PlaceholderMBRSignature)
		}
		if outPath := strings.TrimSpace(os.Getenv("LAN_DEPLOY_PATCHED_LEGACY_BCD_OUT")); outPath != "" {
			if err := os.WriteFile(outPath, patched, 0o644); err != nil {
				t.Fatalf("write patched Legacy BCD %s: %v", outPath, err)
			}
		}
	}
}

type syntheticRegVal struct {
	name    string
	vtype   uint32
	data    []byte
	inline  bool
	inlineV uint32
}

// buildSyntheticBCDDescriptionHive constructs a minimal valid REGF hive with a root key
// ("System") and a single "Description" subkey holding the requested registry values.
func buildSyntheticBCDDescriptionHive(t *testing.T, descVals []syntheticRegVal) []byte {
	t.Helper()
	hive := make([]byte, 0x2000)
	copy(hive[0:4], []byte("regf"))
	binary.LittleEndian.PutUint32(hive[4:8], 1)
	binary.LittleEndian.PutUint32(hive[8:12], 1)
	binary.LittleEndian.PutUint32(hive[0x24:0x28], 0x20)   // root cell offset
	binary.LittleEndian.PutUint32(hive[0x28:0x2C], 0x1000) // hbins size
	copy(hive[0x1000:0x1004], []byte("hbin"))
	binary.LittleEndian.PutUint32(hive[0x1008:0x100C], 0x1000)

	cursor := uint32(0x20)
	allocCell := func(payload []byte) uint32 {
		rel := cursor
		total := uint32(((4 + len(payload) + 7) / 8) * 8)
		pos := 0x1000 + rel
		if int(pos+total) > len(hive) {
			t.Fatalf("synthetic REGF hive overflow at 0x%X", pos+total)
		}
		binary.LittleEndian.PutUint32(hive[pos:pos+4], uint32(-int32(total)))
		copy(hive[pos+4:pos+4+uint32(len(payload))], payload)
		cursor += total
		return rel
	}

	makeNK := func(name string, numSub uint32, subList uint32, numVals uint32, valList uint32) []byte {
		buf := make([]byte, 76+len(name))
		copy(buf[0:2], []byte("nk"))
		binary.LittleEndian.PutUint16(buf[2:4], 0x0020) // compressed ASCII name
		binary.LittleEndian.PutUint32(buf[20:24], numSub)
		binary.LittleEndian.PutUint32(buf[28:32], subList)
		binary.LittleEndian.PutUint32(buf[36:40], numVals)
		binary.LittleEndian.PutUint32(buf[40:44], valList)
		binary.LittleEndian.PutUint16(buf[72:74], uint16(len(name)))
		copy(buf[76:], []byte(name))
		return buf
	}

	// Reserve root nk at 0x20 first (88 bytes -> aligned to 88)
	rootPayload := makeNK("System", 1, regfInvalidOffset, 0, regfInvalidOffset)
	rootOff := allocCell(rootPayload)
	if rootOff != 0x20 {
		t.Fatalf("unexpected root offset 0x%X", rootOff)
	}

	vkOffsets := make([]uint32, 0, len(descVals))
	for _, v := range descVals {
		var dataOff uint32 = regfInvalidOffset
		var dataLen uint32
		if v.inline {
			dataLen = 0x80000000 | 4
			dataOff = v.inlineV
		} else if len(v.data) > 0 {
			dataOff = allocCell(v.data)
			dataLen = uint32(len(v.data))
		}
		vk := make([]byte, 20+len(v.name))
		copy(vk[0:2], []byte("vk"))
		binary.LittleEndian.PutUint16(vk[2:4], uint16(len(v.name)))
		binary.LittleEndian.PutUint32(vk[4:8], dataLen)
		binary.LittleEndian.PutUint32(vk[8:12], dataOff)
		binary.LittleEndian.PutUint32(vk[12:16], v.vtype)
		binary.LittleEndian.PutUint16(vk[16:18], 0x0001) // compressed ASCII name
		copy(vk[20:], []byte(v.name))
		vkOffsets = append(vkOffsets, allocCell(vk))
	}

	var valListOff uint32 = regfInvalidOffset
	if len(vkOffsets) > 0 {
		vl := make([]byte, len(vkOffsets)*4)
		for i, off := range vkOffsets {
			binary.LittleEndian.PutUint32(vl[i*4:i*4+4], off)
		}
		valListOff = allocCell(vl)
	}

	descOff := allocCell(makeNK("Description", 0, regfInvalidOffset, uint32(len(vkOffsets)), valListOff))

	lf := make([]byte, 4+8)
	copy(lf[0:2], []byte("lf"))
	binary.LittleEndian.PutUint16(lf[2:4], 1)
	binary.LittleEndian.PutUint32(lf[4:8], descOff)
	copy(lf[8:12], []byte("Desc"))
	subListOff := allocCell(lf)

	// Patch root nk's subkey list offset in place
	binary.LittleEndian.PutUint32(hive[0x1000+rootOff+4+28:0x1000+rootOff+4+32], subListOff)

	if err := UpdateREGFChecksum(hive); err != nil {
		t.Fatalf("UpdateREGFChecksum: %v", err)
	}
	return hive
}

func TestVerifyBCDSystemStoreDescription(t *testing.T) {
	keyNameBytes := append(EncodeUTF16LE("BCD00000000"), 0x00, 0x00)
	badKeyNameBytes := append(EncodeUTF16LE("BCD00000001"), 0x00, 0x00)
	dword1 := []byte{1, 0, 0, 0}

	valid := buildSyntheticBCDDescriptionHive(t, []syntheticRegVal{
		{name: "KeyName", vtype: regTypeSZ, data: keyNameBytes},
		{name: "System", vtype: regTypeDWORD, inline: true, inlineV: 1},
		{name: "TreatAsSystem", vtype: regTypeDWORD, data: dword1},
	})
	if err := VerifyBCDSystemStoreDescription(valid); err != nil {
		t.Fatalf("VerifyBCDSystemStoreDescription(valid) failed: %v", err)
	}

	cases := []struct {
		name    string
		vals    []syntheticRegVal
		wantErr string
	}{
		{
			name: "missing System",
			vals: []syntheticRegVal{
				{name: "KeyName", vtype: regTypeSZ, data: keyNameBytes},
				{name: "TreatAsSystem", vtype: regTypeDWORD, inline: true, inlineV: 1},
			},
			wantErr: `missing Description\System`,
		},
		{
			name: "System is zero",
			vals: []syntheticRegVal{
				{name: "KeyName", vtype: regTypeSZ, data: keyNameBytes},
				{name: "System", vtype: regTypeDWORD, inline: true, inlineV: 0},
				{name: "TreatAsSystem", vtype: regTypeDWORD, inline: true, inlineV: 1},
			},
			wantErr: `Description\System=0`,
		},
		{
			name: "missing TreatAsSystem",
			vals: []syntheticRegVal{
				{name: "KeyName", vtype: regTypeSZ, data: keyNameBytes},
				{name: "System", vtype: regTypeDWORD, inline: true, inlineV: 1},
			},
			wantErr: `missing Description\TreatAsSystem`,
		},
		{
			name: "wrong KeyName BCD00000001",
			vals: []syntheticRegVal{
				{name: "KeyName", vtype: regTypeSZ, data: badKeyNameBytes},
				{name: "System", vtype: regTypeDWORD, inline: true, inlineV: 1},
				{name: "TreatAsSystem", vtype: regTypeDWORD, inline: true, inlineV: 1},
			},
			wantErr: `Description\KeyName="BCD00000001"`,
		},
		{
			name: "stale FirmwareModified=1",
			vals: []syntheticRegVal{
				{name: "KeyName", vtype: regTypeSZ, data: keyNameBytes},
				{name: "System", vtype: regTypeDWORD, inline: true, inlineV: 1},
				{name: "TreatAsSystem", vtype: regTypeDWORD, inline: true, inlineV: 1},
				{name: "FirmwareModified", vtype: regTypeDWORD, inline: true, inlineV: 1},
			},
			wantErr: `Description\FirmwareModified=1`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hive := buildSyntheticBCDDescriptionHive(t, tc.vals)
			err := VerifyBCDSystemStoreDescription(hive)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got err=%v, want substring %q", err, tc.wantErr)
			}
		})
	}

	// Truncated hive should fail safely without panicking
	truncated := make([]byte, 512)
	copy(truncated[0:4], []byte("regf"))
	_ = UpdateREGFChecksum(truncated)
	if err := VerifyBCDSystemStoreDescription(truncated); err == nil {
		t.Fatal("expected error for truncated REGF hive")
	}
}

func TestValidateBCDPartitionDescriptor(t *testing.T) {
	// Valid 88-byte MBR descriptor: PartitionStyle=1 at +0x34, Reserved=0 at +0x30
	validMBR := make([]byte, 88)
	binary.LittleEndian.PutUint32(validMBR[0x10:0x14], 6)
	binary.LittleEndian.PutUint32(validMBR[0x18:0x1C], 0x48)
	binary.LittleEndian.PutUint64(validMBR[0x20:0x28], PlaceholderMBROffset)
	binary.LittleEndian.PutUint32(validMBR[0x34:0x38], 1)
	binary.LittleEndian.PutUint32(validMBR[0x38:0x3C], PlaceholderMBRSignature)
	if err := ValidateBCDPartitionDescriptor(validMBR, contract.FirmwareLegacy); err != nil {
		t.Fatalf("ValidateBCDPartitionDescriptor(validMBR) failed: %v", err)
	}
	if err := ValidateBCDPartitionDescriptor(validMBR, contract.FirmwareUEFI); err == nil {
		t.Fatal("expected MBR descriptor to fail UEFI validation")
	}

	// Regression test: off-by-4 bug putting PartitionStyle=1 at +0x30 instead of +0x34 causes 0xc000000e
	buggyMBR := make([]byte, 88)
	binary.LittleEndian.PutUint32(buggyMBR[0x10:0x14], 6)
	binary.LittleEndian.PutUint32(buggyMBR[0x18:0x1C], 0x48)
	binary.LittleEndian.PutUint64(buggyMBR[0x20:0x28], PlaceholderMBROffset)
	binary.LittleEndian.PutUint32(buggyMBR[0x30:0x34], 1) // wrong offset!
	binary.LittleEndian.PutUint32(buggyMBR[0x38:0x3C], PlaceholderMBRSignature)
	if err := ValidateBCDPartitionDescriptor(buggyMBR, contract.FirmwareLegacy); err == nil || !strings.Contains(err.Error(), "+0x30") {
		t.Fatalf("expected +0x30 error for buggy MBR descriptor, got: %v", err)
	}

	// Valid 88-byte GPT descriptor: PartitionStyle=0 at +0x34, Reserved=0 at +0x30
	validGPT := make([]byte, 88)
	binary.LittleEndian.PutUint32(validGPT[0x10:0x14], 6)
	binary.LittleEndian.PutUint32(validGPT[0x18:0x1C], 0x48)
	partGUID, _ := EncodeWindowsGUID(PlaceholderUEFIPartGUID)
	diskGUID, _ := EncodeWindowsGUID(PlaceholderUEFIDiskGUID)
	copy(validGPT[0x20:0x30], partGUID[:])
	copy(validGPT[0x38:0x48], diskGUID[:])
	if err := ValidateBCDPartitionDescriptor(validGPT, contract.FirmwareUEFI); err != nil {
		t.Fatalf("ValidateBCDPartitionDescriptor(validGPT) failed: %v", err)
	}
	if err := ValidateBCDPartitionDescriptor(validGPT, contract.FirmwareLegacy); err == nil {
		t.Fatal("expected GPT descriptor to fail Legacy validation")
	}
}

func TestInstallBootloaderUEFIDeduplicatesWindowsBootManager(t *testing.T) {
	ctx := context.Background()
	uefiWin := t.TempDir()
	uefiESP := t.TempDir()
	if err := os.MkdirAll(filepath.Join(uefiWin, "Windows", "Boot", "EFI"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uefiWin, "Windows", "Boot", "EFI", "bootmgfw.efi"), []byte("EFI"), 0o644); err != nil {
		t.Fatal(err)
	}
	validHive := make([]byte, 4096)
	copy(validHive, []byte("regf"))
	binary.LittleEndian.PutUint32(validHive[0x1FC:0x200], 0x66676572)

	plan := &PartitionPlan{
		DiskPath:        "/dev/sda",
		Firmware:        contract.FirmwareUEFI,
		WindowsPartPath: "/dev/sda3",
		ESPPartPath:     "/dev/sda1",
	}

	efiListOutput := strings.Join([]string{
		"BootCurrent: 0003",
		"Timeout: 1 seconds",
		"BootOrder: 0001,0002,0004,0003",
		"Boot0001* Windows Boot Manager\tHD(1,GPT,1111)/File(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)",
		"Boot0002* Windows Boot Manager HD(1,GPT,2222,0x800,0x64000)/File(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)",
		"Boot0004* Old Win10 PciRoot(0x0)/Pci(0x1f,0x2)/HD(1,GPT,3333)/File(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)",
		"Boot0003* UEFI PXEv4 (MAC:525400123457)",
	}, "\n")

	var capturedOptData []byte
	runner := &stubCommandRunner{
		runFunc: func(_ context.Context, spec CommandSpec) ([]byte, error) {
			if spec.Name == "efibootmgr" && len(spec.Args) == 1 && spec.Args[0] == "-v" {
				return []byte(efiListOutput), nil
			}
			if spec.Name == "efibootmgr" && len(spec.Args) >= 2 && spec.Args[len(spec.Args)-2] == "-@" {
				if data, err := os.ReadFile(spec.Args[len(spec.Args)-1]); err == nil {
					capturedOptData = data
				}
			}
			return nil, nil
		},
	}

	if err := InstallBootloader(ctx, runner, plan, uefiWin, uefiESP, validHive, nil); err != nil {
		t.Fatalf("InstallBootloader UEFI failed: %v", err)
	}

	wantCmds := []string{
		"efibootmgr -v",
		"efibootmgr -b 0001 -B",
		"efibootmgr -b 0002 -B",
		"efibootmgr -b 0004 -B",
	}
	if len(runner.runs) != len(wantCmds)+1 {
		t.Fatalf("got %d efibootmgr runs (%+v), want %d", len(runner.runs), runner.runs, len(wantCmds)+1)
	}
	for i, want := range wantCmds {
		if runner.runs[i].String() != want {
			t.Errorf("run[%d] = %q, want %q", i, runner.runs[i].String(), want)
		}
	}
	createRun := runner.runs[len(wantCmds)]
	wantPrefix := `efibootmgr -c -d /dev/sda -p 1 -L Windows Boot Manager -l \EFI\Microsoft\Boot\bootmgfw.efi -@ `
	if !strings.HasPrefix(createRun.String(), wantPrefix) {
		t.Errorf("create run = %q, want prefix %q", createRun.String(), wantPrefix)
	}
	if len(capturedOptData) != 0x88 {
		t.Fatalf("captured OptionalData len = %d, want %d", len(capturedOptData), 0x88)
	}
	if string(capturedOptData[:8]) != "WINDOWS\x00" {
		t.Errorf("OptionalData header = %q, want %q", capturedOptData[:8], "WINDOWS\x00")
	}
	if !bytes.Equal(capturedOptData[0x84:0x88], []byte{0x7f, 0xff, 0x04, 0x00}) {
		t.Errorf("OptionalData trailing device path end = %x, want 7fff0400", capturedOptData[0x84:0x88])
	}
	if !bytes.Equal(capturedOptData, windowsBootMgrOptionalData()) {
		t.Errorf("captured OptionalData bytes do not match windowsBootMgrOptionalData()")
	}
}

func TestInstallBootloaderUEFISkipsCreateWhenListFails(t *testing.T) {
	winDir := t.TempDir()
	espDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(winDir, "Windows", "Boot", "EFI"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(winDir, "Windows", "Boot", "EFI", "bootmgfw.efi"), []byte("EFI"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := &PartitionPlan{
		DiskPath:    "/dev/sda",
		Firmware:    contract.FirmwareUEFI,
		ESPPartPath: "/dev/sda1",
	}
	runner := &stubCommandRunner{
		runFunc: func(_ context.Context, spec CommandSpec) ([]byte, error) {
			if spec.Name == "efibootmgr" && len(spec.Args) == 1 && spec.Args[0] == "-v" {
				return nil, errors.New("efivars read failed")
			}
			return nil, nil
		},
	}
	if err := InstallBootloader(context.Background(), runner, plan, winDir, espDir, buildSyntheticREGFHive(nil), nil); err != nil {
		t.Fatalf("InstallBootloader: %v", err)
	}
	if len(runner.runs) != 1 || runner.runs[0].String() != "efibootmgr -v" {
		t.Fatalf("expected only efibootmgr -v on list failure, got %+v", runner.runs)
	}
}

func TestInstallBootloaderUEFIRetriesWithoutOptionalDataOnFlagFailure(t *testing.T) {
	winDir := t.TempDir()
	espDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(winDir, "Windows", "Boot", "EFI"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(winDir, "Windows", "Boot", "EFI", "bootmgfw.efi"), []byte("EFI"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := &PartitionPlan{
		DiskPath:    "/dev/sda",
		Firmware:    contract.FirmwareUEFI,
		ESPPartPath: "/dev/sda1",
	}
	runner := &stubCommandRunner{
		runFunc: func(_ context.Context, spec CommandSpec) ([]byte, error) {
			if spec.Name == "efibootmgr" && len(spec.Args) >= 2 && spec.Args[len(spec.Args)-2] == "-@" {
				return nil, errors.New("unknown option -@")
			}
			return nil, nil
		},
	}
	if err := InstallBootloader(context.Background(), runner, plan, winDir, espDir, buildSyntheticREGFHive(nil), nil); err != nil {
		t.Fatalf("InstallBootloader: %v", err)
	}
	wantLast := `efibootmgr -c -d /dev/sda -p 1 -L Windows Boot Manager -l \EFI\Microsoft\Boot\bootmgfw.efi`
	if len(runner.runs) != 3 || runner.runs[2].String() != wantLast {
		t.Fatalf("expected fallback retry without -@ as run[2]=%q, got %+v", wantLast, runner.runs)
	}
}

func TestRunCommandStreamEmitsUpstreamStderrLines(t *testing.T) {
	spec := CommandSpec{
		Name: "cat",
		PipeFrom: &CommandSpec{
			Name: "sh",
			Args: []string{"-c", "printf 'Elapsed: 00:00:10, Completed: 42.50%%, Rate: 1.80GB/min,\r' >&2; echo payload"},
		},
	}
	var lines []string
	if err := RunCommandStream(context.Background(), spec, func(line string) {
		lines = append(lines, line)
	}); err != nil {
		t.Fatalf("RunCommandStream pipeline failed: %v", err)
	}
	foundProgress := false
	for _, l := range lines {
		if pct, spd, ok := ParseProgress(l); ok && pct == 42.5 && spd > 0 {
			foundProgress = true
			break
		}
	}
	if !foundProgress {
		t.Fatalf("expected upstream stderr progress line to be streamed, got lines=%q", lines)
	}
}

func TestInstallBootloaderLogsBCDAndBootOrder(t *testing.T) {
	ctx := context.Background()
	validHive := make([]byte, 4096)
	copy(validHive, []byte("regf"))
	binary.LittleEndian.PutUint32(validHive[0x1FC:0x200], 0x66676572)

	t.Run("UEFI logs bootx64 + BCD bytes and BootOrder", func(t *testing.T) {
		uefiWin := t.TempDir()
		uefiESP := t.TempDir()
		if err := os.MkdirAll(filepath.Join(uefiWin, "Windows", "Boot", "EFI"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(uefiWin, "Windows", "Boot", "EFI", "bootmgfw.efi"), []byte("EFI"), 0o644); err != nil {
			t.Fatal(err)
		}
		plan := &PartitionPlan{
			DiskPath:        "/dev/sda",
			Firmware:        contract.FirmwareUEFI,
			WindowsPartPath: "/dev/sda3",
			ESPPartPath:     "/dev/sda1",
		}
		createOut := strings.Join([]string{
			"BootCurrent: 0003",
			"BootOrder: 0005,0003",
			"Boot0005* Windows Boot Manager\tHD(1,GPT,1111)/File(\\EFI\\Microsoft\\Boot\\bootmgfw.efi)",
		}, "\n")
		runner := &stubCommandRunner{
			runFunc: func(_ context.Context, spec CommandSpec) ([]byte, error) {
				if spec.Name == "efibootmgr" && len(spec.Args) > 0 && spec.Args[0] == "-c" {
					return []byte(createOut), nil
				}
				return nil, nil
			},
		}
		var logs []string
		logf := func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		}
		if err := InstallBootloader(ctx, runner, plan, uefiWin, uefiESP, validHive, logf); err != nil {
			t.Fatalf("InstallBootloader UEFI failed: %v", err)
		}
		joined := strings.Join(logs, "\n")
		for _, want := range []string{
			"[BOOT] Installed UEFI boot files (bootx64.efi + BCD bytes=4096)",
			"[BOOT] UEFI BootOrder: 0005,0003",
			"[BOOT] UEFI Windows entries after registration (1): Boot0005",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("expected UEFI logs to contain %q, got:\n%s", want, joined)
			}
		}
	})

	t.Run("Legacy logs bootmgr + BCD bytes", func(t *testing.T) {
		legacyWin := t.TempDir()
		if err := os.MkdirAll(filepath.Join(legacyWin, "Windows", "Boot", "PCAT"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(legacyWin, "Windows", "Boot", "PCAT", "bootmgr"), []byte("BOOTMGR"), 0o644); err != nil {
			t.Fatal(err)
		}
		plan := &PartitionPlan{
			DiskPath:        "/dev/sda",
			Firmware:        contract.FirmwareLegacy,
			WindowsPartPath: "/dev/sda1",
		}
		runner := &stubCommandRunner{}
		var logs []string
		logf := func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		}
		if err := InstallBootloader(ctx, runner, plan, legacyWin, "", validHive, logf); err != nil {
			t.Fatalf("InstallBootloader Legacy failed: %v", err)
		}
		joined := strings.Join(logs, "\n")
		want := "[BOOT] Installed Legacy boot files (bootmgr + BCD bytes=4096)"
		if !strings.Contains(joined, want) {
			t.Errorf("expected Legacy logs to contain %q, got:\n%s", want, joined)
		}
	})
}

func buildSyntheticBCDObjectsHive(t *testing.T, objects map[string]map[string][]byte) []byte {
	t.Helper()
	const hbinSize = 0x2000
	hive := make([]byte, regfHbinsBaseOffset+hbinSize)
	copy(hive[0:4], "regf")
	copy(hive[regfHbinsBaseOffset:regfHbinsBaseOffset+4], "hbin")
	binary.LittleEndian.PutUint32(hive[regfHbinsBaseOffset+4:regfHbinsBaseOffset+8], 0)
	binary.LittleEndian.PutUint32(hive[regfHbinsBaseOffset+8:regfHbinsBaseOffset+12], hbinSize)

	cursor := uint32(0x20)
	allocCell := func(payload []byte) uint32 {
		total := uint32(4 + len(payload))
		if total%8 != 0 {
			total += 8 - (total % 8)
		}
		if int(regfHbinsBaseOffset+cursor+total) > len(hive) {
			t.Fatalf("synthetic BCD objects hive overflow")
		}
		off := cursor
		abs := regfHbinsBaseOffset + off
		binary.LittleEndian.PutUint32(hive[abs:abs+4], uint32(-int32(total)))
		copy(hive[abs+4:abs+4+uint32(len(payload))], payload)
		cursor += total
		return off
	}
	makeNK := func(name string, subkeyOffsets []uint32, valOffsets []uint32) uint32 {
		subListOff := uint32(regfInvalidOffset)
		if len(subkeyOffsets) > 0 {
			li := make([]byte, 4+4*len(subkeyOffsets))
			copy(li[0:2], "li")
			binary.LittleEndian.PutUint16(li[2:4], uint16(len(subkeyOffsets)))
			for i, so := range subkeyOffsets {
				binary.LittleEndian.PutUint32(li[4+i*4:8+i*4], so)
			}
			subListOff = allocCell(li)
		}
		valListOff := uint32(regfInvalidOffset)
		if len(valOffsets) > 0 {
			vl := make([]byte, 4*len(valOffsets))
			for i, vo := range valOffsets {
				binary.LittleEndian.PutUint32(vl[i*4:i*4+4], vo)
			}
			valListOff = allocCell(vl)
		}
		nk := make([]byte, 76+len(name))
		copy(nk[0:2], "nk")
		binary.LittleEndian.PutUint16(nk[2:4], 0x0020)
		binary.LittleEndian.PutUint32(nk[20:24], uint32(len(subkeyOffsets)))
		binary.LittleEndian.PutUint32(nk[28:32], subListOff)
		binary.LittleEndian.PutUint32(nk[36:40], uint32(len(valOffsets)))
		binary.LittleEndian.PutUint32(nk[40:44], valListOff)
		binary.LittleEndian.PutUint16(nk[72:74], uint16(len(name)))
		copy(nk[76:], name)
		return allocCell(nk)
	}
	makeBinaryVK := func(name string, data []byte) uint32 {
		dataOff := allocCell(data)
		vk := make([]byte, 20+len(name))
		copy(vk[0:2], "vk")
		binary.LittleEndian.PutUint16(vk[2:4], uint16(len(name)))
		binary.LittleEndian.PutUint32(vk[4:8], uint32(len(data)))
		binary.LittleEndian.PutUint32(vk[8:12], dataOff)
		binary.LittleEndian.PutUint32(vk[12:16], regTypeBinary)
		binary.LittleEndian.PutUint16(vk[16:18], 0x0001)
		copy(vk[20:], name)
		return allocCell(vk)
	}

	var objOffsets []uint32
	for objGUID, elems := range objects {
		var elemOffsets []uint32
		for elemID, data := range elems {
			vkOff := makeBinaryVK("Element", data)
			elemOffsets = append(elemOffsets, makeNK(elemID, nil, []uint32{vkOff}))
		}
		elemsKey := makeNK("Elements", elemOffsets, nil)
		objOffsets = append(objOffsets, makeNK(objGUID, []uint32{elemsKey}, nil))
	}
	objsKey := makeNK("Objects", objOffsets, nil)
	rootOff := makeNK("BCD00000000", []uint32{objsKey}, nil)
	binary.LittleEndian.PutUint32(hive[0x24:0x28], rootOff)
	if err := UpdateREGFChecksum(hive); err != nil {
		t.Fatalf("UpdateREGFChecksum: %v", err)
	}
	return hive
}

func TestPatchUEFIBCDWithESPFixesBootMgrOnLegacyTemplate(t *testing.T) {
	// Simulate an older bcd_uefi.template where BOTH {bootmgr} and {osloader}
	// carried PlaceholderUEFIPartGUID instead of PlaceholderUEFIESPGUID.
	payload, err := BuildPhysicalGPTDescriptor(PlaceholderUEFIDiskGUID, PlaceholderUEFIPartGUID)
	if err != nil {
		t.Fatal(err)
	}
	makeElem := func() []byte {
		buf := make([]byte, bcdPartitionElemSize)
		copy(buf[0x10:0x58], payload)
		return buf
	}
	osLoaderGUID := "{11111111-1111-1111-1111-111111111111}"
	hive := buildSyntheticBCDObjectsHive(t, map[string]map[string][]byte{
		bcdBootMgrObjectGUID: {
			bcdElemAppDevice: makeElem(),
		},
		osLoaderGUID: {
			bcdElemAppDevice: makeElem(),
			bcdElemOSDevice:  makeElem(),
		},
	})

	diskGUID := "a91ce4d2-a1dc-4c62-bd3c-2da56143bfe0"
	winGUID := "9dbde752-16c4-41d9-b63f-7ef3928f4a59"
	espGUID := "4b6176a2-94d4-49e0-83a0-2f0f968961c6"

	patched, err := PatchUEFIBCDWithESP(hive, diskGUID, winGUID, espGUID)
	if err != nil {
		t.Fatalf("PatchUEFIBCDWithESP: %v", err)
	}
	if err := VerifyBCDDeviceDescriptors(patched, contract.FirmwareUEFI); err != nil {
		t.Fatalf("VerifyBCDDeviceDescriptors: %v", err)
	}

	wantESP, _ := EncodeWindowsGUID(espGUID)
	wantWin, _ := EncodeWindowsGUID(winGUID)
	wantDisk, _ := EncodeWindowsGUID(diskGUID)

	bmDev, err := ReadBCDBootMgrDevice(patched)
	if err != nil {
		t.Fatalf("ReadBCDBootMgrDevice: %v", err)
	}
	if !bytes.Equal(bmDev[0x20:0x30], wantESP[:]) {
		t.Fatalf("{bootmgr} partition GUID = %x, want ESP GUID %x (must not point to Windows partition)", bmDev[0x20:0x30], wantESP[:])
	}
	if !bytes.Equal(bmDev[0x38:0x48], wantDisk[:]) {
		t.Fatalf("{bootmgr} disk GUID = %x, want %x", bmDev[0x38:0x48], wantDisk[:])
	}
	if !bytes.Contains(patched, wantWin[:]) {
		t.Fatalf("expected {osloader} device to retain Windows partition GUID %x", wantWin[:])
	}
}

func TestExtractPartitionNumberAndInstallBootloaderESPPartNum(t *testing.T) {
	cases := map[string]string{
		"/dev/sda1":      "1",
		"/dev/nvme0n1p2": "2",
		"/dev/mmcblk0p3": "3",
		"":               "1",
		"/dev/sda":       "1",
	}
	for in, want := range cases {
		if got := extractPartitionNumber(in); got != want {
			t.Errorf("extractPartitionNumber(%q) = %q, want %q", in, got, want)
		}
	}

	winDir := t.TempDir()
	espDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(winDir, "Windows", "Boot", "EFI"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(winDir, "Windows", "Boot", "EFI", "bootmgfw.efi"), []byte("EFI"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := &PartitionPlan{
		DiskPath:    "/dev/nvme0n1",
		Firmware:    contract.FirmwareUEFI,
		ESPPartPath: "/dev/nvme0n1p2",
	}
	runner := &stubCommandRunner{}
	if err := InstallBootloader(context.Background(), runner, plan, winDir, espDir, buildSyntheticREGFHive(nil), nil); err != nil {
		t.Fatalf("InstallBootloader: %v", err)
	}
	foundCreate := false
	for _, run := range runner.runs {
		if run.Name == "efibootmgr" && len(run.Args) > 0 && run.Args[0] == "-c" {
			foundCreate = true
			joined := strings.Join(run.Args, " ")
			if !strings.Contains(joined, "-d /dev/nvme0n1 -p 2") {
				t.Fatalf("efibootmgr -c args = %q, want -d /dev/nvme0n1 -p 2", joined)
			}
		}
	}
	if !foundCreate {
		t.Fatalf("expected efibootmgr -c invocation, got %+v", runner.runs)
	}
}
