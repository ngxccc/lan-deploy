package pxe

import (
	"context"
	"encoding/binary"
	"net"
	"syscall"
	"unsafe"
)

// findInterfaceByIPv4 returns the network interface that owns target IPv4, or nil if none matches.
func findInterfaceByIPv4(target net.IP) *net.Interface {
	ip4 := target.To4()
	if ip4 == nil {
		return nil
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for i := range ifaces {
		addrs, err := ifaces[i].Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if a4 := ipNet.IP.To4(); a4 != nil && a4.Equal(ip4) {
				iface := ifaces[i]
				return &iface
			}
		}
	}
	return nil
}

// encodeInterfaceIndexBE converts a positive interface index into an int32 whose
// in-memory 4-byte representation matches network byte order (big-endian),
// as required by Winsock IP_UNICAST_IF.
func encodeInterfaceIndexBE(index int) int32 {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(index))
	return *(*int32)(unsafe.Pointer(&b[0]))
}

func listenDHCPPacketConn(ctx context.Context, addr string, iface *net.Interface, logf func(string, ...interface{})) (net.PacketConn, error) {
	lc := net.ListenConfig{}
	if iface != nil {
		lc.Control = func(network, address string, c syscall.RawConn) error {
			return bindSocketToInterface(c, iface, logf)
		}
	}
	return lc.ListenPacket(ctx, "udp4", addr)
}
