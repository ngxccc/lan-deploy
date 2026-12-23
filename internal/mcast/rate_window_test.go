package mcast

import (
	"testing"
	"time"
)

func TestRateController_RTTAndBBRBackoffProbe(t *testing.T) {
	cfg := SenderConfig{
		AdaptiveBitrate: true,
		AckTimeout:      100 * time.Millisecond,
		FECParity:       4,
	}
	fec := newFECController(cfg.FECParity)
	rc := newRateController(cfg, 80_000_000, 10_000_000, 110_000_000, fec)

	now := time.Now()
	rc.RecordRTT(10*time.Millisecond, now)
	if got := rc.AckTimeout(); got < 35*time.Millisecond || got > 250*time.Millisecond {
		t.Fatalf("unexpected clamped ackTimeout: %v", got)
	}

	// Four clean low-RTT blocks should trigger BBR probe upward.
	var last blockControlOutcome
	for i := 0; i < 4; i++ {
		last = rc.OnBlockComplete(1024*1024, 128, 4, 0, false, 10*time.Millisecond, 10*time.Millisecond, true)
	}
	if !last.RateChanged || last.NewRate <= 80_000_000 {
		t.Fatalf("expected BBR probe increase after 4 clean blocks, got %+v", last)
	}

	// High retransmit (>5%) must back off rate.
	beforeBackoff := rc.CurRateBytes()
	bo := rc.OnBlockComplete(1024*1024, 128, 4, 16, false, 20*time.Millisecond, 12*time.Millisecond, true)
	if !bo.RateChanged || bo.NewRate >= beforeBackoff || !bo.BackoffLog {
		t.Fatalf("expected BBR backoff on >5%% retransmit, got %+v (before=%d)", bo, beforeBackoff)
	}
}

func TestWaveWindow_W2HeadAndTailAckNack(t *testing.T) {
	win := newWaveWindow(2, 128, 4)
	now := time.Now()

	b0 := win.Push(0, 0, 4096, 1024, 0, true, 0x1111, now, 4)
	b0.endSentAt = now
	b1 := win.Push(1, 1, 4096, 1024, 0, true, 0x2222, now, 4)
	b1.endSentAt = now

	if win.Head() != b0 || win.Tail() != b1 {
		t.Fatalf("expected head=b0 tail=b1")
	}

	// NACK for tail block (N+1) must be recorded without disturbing head (N).
	mask := []byte{0b00000101}
	if !win.RecordNack(1, 0, mask) {
		t.Fatal("expected RecordNack to match tail block 1")
	}
	if !hasBit(b1.missingMask, 0) || !hasBit(b1.missingMask, 2) {
		t.Fatalf("expected tail missingMask bits 0 and 2 set, got %08b", b1.missingMask[0])
	}
	if anyBitSet(b0.missingMask[:1]) {
		t.Fatalf("expected head missingMask untouched")
	}

	// ACK for head block records RTT once and increments ackedCount once per peer.
	rtt, gotRTT, matched := win.RecordAck(0, 0, now.Add(5*time.Millisecond))
	if !matched || !gotRTT || rtt != 5*time.Millisecond {
		t.Fatalf("unexpected RecordAck result: rtt=%v gotRTT=%v matched=%v", rtt, gotRTT, matched)
	}
	if b0.ackedCount != 1 {
		t.Fatalf("expected ackedCount=1, got %d", b0.ackedCount)
	}
	// Duplicate ACK from same peer must not double-count.
	_, gotRTT2, _ := win.RecordAck(0, 0, now.Add(9*time.Millisecond))
	if gotRTT2 || b0.ackedCount != 1 {
		t.Fatalf("duplicate ACK should not re-record RTT or increment ackedCount")
	}

	win.PopHead()
	if win.Head() != b1 || win.Tail() != nil || win.Count() != 1 {
		t.Fatalf("unexpected window state after PopHead: count=%d", win.Count())
	}
}
