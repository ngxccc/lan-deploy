package mcast

import (
	"net"
	"testing"
)

func TestSetAndVerifyUDPBuffer(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer func() { _ = conn.Close() }()

	actual, _, err := setAndVerifyUDPBuffer(conn, true, 64<<10)
	if err != nil {
		t.Fatalf("setAndVerifyUDPBuffer(read, 64KiB): %v", err)
	}
	if actual <= 0 {
		t.Fatalf("expected positive actual read buffer size, got %d", actual)
	}

	actualW, _, err := setAndVerifyUDPBuffer(conn, false, 64<<10)
	if err != nil {
		t.Fatalf("setAndVerifyUDPBuffer(write, 64KiB): %v", err)
	}
	if actualW <= 0 {
		t.Fatalf("expected positive actual write buffer size, got %d", actualW)
	}
}
