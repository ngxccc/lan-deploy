//go:build windows

package pxe

import (
	"net"
	"syscall"
)

const windowsIPUnicastIF = 31

func bindSocketToInterface(c syscall.RawConn, iface *net.Interface, logf func(string, ...interface{})) error {
	if iface == nil || iface.Index <= 0 {
		return nil
	}
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(
			syscall.Handle(fd),
			syscall.IPPROTO_IP,
			windowsIPUnicastIF,
			int(encodeInterfaceIndexBE(iface.Index)),
		)
	}); err != nil {
		if logf != nil {
			logf("WARN: failed to access raw DHCP socket for interface %s: %v", iface.Name, err)
		}
		return nil
	}
	if sockErr != nil && logf != nil {
		logf("WARN: IP_UNICAST_IF on %s (index=%d) failed: %v", iface.Name, iface.Index, sockErr)
	}
	return nil
}
