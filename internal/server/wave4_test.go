package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestSnapCacheInvalidatesOnNonQueueMutations(t *testing.T) {
	dir := t.TempDir()
	scanner := NewScanner(dir)
	q := NewQueueManager(QueueOptions{
		Scanner:       scanner,
		ServerIP:      "192.168.1.10",
		InterfaceName: "eth0",
	})
	q.SetServerNICOverride(&contract.ServerNetworkInfo{
		InterfaceName: "eth0",
		IP:            "192.168.1.10",
		SpeedMbps:     1000,
	})

	h := NewHTTPHandler(q, scanner, HTTPOptions{
		ServerIP:      "192.168.1.10",
		InterfaceName: "eth0",
		HTTPPort:      8080,
	})
	defer h.Close()

	// Initial snapshot caches rev 0.
	c1, err := h.getOrBuildCachedSnapshot(false)
	if err != nil {
		t.Fatalf("initial snapshot: %v", err)
	}
	if c1.snap.ServerIP != "192.168.1.10" {
		t.Fatalf("expected server IP 192.168.1.10, got %s", c1.snap.ServerIP)
	}

	// SetServerNetwork must bump globalRev and invalidate snapCache.
	h.SetServerNetwork("10.0.0.5", "ens3")
	c2, err := h.getOrBuildCachedSnapshot(false)
	if err != nil {
		t.Fatalf("snapshot after SetServerNetwork: %v", err)
	}
	if c2.rev <= c1.rev {
		t.Fatalf("expected rev to advance after SetServerNetwork: prev=%d cur=%d", c1.rev, c2.rev)
	}
	if c2.snap.ServerIP != "10.0.0.5" || c2.snap.InterfaceName != "ens3" {
		t.Fatalf("stale snapshot after SetServerNetwork: ip=%s iface=%s", c2.snap.ServerIP, c2.snap.InterfaceName)
	}

	// Non-queue WinAgent registration + notifyStateChange must invalidate snapCache even with 0 SSE clients.
	if _, err := h.winAgents.Register(contract.WinAgentRegistration{
		ID:       "pc-win-01",
		Hostname: "PC-WIN-01",
		IP:       "10.0.0.21",
	}); err != nil {
		t.Fatalf("register winagent: %v", err)
	}
	h.notifyStateChange()
	c3, err := h.getOrBuildCachedSnapshot(false)
	if err != nil {
		t.Fatalf("snapshot after WinAgent mutation: %v", err)
	}
	if c3.rev <= c2.rev {
		t.Fatalf("expected rev to advance after notifyStateChange: prev=%d cur=%d", c2.rev, c3.rev)
	}
	if len(c3.snap.WinAgents) != 1 || c3.snap.WinAgents[0].ID != "pc-win-01" {
		t.Fatalf("stale WinAgents in cached snapshot: %+v", c3.snap.WinAgents)
	}
}

