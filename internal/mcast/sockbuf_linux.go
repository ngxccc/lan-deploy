//go:build linux

package mcast

import (
	"net"
	"syscall"
)

const (
	soSndBufForce = 32
	soRcvBufForce = 33
)

func setAndVerifyUDPBuffer(conn *net.UDPConn, read bool, requested int) (actual int, clamped bool, err error) {
	if read {
		err = conn.SetReadBuffer(requested)
	} else {
		err = conn.SetWriteBuffer(requested)
	}
	if err != nil {
		return 0, false, err
	}

	opt := syscall.SO_SNDBUF
	forceOpt := soSndBufForce
	if read {
		opt = syscall.SO_RCVBUF
		forceOpt = soRcvBufForce
	}

	raw, sysErr := conn.SyscallConn()
	if sysErr != nil {
		return requested, false, nil
	}
	var readErr error
	ctrlErr := raw.Control(func(fd uintptr) {
		actual, readErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, opt)
		if readErr != nil || actual >= requested {
			return
		}
		if forceErr := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, forceOpt, requested); forceErr == nil {
			if forcedActual, rerr := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, opt); rerr == nil {
				actual = forcedActual
			}
		}
	})
	if ctrlErr != nil || readErr != nil {
		return requested, false, nil
	}
	return actual, actual < requested, nil
}
