//go:build !linux && !windows

package netdiag

import "context"

func readOSARPTable(_ context.Context) map[string]string {
	return map[string]string{}
}
