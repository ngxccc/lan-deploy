package netdiag

import (
	"reflect"
	"sort"
	"testing"
)

func TestSelectPhase2PingTargetsARPFirst(t *testing.T) {
	serverIP := "192.168.1.1"
	subnetIPs := []string{
		"192.168.1.1",
		"192.168.1.10",
		"192.168.1.20",
		"192.168.1.30",
		"192.168.1.40",
	}
	tcpHits := map[string]bool{
		"192.168.1.10": true,
	}
	arpTable := map[string]string{
		"192.168.1.1":  "aa:bb:cc:dd:ee:01", // server itself — excluded
		"192.168.1.10": "aa:bb:cc:dd:ee:10", // also in tcpHits — must be deduplicated
		"192.168.1.20": "aa:bb:cc:dd:ee:20", // L2 reachable via ARP only
		"192.168.1.30": "00:00:00:00:00:00", // incomplete/invalid MAC — excluded
		"10.0.0.5":     "aa:bb:cc:dd:ee:99", // outside subnet — excluded
	}

	got := selectPhase2PingTargets(serverIP, subnetIPs, func(ip string) bool { return tcpHits[ip] }, arpTable)
	sort.Strings(got)
	want := []string{"192.168.1.10", "192.168.1.20"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selectPhase2PingTargets=%v, want %v", got, want)
	}
}
