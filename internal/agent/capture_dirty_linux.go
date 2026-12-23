//go:build linux

package agent

import (
	"os"
	"strconv"
	"strings"
)

const (
	dirtyBytesPath           = "/proc/sys/vm/dirty_bytes"
	dirtyBackgroundBytesPath = "/proc/sys/vm/dirty_background_bytes"
)

// tuneCaptureDirtyWriteback temporarily caps Linux dirty page-cache thresholds during
// large SMB capture writes so write-back coalescing (without cache=none) stays fast
// while preventing OOM on 2–4 GiB diskless PXE initramfs clients.
// Best-effort: silently no-ops when unprivileged or /proc/sys/vm is read-only.
func tuneCaptureDirtyWriteback(ramBytes uint64) func() {
	var dirtyLimit, bgLimit uint64
	if ramBytes > 0 && ramBytes <= midRAMThresholdBytes {
		dirtyLimit = 64 * 1024 * 1024
		bgLimit = 16 * 1024 * 1024
	} else {
		dirtyLimit = 128 * 1024 * 1024
		bgLimit = 32 * 1024 * 1024
	}

	origDirty, errD := os.ReadFile(dirtyBytesPath)
	origBG, errBG := os.ReadFile(dirtyBackgroundBytesPath)
	if errD != nil || errBG != nil {
		return func() {}
	}
	if err := os.WriteFile(dirtyBackgroundBytesPath, []byte(strconv.FormatUint(bgLimit, 10)+"\n"), 0o644); err != nil {
		return func() {}
	}
	if err := os.WriteFile(dirtyBytesPath, []byte(strconv.FormatUint(dirtyLimit, 10)+"\n"), 0o644); err != nil {
		_ = os.WriteFile(dirtyBackgroundBytesPath, origBG, 0o644)
		return func() {}
	}

	prevDirty := strings.TrimSpace(string(origDirty))
	prevBG := strings.TrimSpace(string(origBG))
	return func() {
		if prevDirty != "" {
			_ = os.WriteFile(dirtyBytesPath, []byte(prevDirty+"\n"), 0o644)
		}
		if prevBG != "" {
			_ = os.WriteFile(dirtyBackgroundBytesPath, []byte(prevBG+"\n"), 0o644)
		}
	}
}
