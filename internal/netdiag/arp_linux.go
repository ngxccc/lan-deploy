//go:build linux

package netdiag

import (
	"context"
	"os"
)

func readOSARPTable(_ context.Context) map[string]string {
	raw, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return map[string]string{}
	}
	return ParseLinuxProcARP(string(raw))
}
