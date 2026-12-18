package mcast

import (
	"context"
	"time"
)

// RateLimiter paces outbound UDP payloads smoothly using a token bucket so
// multicast bursts do not overflow switch or client kernel receive buffers.
type RateLimiter struct {
	bytesPerSec float64
	burst       float64
	tokens      float64
	last        time.Time
}

// NewRateLimiter creates a token-bucket pacer for bytesPerSec.
// When bytesPerSec <= 0, Wait is a no-op.
func NewRateLimiter(bytesPerSec int64) *RateLimiter {
	if bytesPerSec <= 0 {
		return &RateLimiter{}
	}
	// Burst of ~32 KiB (or 20ms worth, whichever is larger, capped at 256 KiB)
	// keeps packet spacing smooth without excessive timer syscalls.
	burst := float64(bytesPerSec) * 0.02
	if burst < 32*1024 {
		burst = 32 * 1024
	}
	if burst > 256*1024 {
		burst = 256 * 1024
	}
	return &RateLimiter{
		bytesPerSec: float64(bytesPerSec),
		burst:       burst,
		tokens:      burst,
		last:        time.Now(),
	}
}

// Wait blocks until n bytes may be sent or ctx is canceled.
func (r *RateLimiter) Wait(ctx context.Context, n int) error {
	if r == nil || r.bytesPerSec <= 0 || n <= 0 {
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
		return nil
	}
	waitSec := (-r.tokens) / r.bytesPerSec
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
		now = time.Now()
		r.tokens += now.Sub(r.last).Seconds() * r.bytesPerSec
		if r.tokens > r.burst {
			r.tokens = r.burst
		}
		r.last = now
		return nil
	}
}
