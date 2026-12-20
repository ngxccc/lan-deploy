package deploy

import "testing"

func TestParseSgdiskGUIDs(t *testing.T) {
	sample := `Disk /dev/sda: 83886080 sectors, 40.0 GiB
Model: QEMU HARDDISK
Disk identifier (GUID): 0BDE4149-CF78-437A-9C1F-27667952AE45
Partition unique GUID: 317468C2-113E-49DA-9454-936C15513E8E
First sector: 444416 (at 217.0 MiB)
`
	diskGUID, partGUID := ParseSgdiskGUIDs(sample)
	if diskGUID != "0bde4149-cf78-437a-9c1f-27667952ae45" {
		t.Fatalf("unexpected diskGUID: %q", diskGUID)
	}
	if partGUID != "317468c2-113e-49da-9454-936c15513e8e" {
		t.Fatalf("unexpected partGUID: %q", partGUID)
	}

	d2, p2 := ParseSgdiskGUIDs("Disk identifier (GUID): invalid\nPartition unique GUID: short\n")
	if d2 != "" || p2 != "" {
		t.Fatalf("expected empty for invalid GUIDs, got %q / %q", d2, p2)
	}
}
