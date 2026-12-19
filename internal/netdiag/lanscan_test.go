package netdiag

import (
	"context"
	"testing"
)

func TestParseARPOutputsAndScanLocalSubnet(t *testing.T) {
	linuxRaw := `IP address       HW type     Flags       HW address            Mask     Device
192.168.10.20    0x1         0x2         aa:bb:cc:dd:ee:01     *        eth0
192.168.10.21    0x1         0x0         00:00:00:00:00:00     *        eth0
192.168.10.22    0x1         0x2         aa:bb:cc:dd:ee:02     *        eth0
`
	lm := ParseLinuxProcARP(linuxRaw)
	if lm["192.168.10.20"] != "aa:bb:cc:dd:ee:01" || lm["192.168.10.22"] != "aa:bb:cc:dd:ee:02" {
		t.Fatalf("unexpected Linux ARP parse: %+v", lm)
	}
	if _, ok := lm["192.168.10.21"]; ok {
		t.Fatalf("incomplete ARP entry should be skipped")
	}

	winRaw := `
Interface: 192.168.10.1 --- 0x6
  Internet Address      Physical Address      Type
  192.168.10.20         aa-bb-cc-dd-ee-01     dynamic
  192.168.10.255        ff-ff-ff-ff-ff-ff     static
  224.0.0.22            01-00-5e-00-00-16     static
`
	wm := ParseWindowsARPOutput(winRaw)
	if len(wm) != 1 || wm["192.168.10.20"] != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("unexpected Windows ARP parse: %+v", wm)
	}

	// Deterministic mock scan: .10 is server, .20 responds ping+SMB, .21 is ARP-only (firewall suspected).
	res, err := ScanLocalSubnet(context.Background(), LANScanOptions{
		ServerIP:   "192.168.50.10",
		MaxWorkers: 16,
		ProbeHost: func(_ context.Context, ip string) (bool, float64, bool, bool) {
			if ip == "192.168.50.20" {
				return true, 1.2, true, true
			}
			return false, 0, false, false
		},
		ReadARP: func(_ context.Context) map[string]string {
			return map[string]string{
				"192.168.50.20": "aa:bb:cc:dd:ee:20",
				"192.168.50.21": "aa:bb:cc:dd:ee:21",
				"10.0.0.5":      "aa:bb:cc:dd:ee:99", // outside subnet -> ignored
			}
		},
		LookupName: func(_ context.Context, ip string) string {
			if ip == "192.168.50.20" {
				return "PC-LAB-01"
			}
			return ""
		},
	})
	if err != nil {
		t.Fatalf("ScanLocalSubnet: %v", err)
	}
	if res.Subnet != "192.168.50.0/24" || res.ScannedHosts != 254 {
		t.Fatalf("unexpected subnet/count: %+v", res)
	}
	if len(res.Hosts) != 3 {
		t.Fatalf("expected 3 hosts (server + .20 + .21), got %+v", res.Hosts)
	}
	if !res.Hosts[0].IsServer || res.Hosts[0].IP != "192.168.50.10" {
		t.Fatalf("expected server first, got %+v", res.Hosts[0])
	}
	if !res.Hosts[1].PingOK || !res.Hosts[1].SMBOpen || !res.Hosts[1].RDPOpen || res.Hosts[1].FirewallSuspected || res.Hosts[1].Hostname != "PC-LAB-01" {
		t.Fatalf("unexpected .20 host: %+v", res.Hosts[1])
	}
	if res.Hosts[2].IP != "192.168.50.21" || !res.Hosts[2].FirewallSuspected || res.Hosts[2].PingOK {
		t.Fatalf("expected .21 to be flagged firewall_suspected, got %+v", res.Hosts[2])
	}
}
