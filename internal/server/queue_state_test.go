package server

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/mcast"
)

func TestWaveStateLifecycleTransitions(t *testing.T) {
	w := newWaveState()
	if w.isActive() || w.hasActiveClients() {
		t.Fatalf("new waveState must be idle")
	}

	id1 := w.nextID()
	if id1 != "wave-1" {
		t.Fatalf("first wave ID = %q, want wave-1", id1)
	}

	canceled := false
	w.begin(&activeMulticastWave{
		id:        id1,
		imageName: "win11.img",
		portBase:  9000,
		clients:   map[string]bool{"c1": true, "c2": true},
		cancel:    func() { canceled = true },
	})
	w.assignTask("c1", &contract.MulticastTask{SessionID: id1})
	w.assignTask("c2", &contract.MulticastTask{SessionID: id1})

	if !w.isActive() || !w.hasClient("c1") || w.taskFor("c2") == nil {
		t.Fatalf("waveState should report active with c1 and c2")
	}

	if !w.updateStats(id1, mcast.SenderStats{SpeedMBps: 112.5}) {
		t.Fatalf("updateStats should accept matching sessionID")
	}
	if w.updateStats("wrong-wave", mcast.SenderStats{SpeedMBps: 1}) {
		t.Fatalf("updateStats should reject mismatched sessionID")
	}
	if w.active.stats.SpeedMBps != 112.5 {
		t.Fatalf("SpeedMBps = %v, want 112.5", w.active.stats.SpeedMBps)
	}

	w.detachClient("c1")
	if w.hasClient("c1") || w.taskFor("c1") != nil {
		t.Fatalf("detachClient should remove client from wave and task map")
	}

	if !w.finish(id1, errors.New("udp send err")) {
		t.Fatalf("finish should match active session")
	}
	if !canceled || w.isActive() || w.lastErr != "udp send err" {
		t.Fatalf("finish state mismatch: canceled=%v active=%v lastErr=%q", canceled, w.isActive(), w.lastErr)
	}

	// CancelAll path
	canceled2 := false
	id2 := w.nextID()
	w.begin(&activeMulticastWave{
		id:      id2,
		clients: map[string]bool{"c3": true},
		cancel:  func() { canceled2 = true },
	})
	w.assignTask("c3", &contract.MulticastTask{SessionID: id2})
	wasActive, cancelFn, ids := w.cancelAll()
	if !wasActive || cancelFn == nil || len(ids) != 1 || ids[0] != "c3" {
		t.Fatalf("cancelAll returned unexpected values: wasActive=%v ids=%v", wasActive, ids)
	}
	cancelFn()
	if !canceled2 || w.isActive() || w.taskFor("c3") != nil || w.lastErr != "" {
		t.Fatalf("cancelAll did not clean up waveState")
	}
}

func TestProbeSchedulerSerializationAndExpiry(t *testing.T) {
	var p probeScheduler
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)

	p.enqueueHTTP("c1")
	p.enqueueHTTP("c1") // dedup
	p.enqueueHTTP("c2")
	if len(p.queue) != 2 {
		t.Fatalf("queue len = %d, want 2", len(p.queue))
	}

	// c1 claims the single HTTP probe slot; c2 must wait.
	probeID, ok := p.claimNextHTTP("c1", now)
	if !ok || probeID != "http-probe-1" {
		t.Fatalf("claimNextHTTP(c1) = (%q, %v)", probeID, ok)
	}
	if _, ok := p.claimNextHTTP("c2", now); ok {
		t.Fatalf("c2 should not claim HTTP probe while c1 is active")
	}

	// Before timeout, c1 stays active.
	p.expireStaleHTTP(now.Add(5*time.Second), 20*time.Second, func(string) bool { return true })
	if p.activeHTTPClient != "c1" {
		t.Fatalf("c1 expired too early")
	}

	// After timeout, c1 expires and c2 can claim.
	p.expireStaleHTTP(now.Add(25*time.Second), 20*time.Second, func(string) bool { return true })
	if p.activeHTTPClient != "" {
		t.Fatalf("stale c1 should have been cleared")
	}
	probeID2, ok := p.claimNextHTTP("c2", now.Add(25*time.Second))
	if !ok || probeID2 != "http-probe-2" {
		t.Fatalf("claimNextHTTP(c2) = (%q, %v)", probeID2, ok)
	}
	p.completeHTTP("c2")
	if p.activeHTTPClient != "" {
		t.Fatalf("completeHTTP should clear active slot")
	}

	// Multicast probe dispatch-once and completion signaling.
	doneCh := make(chan struct{})
	mcID := p.nextMulticastProbeID()
	p.activeMC = &activeMulticastProbe{
		id:         mcID,
		groupAddr:  "239.255.42.1",
		portBase:   9100,
		clients:    map[string]bool{"c1": true, "c2": true},
		dispatched: map[string]bool{},
		results:    map[string]contract.MulticastProbeClientResult{},
		allDoneCh:  doneCh,
	}
	dir := p.dispatchMCIfPending("c1", "192.168.1.10")
	if dir == nil || dir.ProbeID != mcID {
		t.Fatalf("expected multicast directive for c1, got %+v", dir)
	}
	if dup := p.dispatchMCIfPending("c1", "192.168.1.10"); dup != nil {
		t.Fatalf("second dispatch for c1 must be nil, got %+v", dup)
	}
	if !p.recordMCResult("c1", contract.MulticastProbeClientResult{ProbeID: mcID, PacketsReceived: 10}) {
		t.Fatalf("recordMCResult(c1) failed")
	}
	select {
	case <-doneCh:
		t.Fatalf("allDoneCh closed before c2 reported")
	default:
	}
	if !p.recordMCResult("c2", contract.MulticastProbeClientResult{ProbeID: mcID, PacketsReceived: 10}) {
		t.Fatalf("recordMCResult(c2) failed")
	}
	select {
	case <-doneCh:
	default:
		t.Fatalf("allDoneCh should be closed after all clients reported")
	}
	_ = fmt.Sprint(context.Background())
}
