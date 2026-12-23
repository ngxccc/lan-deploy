package mcast

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRateLimiterThroughputCeiling(t *testing.T) {
	const targetBytesPerSec = 100 * 1024 * 1024 // 100 MiB/s
	const totalBytes = 10 * 1024 * 1024         // 10 MiB payload
	const chunkSize = DefaultChunkSize

	rl := NewRateLimiter(targetBytesPerSec)
	ctx := context.Background()

	start := time.Now()
	sent := 0
	for sent < totalBytes {
		n := chunkSize
		if totalBytes-sent < n {
			n = totalBytes - sent
		}
		if err := rl.Wait(ctx, n); err != nil {
			t.Fatalf("Wait returned unexpected error: %v", err)
		}
		sent += n
	}
	elapsed := time.Since(start)
	if elapsed <= 0 {
		t.Fatal("expected positive elapsed duration")
	}
	mbps := (float64(sent) / (1024 * 1024)) / elapsed.Seconds()
	if mbps < 70.0 {
		t.Fatalf("effective pacing at 100 MB/s was %.2f MB/s, want >= 70 MB/s (elapsed=%v)", mbps, elapsed)
	}

	// Verify context cancellation aborts Wait promptly.
	cancelCtx, cancel := context.WithCancel(context.Background())
	slow := NewRateLimiter(100) // 100 B/s so Wait would block for seconds
	errCh := make(chan error, 1)
	go func() {
		errCh <- slow.Wait(cancelCtx, 20000)
	}()
	time.Sleep(15 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait did not respect context cancellation")
	}
}
