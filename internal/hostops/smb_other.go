//go:build !windows

package hostops

import (
	"errors"
	"os"
)

// ErrWindowsOnly is returned when Windows-native Win32 host operations are called on non-Windows OSes.
var ErrWindowsOnly = errors.New("windows-only host operation")

// LocalSMBShare represents a local Windows SMB disk share.
type LocalSMBShare struct {
	Name string
	Path string
}

// IsAdministrator reports whether the current process has root privileges on Unix-like OSes.
func IsAdministrator() (bool, error) {
	return os.Geteuid() == 0, nil
}

// EnumWindowsDiskShares is only available on Windows hosts.
func EnumWindowsDiskShares() ([]LocalSMBShare, error) {
	return nil, ErrWindowsOnly
}

// EnsureLocalSMBUser is only available on Windows hosts.
func EnsureLocalSMBUser(_, _, _ string) (bool, error) {
	return false, ErrWindowsOnly
}
