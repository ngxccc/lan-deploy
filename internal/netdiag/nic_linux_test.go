//go:build linux

package netdiag

import (
	"os"
	"path/filepath"
	"testing"

	"lan-deploy/internal/contract"
)

func TestProbeLinuxSysClassNet(t *testing.T) {
	root := t.TempDir()
	nicDir := filepath.Join(root, "eth0")
	statsDir := filepath.Join(nicDir, "statistics")
	if err := os.MkdirAll(statsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(rel, val string) {
		if err := os.WriteFile(filepath.Join(nicDir, rel), []byte(val+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("speed", "1000")
	write("duplex", "full")
	write("mtu", "1500")
	write("operstate", "up")
	write(filepath.Join("statistics", "rx_errors"), "3")
	write(filepath.Join("statistics", "tx_errors"), "1")
	write(filepath.Join("statistics", "rx_dropped"), "4")
	write(filepath.Join("statistics", "tx_dropped"), "0")

	var info contract.ServerNetworkInfo
	ProbeLinuxSysClassNet(root, "eth0", &info)
	if info.SpeedMbps != 1000 || info.Duplex != "full" || info.MTU != 1500 || !info.LinkUp {
		t.Fatalf("unexpected linux NIC info: %+v", info)
	}
	if info.RXErrors != 3 || info.TXErrors != 1 || info.RXDropped != 4 {
		t.Fatalf("unexpected error counters: %+v", info)
	}
}
