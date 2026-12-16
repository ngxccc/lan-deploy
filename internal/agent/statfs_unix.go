//go:build linux || darwin

package agent

import (
	"errors"
	"path/filepath"
	"syscall"
)

func freeBytesAt(path string) uint64 {
	cur := filepath.Clean(path)
	for {
		var st syscall.Statfs_t
		err := syscall.Statfs(cur, &st)
		if err == nil {
			return st.Bavail * uint64(st.Bsize)
		}
		if !errors.Is(err, syscall.ENOENT) {
			return 0
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return 0
		}
		cur = parent
	}
}
