package server

import (
	"os"
	"path/filepath"
	"testing"

	"lan-deploy/internal/protocol"
)

func TestMachineStoreRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "machines.json")

	store, err := OpenMachineStore(path)
	if err != nil {
		t.Fatalf("OpenMachineStore missing file failed: %v", err)
	}

	// Reject invalid NetBIOS hostname
	if _, err := store.Set("AA:BB:CC:DD:EE:FF", protocol.MachineIdentity{
		Label:           "Phòng 2 - Máy 01",
		DefaultHostname: "BAD_HOST_NAME_TOO_LONG",
	}); err == nil {
		t.Fatal("expected validation error for invalid NetBIOS hostname")
	}

	// Valid save
	saved, err := store.Set("AA:BB:CC:DD:EE:FF", protocol.MachineIdentity{
		Label:           "Phòng 2 - Máy 01",
		DefaultHostname: "P2-M01",
		Notes:           "Đã thay SSD NVMe",
	})
	if err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	if saved.Label != "Phòng 2 - Máy 01" || saved.DefaultHostname != "P2-M01" || saved.UpdatedAt.IsZero() {
		t.Fatalf("unexpected saved identity: %+v", saved)
	}

	// Re-open from disk and verify canonical MAC lookup
	reopened, err := OpenMachineStore(path)
	if err != nil {
		t.Fatalf("OpenMachineStore reload failed: %v", err)
	}
	got, ok := reopened.Get("aa-bb-cc-dd-ee-ff")
	if !ok {
		t.Fatal("expected machine identity after reload")
	}
	if got.Label != "Phòng 2 - Máy 01" || got.DefaultHostname != "P2-M01" || got.Notes != "Đã thay SSD NVMe" {
		t.Fatalf("unexpected reloaded identity: %+v", got)
	}

	// Clearing all fields deletes the record
	if _, err := reopened.Set("aa:bb:cc:dd:ee:ff", protocol.MachineIdentity{}); err != nil {
		t.Fatalf("clear identity failed: %v", err)
	}
	if _, ok := reopened.Get("aa-bb-cc-dd-ee-ff"); ok {
		t.Fatal("expected record to be removed after clearing fields")
	}

	// Corrupt file leaves disk intact and returns error
	if err := os.WriteFile(path, []byte("{broken json"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if _, err := OpenMachineStore(path); err == nil {
		t.Fatal("expected error for corrupt machines.json")
	}
}
