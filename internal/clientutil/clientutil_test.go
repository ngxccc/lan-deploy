package clientutil

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestJitterDurationBounds(t *testing.T) {
	base := 4 * time.Second
	for i := 0; i < 64; i++ {
		got := JitterDuration(base)
		if got < 3*time.Second || got > 5*time.Second {
			t.Fatalf("JitterDuration(%v) = %v, outside [3s, 5s]", base, got)
		}
	}
}

func TestSleepWithContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := SleepWithContext(ctx, time.Second); err == nil {
		t.Fatal("expected context cancellation error")
	}
}

func TestFileSHA256(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := FileSHA256(p)
	if err != nil {
		t.Fatalf("FileSHA256: %v", err)
	}
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
