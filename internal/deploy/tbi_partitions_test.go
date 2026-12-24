package deploy

import (
	"strings"
	"testing"
)

func TestParseTeraByteImagePartitions(t *testing.T) {
	sample := `To purchase a full-use license, visit terabyteinc.com
Press enter to continue...
0x01  EFI System Partition   200 MiB   FAT32
0x02  Microsoft Reserved      16 MiB   MSR
0x03  Windows                 39.8 GiB NTFS
`
	parts := ParseTeraByteImagePartitions(sample)
	if len(parts) != 3 {
		t.Fatalf("expected 3 partitions, got %d: %+v", len(parts), parts)
	}
	if parts[0].ID != "0x1" || parts[1].ID != "0x2" || parts[2].ID != "0x3" {
		t.Fatalf("unexpected IDs: %+v", parts)
	}

	single := ParseTeraByteImagePartitions("0x01  Windows 39.8 GiB NTFS\n")
	if len(single) != 1 || single[0].ID != "0x1" {
		t.Fatalf("expected 1 partition, got %+v", single)
	}
}

func TestTeraByteAdapterImagePartIDModes(t *testing.T) {
	adapter := &TeraByteAdapter{}

	autoSpec, err := adapter.BuildCommand("/tmp/imagel", RestoreRequest{
		ImagePath:       "/mnt/win.tbi",
		TargetDisk:      "/dev/sda",
		TargetPartIndex: 3,
		ImagePartID:     "",
	})
	if err != nil {
		t.Fatalf("auto BuildCommand failed: %v", err)
	}
	if strings.Contains(strings.Join(autoSpec.Args, " "), "--sp:") {
		t.Fatalf("expected empty ImagePartID to omit --sp:, got %v", autoSpec.Args)
	}

	allSpec, err := adapter.BuildCommand("/tmp/imagel", RestoreRequest{
		ImagePath:       "/mnt/full.tbi",
		TargetDisk:      "/dev/sda",
		TargetPartIndex: 3,
		ImagePartID:     "all",
	})
	if err != nil {
		t.Fatalf("all BuildCommand failed: %v", err)
	}
	joined := strings.Join(allSpec.Args, " ")
	if !strings.Contains(joined, "--d:/dev/sda") || strings.Contains(joined, "--d:/dev/sda@") || strings.Contains(joined, "--sp:") {
		t.Fatalf("expected whole-disk restore args without @part or --sp:, got %v", allSpec.Args)
	}
}

func TestParseTeraByteImagePartitions_IgnoresMetadataLines(t *testing.T) {
	realSingle := `BIOS Device: 0x80
ID: 0x1
Data Info: DO=4096, CS=23896682010, MO=23896686130, IF=0x2
`
	parts := ParseTeraByteImagePartitions(realSingle)
	if len(parts) != 1 || parts[0].ID != "0x1" {
		t.Fatalf("expected only 1 real partition (0x1), got %d: %+v", len(parts), parts)
	}

	realMulti := `BIOS Device: 0x80
ID: 0x1
Data Info: DO=4096, CS=100, MO=200, IF=0x2
ID: 0x2
Data Info: DO=8192, CS=300, MO=400, IF=0x3
`
	multi := ParseTeraByteImagePartitions(realMulti)
	if len(multi) != 2 || multi[0].ID != "0x1" || multi[1].ID != "0x2" {
		t.Fatalf("expected 2 real partitions (0x1, 0x2), got %d: %+v", len(multi), multi)
	}
}
