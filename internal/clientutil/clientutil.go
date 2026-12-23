package clientutil

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math/big"
	"os"
	"time"
)

// JitterDuration applies ±25% cryptographic jitter to d to break synchronized polling storms.
func JitterDuration(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	halfSpread := d / 4
	if halfSpread <= 0 {
		return d
	}
	maxSpan := 2*halfSpread + 1
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxSpan)))
	if err != nil {
		return d
	}
	return d - halfSpread + time.Duration(n.Int64())
}

// SleepWithContext blocks for duration d or returns early if ctx is cancelled.
func SleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// FileSHA256 computes the lowercase hex-encoded SHA-256 digest of the file at path.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
