//go:build linux || darwin || freebsd

package postinstall

import (
	"fmt"
	"syscall"
)

// defaultGetFreeDiskSpace returns available bytes on the filesystem containing path.
func defaultGetFreeDiskSpace(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, fmt.Errorf("statfs(%q): %w", path, err)
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}
