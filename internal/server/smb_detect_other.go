//go:build !windows

package server

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

func listLocalSMBShares() []LocalSMBShare {
	shares, _ := listLocalSMBSharesWithErr()
	return shares
}

func listLocalSMBSharesWithErr() ([]LocalSMBShare, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	var shares []LocalSMBShare
	var timedOut bool

	if raw, err := os.ReadFile("/etc/samba/smb.conf"); err == nil {
		shares = append(shares, ParseSambaConfShares(string(raw))...)
	}
	if out, err := exec.CommandContext(ctx, "testparm", "-s", "--suppress-prompt").Output(); err == nil {
		shares = append(shares, ParseSambaConfShares(string(out))...)
	} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		timedOut = true
	}
	if out, err := exec.CommandContext(ctx, "net", "usershare", "info", "--long").Output(); err == nil {
		shares = append(shares, ParseNetUsershareInfo(string(out))...)
	} else if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		timedOut = true
	}

	deduped := dedupeLocalSMBShares(shares)
	if len(deduped) == 0 && timedOut {
		return nil, context.DeadlineExceeded
	}
	return deduped, nil
}
