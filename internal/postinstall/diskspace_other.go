//go:build !windows && !linux && !darwin && !freebsd

package postinstall

import "errors"

func defaultGetFreeDiskSpace(path string) (int64, error) {
	return 0, errors.New("disk space check unsupported on this platform")
}
