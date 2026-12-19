//go:build windows

package netdiag

import (
	"context"
	"os/exec"
	"time"
)

func readOSARPTable(ctx context.Context) map[string]string {
	aCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(aCtx, "arp", "-a").CombinedOutput()
	if err != nil {
		return map[string]string{}
	}
	return ParseWindowsARPOutput(string(out))
}
