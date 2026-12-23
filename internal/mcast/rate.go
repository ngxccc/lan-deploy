package mcast

import (
	"context"
	"sync"
	"time"
)

// RateLimiter paces outbound UDP payloads smoothly using a token bucket so
// multicast bursts do not overflow switch or client kernel receive buffers.
// It supports live dynamic rate updates for AIMD congestion control.
type RateLimiter struct {
	mu          sync.Mutex
	bytesPerSec float64
	burst       float64
	next        time.Time
}

const (
	minPacingBurstBytes = 8 * DefaultChunkSize  // ~11 KiB
	maxPacingBurstBytes = 16 * DefaultChunkSize // ~22 KiB; keeps bursts well below a single 175 KiB block for legacy NIC RX rings
	minBatchWaitDur     = time.Millisecond
)

func computeBurst(bytesPerSec float64) float64 {
	// Burst of ~1ms worth of traffic, clamped to [11 KiB, 22 KiB], so Gigabit pacing
	// never dumps an entire 128-packet block back-to-back into legacy NICs.
	burst := bytesPerSec * 0.001
	if burst < minPacingBurstBytes {
		burst = minPacingBurstBytes
	}
	if burst > maxPacingBurstBytes {
		burst = maxPacingBurstBytes
	}
	return burst
}

// NewRateLimiter creates a token-bucket pacer for bytesPerSec.
// When bytesPerSec <= 0, Wait is a no-op.
func NewRateLimiter(bytesPerSec int64) *RateLimiter {
	if bytesPerSec <= 0 {
		return &RateLimiter{}
	}
	bps := float64(bytesPerSec)
	burst := computeBurst(bps)
	return &RateLimiter{
		bytesPerSec: bps,
		burst:       burst,
		next:        time.Now(),
	}
}

// SetRate dynamically adjusts the pacing rate in bytes/sec (used by AIMD).
func (r *RateLimiter) SetRate(bytesPerSec int64) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if bytesPerSec <= 0 {
		r.bytesPerSec = 0
		return
	}
	bps := float64(bytesPerSec)
	r.bytesPerSec = bps
	r.burst = computeBurst(bps)
	if r.next.IsZero() {
		r.next = time.Now()
	}
}

// BytesPerSec returns the current configured pacing rate in bytes/sec.
func (r *RateLimiter) BytesPerSec() int64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return int64(r.bytesPerSec)
}

var rateTimerPool = sync.Pool{
	New: func() any {
		t := time.NewTimer(time.Hour)
		if !t.Stop() {
			select {
			case <-t.C:
			default:
			}
		}
		return t
	},
}

func acquireRateTimer(d time.Duration) *time.Timer {
	t, ok := rateTimerPool.Get().(*time.Timer)
	if !ok || t == nil {
		return time.NewTimer(d)
	}
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
	return t
}

func releaseRateTimer(t *time.Timer) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	rateTimerPool.Put(t)
}

// Wait blocks until n bytes may be sent or ctx is canceled.
func (r *RateLimiter) Wait(ctx context.Context, n int) error {
	if r == nil || n <= 0 {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}

	r.mu.Lock()
	if r.bytesPerSec <= 0 {
		r.mu.Unlock()
		return nil
	}
	now := time.Now()
	maxBurstDur := time.Duration((r.burst / r.bytesPerSec) * float64(time.Second))
	if r.next.IsZero() || r.next.Before(now.Add(-maxBurstDur)) {
		r.next = now.Add(-maxBurstDur)
	}
	pktDur := time.Duration((float64(n) / r.bytesPerSec) * float64(time.Second))
	r.next = r.next.Add(pktDur)
	waitDur := r.next.Sub(now)
	r.mu.Unlock()

	if waitDur < minBatchWaitDur {
		return nil
	}

	timer := acquireRateTimer(waitDur)
	defer releaseRateTimer(timer)

	if ctx == nil {
		<-timer.C
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