func TestSSEClientDeltaAndRemovedIDs(t *testing.T) {
	dir := t.TempDir()
	scanner := NewScanner(dir)
	q := NewQueueManager(QueueOptions{
		Scanner:       scanner,
		ServerIP:      "192.168.1.10",
		InterfaceName: "eth0",
	})
	q.SetServerNICOverride(&contract.ServerNetworkInfo{
		InterfaceName: "eth0",
		IP:            "192.168.1.10",
		SpeedMbps:     1000,
	})

	h := NewHTTPHandler(q, scanner, HTTPOptions{
		ServerIP:      "192.168.1.10",
		InterfaceName: "eth0",
		HTTPPort:      8080,
	})
	defer h.Close()

	// Register 8 clients so a 1-client delta is significantly smaller than full snapshot.
	var targetID string
	for i := 0; i < 8; i++ {
		st := q.RegisterClient(contract.ClientRegistration{
			MAC:      fmt.Sprintf("00:11:22:33:44:%02x", i),
			IP:       fmt.Sprintf("192.168.1.%d", 100+i),
			Firmware: "uefi",
			Disks: []contract.DiskInfo{
				{Path: "/dev/nvme0n1", SizeBytes: 512 << 30, Model: "NVMe SSD"},
			},
		})
		if i == 3 {
			targetID = st.ID
		}
	}

	ch := make(chan []byte, 8)
	h.sseMu.Lock()
	h.sseClients[ch] = struct{}{}
	h.sseMu.Unlock()

	// Seed initial snapshot cache.
	initial, err := h.getOrBuildCachedSnapshot(true)
	if err != nil {
		t.Fatalf("initial snapshot: %v", err)
	}
	if !bytes.HasPrefix(initial.sseFrame, []byte("event: snapshot\ndata: ")) {
		t.Fatalf("expected initial frame to use event: snapshot, got prefix %q", string(initial.sseFrame[:32]))
	}
	if initial.snap.Rev == 0 {
		t.Fatalf("expected non-zero rev in initial snapshot")
	}

	// Mutate only 1 client's progress (triggers BroadcastSnapshot -> client_delta via subscription).
	if err := q.UpdateProgress(contract.ProgressUpdate{
		ClientID:        targetID,
		State:           contract.StateDeploying,
		ProgressPercent: 42,
		CurrentStep:     "Writing image",
		SpeedMBps:       110.5,
	}); err != nil {
		t.Fatalf("update progress: %v", err)
	}

	var frame []byte
	select {
	case frame = <-ch:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected SSE delta frame")
	}

	cur := h.snapCache.Load()
	if !bytes.HasPrefix(frame, []byte("event: client_delta\ndata: ")) {
		t.Fatalf("expected event: client_delta frame (prevRev=%d curRev=%d baseMatch=%v), got %q",
			initial.rev, cur.rev, initial.baseDigest == cur.baseDigest, string(frame[:minInt(len(frame), 80)]))
	}
	if len(frame) >= len(cur.sseFrame) {
		t.Fatalf("expected delta frame (%d B) < full snapshot frame (%d B)", len(frame), len(cur.sseFrame))
	}

	payload := bytes.TrimSuffix(bytes.TrimPrefix(frame, []byte("event: client_delta\ndata: ")), []byte("\n\n"))
	var delta contract.ClientDelta
	if err := json.Unmarshal(payload, &delta); err != nil {
		t.Fatalf("unmarshal client_delta: %v", err)
	}
	if delta.BaseRev != initial.rev {
		t.Fatalf("expected base_rev=%d, got %d", initial.rev, delta.BaseRev)
	}
	if delta.Rev != cur.rev || delta.Rev <= delta.BaseRev {
		t.Fatalf("expected rev=%d > base_rev=%d, got %d", cur.rev, delta.BaseRev, delta.Rev)
	}
	if len(delta.Clients) != 1 || delta.Clients[0].ID != targetID {
		t.Fatalf("expected only %s in delta, got %+v", targetID, delta.Clients)
	}
}

func TestWinAgentManagerWaitFreeSnapshotAndConcurrentMutations(t *testing.T) {
	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

	m := NewWinAgentManager(nil)
	m.nowFunc = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	for i := 0; i < 5; i++ {
		if _, err := m.Register(contract.WinAgentRegistration{
			ID:       fmt.Sprintf("win-%02d", i),
			Hostname: fmt.Sprintf("WIN-%02d", i),
			IP:       fmt.Sprintf("10.0.0.%d", 10+i),
		}); err != nil {
			t.Fatalf("register %d: %v", i, err)
		}
	}

	// Steady-state Snapshot calls must reuse the same immutable CoW slice backing array.
	a1, online1, busy1 := m.Snapshot()
	a2, online2, busy2 := m.Snapshot()
	if online1 != 5 || busy1 != 0 || online2 != 5 || busy2 != 0 {
		t.Fatalf("unexpected counts: (%d,%d) vs (%d,%d)", online1, busy1, online2, busy2)
	}
	if len(a1) == 0 || &a1[0] != &a2[0] {
		t.Fatalf("expected wait-free CoW snapshot to reuse slice backing array")
	}

	// Advance clock past winAgentOfflineAfter and ensure Snapshot transitions offline.
	clockMu.Lock()
	curTime = curTime.Add(winAgentOfflineAfter + 5*time.Second)
	clockMu.Unlock()
	a3, online3, _ := m.Snapshot()
	if online3 != 0 || a3[0].State != contract.WinAgentStateOffline {
		t.Fatalf("expected all agents offline after timeout, got online=%d state=%s", online3, a3[0].State)
	}

	// Concurrent Snapshot + mutations under -race.
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				id := fmt.Sprintf("win-%02d", (gid+i)%5)
				_, _ = m.Register(contract.WinAgentRegistration{
					ID:       id,
					Hostname: fmt.Sprintf("WIN-%02d", (gid+i)%5),
					IP:       "10.0.0.99",
				})
				_, _ = m.Poll(id)
				_, _ = m.ReportProgress(id, contract.WinAgentProgressUpdate{
					State:           "running",
					ProgressPercent: float64(i),
					CurrentStep:     "step",
				})
				_ = m.SaveLog(id, "log line")
			}
		}(g)
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				agents, _, _ := m.Snapshot()
				if len(agents) == 0 {
					t.Error("expected non-empty agents during concurrent mutations")
				}
			}
		}()
	}
	wg.Wait()
}
