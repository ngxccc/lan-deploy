//go:build !linux && !windows

package pxe

import (
	"net"
	"syscall"
)

func bindSocketToInterface(_ syscall.RawConn, _ *net.Interface, _ func(string, ...interface{})) error {
	return nil
}
