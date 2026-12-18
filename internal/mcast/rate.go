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
	tokens      float64
	last        time.Time
}

func computeBurst(bytesPerSec float64) float64 {
	// Burst of ~32 KiB (or 20ms worth, whichever is larger, capped at 256 KiB)
	// keeps packet spacing smooth without excessive timer syscalls.
	burst := bytesPerSec * 0.02
	if burst < 32*1024 {
		burst = 32 * 1024
	}
	if burst > 256*1024 {
		burst = 256 * 1024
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
		tokens:      burst,
		last:        time.Now(),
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
	burst := computeBurst(bps)
	r.bytesPerSec = bps
	r.burst = burst
	if r.tokens > burst {
		r.tokens = burst
	}
	if r.last.IsZero() {
		r.last = time.Now()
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

// Wait blocks until n bytes may be sent or ctx is canceled.
func (r *RateLimiter) Wait(ctx context.Context, n int) error {
	if r == nil || n <= 0 {
		return nil
	}
	r.mu.Lock()
	if r.bytesPerSec <= 0 {
		r.mu.Unlock()
		return nil
	}
	now := time.Now()
	elapsed := now.Sub(r.last).Seconds()
	r.last = now
	if elapsed > 0 {
		r.tokens += elapsed * r.bytesPerSec
		if r.tokens > r.burst {
			r.tokens = r.burst
		}
	}
	r.tokens -= float64(n)
	if r.tokens >= 0 {
		r.mu.Unlock()
		return nil
	}
	waitSec := (-r.tokens) / r.bytesPerSec
	r.mu.Unlock()

	waitDur := time.Duration(waitSec * float64(time.Second))
	if waitDur < time.Millisecond {
		waitDur = time.Millisecond
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		r.mu.Lock()
		now = time.Now()
		r.tokens += now.Sub(r.last).Seconds() * r.bytesPerSec
		if r.tokens > r.burst {
			r.tokens = r.burst
		}
		r.last = now
		r.mu.Unlock()
		return nil
	}
}
