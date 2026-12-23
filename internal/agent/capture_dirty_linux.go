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
	memInfoPath              = "/proc/meminfo"
)

// linuxMemInfoBytes parses MemTotal and MemAvailable (in bytes) from /proc/meminfo.
// Returns (0, 0) when /proc/meminfo is unavailable.
func linuxMemInfoBytes() (totalBytes, availableBytes uint64) {
	raw, err := os.ReadFile(memInfoPath)
	if err != nil {
		return 0, 0
	}
	return parseMemInfoBytes(string(raw))
}

func parseMemInfoBytes(content string) (totalBytes, availableBytes uint64) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				totalBytes = kb * 1024
			}
		case "MemAvailable:":
			if kb, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
				availableBytes = kb * 1024
			}
		}
		if totalBytes > 0 && availableBytes > 0 {
			break
		}
	}
	return totalBytes, availableBytes
}

// tuneCaptureDirtyWriteback temporarily caps Linux dirty page-cache thresholds during
// large SMB capture writes or D: deploy staging so write-back coalescing stays fast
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
