package server

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestBroadcastSnapshotSkipsWhenNoSSEClientsAndCoalescesBursts(t *testing.T) {
	dir := t.TempDir()
	scanner := NewScanner(dir)
	q := NewQueueManager(QueueOptions{
		Scanner:       scanner,
		ServerIP:      "127.0.0.1",
		InterfaceName: "lo",
	})
	q.SetServerNICOverride(&contract.ServerNetworkInfo{
		InterfaceName: "lo",
		IP:            "127.0.0.1",
		SpeedMbps:     1000,
	})

	var buildCalls int64
	h := NewHTTPHandler(q, scanner, HTTPOptions{
		ServerIP:      "127.0.0.1",
		InterfaceName: "lo",
		HTTPPort:      8080,
		PXEActive: func() bool {
			atomic.AddInt64(&buildCalls, 1)
			return true
		},
	})
	defer h.Close()

	// With zero SSE subscribers, BroadcastSnapshot must short-circuit without building snapshots.
	for i := 0; i < 10; i++ {
		h.BroadcastSnapshot()
	}
	if got := atomic.LoadInt64(&buildCalls); got != 0 {
		t.Fatalf("expected 0 snapshot builds with no SSE clients, got %d", got)
	}

	// Register an SSE listener and verify leading + trailing coalescing under a burst.
	ch := make(chan []byte, 32)
	h.sseMu.Lock()
	h.sseMinInterval = 40 * time.Millisecond
	h.sseClients[ch] = struct{}{}
	h.sseMu.Unlock()

	for i := 0; i < 20; i++ {
		h.BroadcastSnapshot()
	}
	// Leading edge should have delivered immediately.
	select {
	case <-ch:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected immediate leading-edge SSE snapshot")
	}

	// Wait for the single trailing-edge flush.
	select {
	case <-ch:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("expected trailing-edge coalesced SSE snapshot")
	}

	// Ensure no storm of 20 builds occurred.
	time.Sleep(60 * time.Millisecond)
	if got := atomic.LoadInt64(&buildCalls); got > 3 {
		t.Fatalf("expected coalesced burst to build <= 3 snapshots, got %d", got)
	}
}

func TestScannerFindImageFastPathAndCaseFallback(t *testing.T) {
	dir := t.TempDir()
	imagesDir := filepath.Join(dir, "data", "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}
	wimPath := filepath.Join(imagesDir, "Win11_Lab.wim")
	if err := os.WriteFile(wimPath, []byte("wim-bytes"), 0o644); err != nil {
		t.Fatalf("write wim: %v", err)
	}
	tbiPath := filepath.Join(imagesDir, "Backup.tbi")
	if err := os.WriteFile(tbiPath, []byte("tbi-bytes"), 0o644); err != nil {
		t.Fatalf("write tbi: %v", err)
	}

	s := NewScanner(dir)

	// Exact-name fast-path (.wim -> ready).
	img, ok := s.FindImage("Win11_Lab.wim")
	if !ok || img.Name != "Win11_Lab.wim" || img.Engine != contract.EngineWimlib || !img.EngineReady || img.SizeBytes != 9 {
		t.Fatalf("unexpected exact wim lookup: ok=%v img=%+v", ok, img)
	}

	// Exact-name fast-path (.tbi -> not ready until imagel plugin exists).
	tbi, ok := s.FindImage("Backup.tbi")
	if !ok || tbi.Engine != contract.EngineTeraByte || tbi.EngineReady {
		t.Fatalf("unexpected exact tbi lookup without plugin: ok=%v img=%+v", ok, tbi)
	}

	// Case-insensitive fallback when exact filename differs in case.
	ci, ok := s.FindImage("win11_lab.wim")
	if !ok || ci.Name != "Win11_Lab.wim" {
		t.Fatalf("expected case-insensitive fallback match, got ok=%v img=%+v", ok, ci)
	}

	// Traversal path must not match.
	if _, ok := s.FindImage("../images/Win11_Lab.wim"); ok {
		t.Fatal("expected path traversal image lookup to fail")
	}
}

func TestQueueSnapshotAndPollClientConcurrentRaceSafety(t *testing.T) {
	dir := t.TempDir()
	imagesDir := filepath.Join(dir, "data", "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "lab.wim"), []byte("payload"), 0o644); err != nil {
		t.Fatalf("write image: %v", err)
	}

	cfg := contract.DefaultDeployConfig()
	cfg.ImageName = "lab.wim"
	cfg.Engine = contract.EngineWimlib
	store := NewConfigStore(contract.DHCPModeProxy, cfg, nil)

	q := NewQueueManager(QueueOptions{
		ConfigStore:   store,
		Scanner:       NewScanner(dir),
		ServerIP:      "127.0.0.1",
		InterfaceName: "lo",
	})
	q.SetServerNICOverride(&contract.ServerNetworkInfo{
		InterfaceName: "lo",
		IP:            "127.0.0.1",
		SpeedMbps:     1000,
	})

	client := q.RegisterClient(contract.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:01",
		IP:       "127.0.0.2",
		Firmware: contract.FirmwareUEFI,
	})

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_ = q.Snapshot("127.0.0.1", "lo", 8080, true)
				_, _ = q.PollClient(client.ID, "http://127.0.0.1:8080")
				_ = q.TriggerAllNetProbes()
			}
		}()
	}
	wg.Wait()
}
