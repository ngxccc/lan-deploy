//go:build linux

package server

import (
	"os"
	"syscall"
)

const (
	posixFadvSequential = 2
	posixFadvDontNeed   = 4
)

func adviseSequential(f *os.File) {
	if f == nil {
		return
	}
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, posixFadvSequential, 0, 0)
}

func adviseDontNeed(f *os.File, off, length int64) {
	if f == nil || length <= 0 {
		return
	}
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), uintptr(off), uintptr(length), posixFadvDontNeed, 0, 0)
}
