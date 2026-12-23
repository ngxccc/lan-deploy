package server

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestMachineStoreRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "machines.json")

	store, err := OpenMachineStore(path)
	if err != nil {
		t.Fatalf("OpenMachineStore missing file failed: %v", err)
	}

	// Reject invalid NetBIOS hostname
	if _, err := store.Set("AA:BB:CC:DD:EE:FF", contract.MachineIdentity{
		Label:           "Phòng 2 - Máy 01",
		DefaultHostname: "BAD_HOST_NAME_TOO_LONG",
	}); err == nil {
		t.Fatal("expected validation error for invalid NetBIOS hostname")
	}

	// Valid save
	saved, err := store.Set("AA:BB:CC:DD:EE:FF", contract.MachineIdentity{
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
	if err := store.Flush(); err != nil {
		t.Fatalf("Flush failed: %v", err)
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
	if _, err := reopened.Set("aa:bb:cc:dd:ee:ff", contract.MachineIdentity{}); err != nil {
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

func TestMachineStoreCoalescedFlushAndRace(t *testing.T) {
	var persistCount atomic.Int32
	var lastCount atomic.Int32
	store := NewMachineStore(func(m map[string]contract.MachineIdentity) error {
		persistCount.Add(1)
		lastCount.Store(int32(len(m)))
		return nil
	})
	store.debounceInterval = 80 * time.Millisecond

	const workers = 10
	const perWorker = 5
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				mac := fmt.Sprintf("aa:bb:cc:dd:%02x:%02x", w, i)
				if _, err := store.Set(mac, contract.MachineIdentity{
					Label: fmt.Sprintf("Lab-%d-%d", w, i),
				}); err != nil {
					t.Errorf("Set(%s) failed: %v", mac, err)
				}
				_, _ = store.Get(mac)
				_ = store.List()
			}
		}()
	}
	wg.Wait()

	if err := store.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	gotPersists := persistCount.Load()
	if gotPersists == 0 {
		t.Fatalf("expected at least 1 persist after Close()")
	}
	if gotPersists >= workers*perWorker {
		t.Fatalf("expected writes to coalesce (< %d), got %d persists", workers*perWorker, gotPersists)
	}
	if got := lastCount.Load(); got != workers*perWorker {
		t.Fatalf("expected final snapshot to contain %d machines, got %d", workers*perWorker, got)
	}
}
