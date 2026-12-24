//go:build !linux

package mcast

import "net"

func setAndVerifyUDPBuffer(conn *net.UDPConn, read bool, requested int) (actual int, clamped bool, err error) {
	if read {
		err = conn.SetReadBuffer(requested)
	} else {
		err = conn.SetWriteBuffer(requested)
	}
	if err != nil {
		return 0, false, err
	}
	return requested, false, nil
}
