package server

import (
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestDualResourceControllerCollapseAndRecovery(t *testing.T) {
	var ctrl dualResourceController
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	// Baseline: 1 active client sustaining 100 MB/s sets peakAtActive=1.
	ctrl.observe(t0, 1, 1, 100.0, 4)
	if ctrl.effectiveMax != 4 {
		t.Fatalf("expected initial effectiveMax=4, got %d", ctrl.effectiveMax)
	}
	if ctrl.peakAtActive != 1 {
		t.Fatalf("expected peakAtActive=1, got %d", ctrl.peakAtActive)
	}

	// Ramp to 3 active clients; aggregate throughput collapses to 40 MB/s (< 72% of 100 MB/s).
	for i := 1; i <= 10; i++ {
		ctrl.observe(t0.Add(time.Duration(i)*time.Second), 3, 3, 40.0, 4)
	}
	if !ctrl.collapsed {
		t.Fatalf("expected HDD collapse detector to trigger")
	}
	if ctrl.effectiveMax != 2 {
		t.Fatalf("expected effectiveMax reduced to active-1=2, got %d", ctrl.effectiveMax)
	}

	throttled, reason := ctrl.shouldThrottle(t0.Add(11*time.Second), 2, 4, true)
	if !throttled || reason == "" {
		t.Fatalf("expected throttle when active=2 >= effectiveMax=2, got throttled=%v reason=%q", throttled, reason)
	}

	// Anti-starvation floor: active=0 must never be throttled.
	throttled, _ = ctrl.shouldThrottle(t0.Add(11*time.Second), 0, 4, true)
	if throttled {
		t.Fatalf("expected hard floor active=0 never throttled")
	}

	// After 20s of stable throughput above collapse threshold, recover +1.
	for i := 11; i <= 35; i++ {
		ctrl.observe(t0.Add(time.Duration(i)*time.Second), 2, 2, 85.0, 4)
	}
	if ctrl.effectiveMax != 3 {
		t.Fatalf("expected effectiveMax recovered to 3 after 20s stability, got %d", ctrl.effectiveMax)
	}
}

func TestDualResourceControllerZeroMBpsFormatPhaseNoTrigger(t *testing.T) {
	var ctrl dualResourceController
	t0 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

	ctrl.observe(t0, 1, 1, 100.0, 4)
	// Simulate 3 clients in 0 MB/s disk-format phase.
	for i := 1; i <= 10; i++ {
		ctrl.observe(t0.Add(time.Duration(i)*time.Second), 3, 0, 0, 4)
	}
	if ctrl.collapsed {
		t.Fatalf("0 MB/s format phase must not trigger HDD collapse")
	}
	if ctrl.effectiveMax != 4 {
		t.Fatalf("expected effectiveMax to remain 4, got %d", ctrl.effectiveMax)
	}
}

func TestQueueAdmissionNICThrottle(t *testing.T) {
	cfg := contract.DefaultDeployConfig()
	cfg.NetworkAutoTune = true
	cfg.MaxConcurrency = 4
	cfg.MulticastEnabled = false
	cfg.ImageName = "win.wim"

	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeStandalone, cfg, nil),
	})
	q.mu.Lock()
	q.serverNICOverride = &contract.ServerNetworkInfo{
		LinkUp:    true,
		SpeedMbps: 1000, // 125 MB/s
	}
	started := time.Now().Add(-10 * time.Second)
	q.clients["c1"] = &contract.ClientStatus{
		ID:        "c1",
		State:     contract.StateDeploying,
		SpeedMBps: 110.0, // 88% utilization >= high threshold
		StartedAt: &started,
	}
	throttled, reason := q.shouldThrottleUnicastLocked(cfg, 1)
	q.mu.Unlock()

	if !throttled {
		t.Fatalf("expected NIC throttle at 88%% link utilization")
	}
	if reason == "" {
		t.Fatalf("expected non-empty throttle reason")
	}
}

func TestQueueAdmissionAntiStarvationFloor(t *testing.T) {
	cfg := contract.DefaultDeployConfig()
	cfg.NetworkAutoTune = true
	cfg.MaxConcurrency = 4
	cfg.MulticastEnabled = false

	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(contract.DHCPModeStandalone, cfg, nil),
	})
	q.mu.Lock()
	q.admission.effectiveMax = 1
	q.admission.lastAdmitAt = time.Now()
	throttled, _ := q.shouldThrottleUnicastLocked(cfg, 0)
	q.mu.Unlock()

	if throttled {
		t.Fatalf("expected active=0 never to be throttled (anti-starvation floor)")
	}
}
