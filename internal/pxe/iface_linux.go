//go:build linux

package pxe

import (
	"net"
	"syscall"
)

func bindSocketToInterface(c syscall.RawConn, iface *net.Interface, logf func(string, ...interface{})) error {
	if iface == nil || iface.Name == "" {
		return nil
	}
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, iface.Name)
	}); err != nil {
		if logf != nil {
			logf("WARN: failed to access raw DHCP socket for interface %s: %v", iface.Name, err)
		}
		return nil
	}
	if sockErr != nil && logf != nil {
		logf("WARN: SO_BINDTODEVICE on %s failed (continuing unbound): %v", iface.Name, sockErr)
	}
	return nil
}
