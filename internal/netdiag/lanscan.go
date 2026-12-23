package netdiag

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LANHostProbe holds raw L2/L3 discovery metrics for one IPv4 host on the local subnet.
type LANHostProbe struct {
	IP                string
	MAC               string
	Hostname          string
	PingOK            bool
	PingRTTMs         float64
	SMBOpen           bool
	RDPOpen           bool
	FirewallSuspected bool
	IsServer          bool
}

// LANScanOptions configures pure-Go subnet discovery with injectable hooks for deterministic tests.
type LANScanOptions struct {
	ServerIP    string
	MaxWorkers  int
	DialTimeout time.Duration
	PingTimeout time.Duration
	ProbeHost   func(ctx context.Context, ip string) (pingOK bool, rttMs float64, smbOpen bool, rdpOpen bool)
	ReadARP     func(ctx context.Context) map[string]string
	LookupName  func(ctx context.Context, ip string) string
}

// LANScanResult summarizes one completed subnet scan.
type LANScanResult struct {
	Subnet       string
	ScannedHosts int
	Hosts        []LANHostProbe
}

var pingRTTRe = regexp.MustCompile(`(?i)(?:time|temps|zeit)[=<]\s*([0-9]+(?:\.[0-9]+)?)\s*ms`)

// EnumerateLocalSubnetIPs returns the /24 CIDR string and up to 254 host IPv4 addresses
// in the local subnet containing serverIP (clamping masks wider than /24 to the /24 block
// around serverIP so scanning a /16 or /8 corporate network remains fast and bounded).
func EnumerateLocalSubnetIPs(serverIP string) (string, []string, error) {
	ip := net.ParseIP(strings.TrimSpace(serverIP)).To4()
	if ip == nil {
		return "", nil, fmt.Errorf("địa chỉ IPv4 máy chủ không hợp lệ: %q", serverIP)
	}

	// Default to /24; if a narrower local interface mask (/25.. /30) is found, use it.
	ones := 24
	mask := net.CIDRMask(24, 32)
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipNet, ok := a.(*net.IPNet)
				if !ok || ipNet.IP == nil {
					continue
				}
				if ip4 := ipNet.IP.To4(); ip4 != nil && ip4.Equal(ip) {
					mOnes, bits := ipNet.Mask.Size()
					if bits == 32 && mOnes >= 24 && mOnes <= 30 {
						ones = mOnes
						mask = ipNet.Mask
					}
					break
				}
			}
		}
	}

	netIP := ip.Mask(mask).To4()
	start := binary.BigEndian.Uint32(netIP)
	hostBits := uint32(32 - ones)
	total := uint32(1) << hostBits
	if total <= 2 {
		return fmt.Sprintf("%s/%d", netIP.String(), ones), []string{ip.String()}, nil
	}

	ips := make([]string, 0, total-2)
	for offset := uint32(1); offset < total-1; offset++ {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], start+offset)
		ips = append(ips, net.IPv4(b[0], b[1], b[2], b[3]).String())
	}
	return fmt.Sprintf("%s/%d", netIP.String(), ones), ips, nil
}

// ScanLocalSubnet probes all hosts in the server's local subnet using concurrent ICMP ping +
// TCP 445/3389 probes (which also prime the OS ARP cache) and merges the OS ARP table to detect
// powered-on Windows PCs even when Windows Firewall blocks ICMP & SMB.
func ScanLocalSubnet(ctx context.Context, opts LANScanOptions) (LANScanResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	serverIP := strings.TrimSpace(opts.ServerIP)
	subnet, ips, err := EnumerateLocalSubnetIPs(serverIP)
	if err != nil {
		return LANScanResult{}, err
	}

	workers := opts.MaxWorkers
	if workers <= 0 {
		workers = 48
	}
	if workers > len(ips) {
		workers = len(ips)
	}
	dialTimeout := opts.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 120 * time.Millisecond
	}
	pingTimeout := opts.PingTimeout
	if pingTimeout <= 0 {
		pingTimeout = 450 * time.Millisecond
	}
	arpFn := opts.ReadARP
	if arpFn == nil {
		arpFn = readOSARPTable
	}
	lookupFn := opts.LookupName
	if lookupFn == nil {
		lookupFn = defaultLookupHostname
	}

	type probeOutcome struct {
		ip      string
		pingOK  bool
		rttMs   float64
		smbOpen bool
		rdpOpen bool
	}

	var mu sync.Mutex
	outcomes := make(map[string]probeOutcome, 32)
	var arpTable map[string]string

	if opts.ProbeHost != nil {
		// Custom probe hook path (used by deterministic tests).
		probeFn := opts.ProbeHost
		ipCh := make(chan string, len(ips))
		for _, ip := range ips {
			ipCh <- ip
		}
		close(ipCh)

		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for ip := range ipCh {
					if ctx.Err() != nil {
						return
					}
					if ip == serverIP {
						continue
					}
					pingOK, rttMs, smbOpen, rdpOpen := probeFn(ctx, ip)
					if pingOK || smbOpen || rdpOpen {
						mu.Lock()
						outcomes[ip] = probeOutcome{
							ip:      ip,
							pingOK:  pingOK,
							rttMs:   rttMs,
							smbOpen: smbOpen,
							rdpOpen: rdpOpen,
						}
						mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()
		arpTable = arpFn(ctx)
	} else {
		// Phase 1: Fast parallel TCP probe (ports 445/3389) primes the OS ARP cache
		// without forking 254 ping subprocesses.
		ipCh := make(chan string, len(ips))
		for _, ip := range ips {
			ipCh <- ip
		}
		close(ipCh)

		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for ip := range ipCh {
					if ctx.Err() != nil {
						return
					}
					if ip == serverIP {
						continue
					}
					smbOpen, rdpOpen := probeTCPPair(ctx, ip, dialTimeout)
					if smbOpen || rdpOpen {
						mu.Lock()
						outcomes[ip] = probeOutcome{
							ip:      ip,
							smbOpen: smbOpen,
							rdpOpen: rdpOpen,
						}
						mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()

		// Read OS ARP table right after TCP probes so L2-reachable hosts appear.
		arpTable = arpFn(ctx)

		// Phase 2: Bounded ping ONLY for IPs that responded to TCP or appeared in ARP
		// and still need liveness/RTT resolution.
		pingTargets := selectPhase2PingTargets(serverIP, ips, func(ip string) bool {
			_, ok := outcomes[ip]
			return ok
		}, arpTable)
		if len(pingTargets) > 0 {
			pCh := make(chan string, len(pingTargets))
			for _, ip := range pingTargets {
				pCh <- ip
			}
			close(pCh)
			pWorkers := len(pingTargets)
			if pWorkers > cap(pingSem) {
				pWorkers = cap(pingSem)
			}
			var pWG sync.WaitGroup
			for i := 0; i < pWorkers; i++ {
				pWG.Add(1)
				go func() {
					defer pWG.Done()
					for ip := range pCh {
						if ctx.Err() != nil {
							return
						}
						pingOK, rttMs := pingHostOnce(ctx, ip, pingTimeout)
						if pingOK {
							mu.Lock()
							out := outcomes[ip]
							out.ip = ip
							out.pingOK = true
							out.rttMs = rttMs
							outcomes[ip] = out
							mu.Unlock()
						}
					}
				}()
			}
			pWG.Wait()
		}
	}

	ipSet := make(map[string]struct{}, len(ips))
	for _, ip := range ips {
		ipSet[ip] = struct{}{}
	}

	normARP := make(map[string]string, len(arpTable))
	mergedIPs := make(map[string]struct{}, len(outcomes)+len(arpTable)+1)
	mergedIPs[serverIP] = struct{}{}
	for ip := range outcomes {
		mergedIPs[ip] = struct{}{}
	}
	for ip, mac := range arpTable {
		if _, inSubnet := ipSet[ip]; !inSubnet {
			continue
		}
		cleaned := normalizeMAC(mac)
		if cleaned == "" {
			continue
		}
		normARP[ip] = cleaned
		mergedIPs[ip] = struct{}{}
	}

	hosts := make([]LANHostProbe, 0, len(mergedIPs))
	for ip := range mergedIPs {
		out := outcomes[ip]
		mac := normARP[ip]
		isSrv := ip == serverIP
		if isSrv {
			out.pingOK = true
		}
		fwSuspected := !isSrv && mac != "" && !out.pingOK && !out.smbOpen
		hosts = append(hosts, LANHostProbe{
			IP:                ip,
			MAC:               mac,
			PingOK:            out.pingOK,
			PingRTTMs:         out.rttMs,
			SMBOpen:           out.smbOpen,
			RDPOpen:           out.rdpOpen,
			FirewallSuspected: fwSuspected,
			IsServer:          isSrv,
		})
	}

	// Best-effort concurrent reverse DNS lookup for discovered hosts only.
	var nameWG sync.WaitGroup
	sem := make(chan struct{}, 16)
	for i := range hosts {
		nameWG.Add(1)
		sem <- struct{}{}
		go func(idx int) {
			defer nameWG.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			hosts[idx].Hostname = lookupFn(ctx, hosts[idx].IP)
		}(i)
	}
	nameWG.Wait()

	sort.Slice(hosts, func(i, j int) bool {
		return ipv4ToUint32(hosts[i].IP) < ipv4ToUint32(hosts[j].IP)
	})

	return LANScanResult{
		Subnet:       subnet,
		ScannedHosts: len(ips),
		Hosts:        hosts,
	}, nil
}

// selectPhase2PingTargets returns deduplicated non-server subnet IPs that either
// responded to Phase 1 TCP probes or appear with a valid MAC in the OS ARP table.
func selectPhase2PingTargets(serverIP string, subnetIPs []string, tcpHit func(string) bool, arpTable map[string]string) []string {
	inSubnet := make(map[string]struct{}, len(subnetIPs))
	for _, ip := range subnetIPs {
		inSubnet[ip] = struct{}{}
	}
	seen := make(map[string]struct{})
	targets := make([]string, 0, len(arpTable))
	for _, ip := range subnetIPs {
		if ip == serverIP {
			continue
		}
		if tcpHit != nil && tcpHit(ip) {
			if _, ok := seen[ip]; !ok {
				seen[ip] = struct{}{}
				targets = append(targets, ip)
			}
		}
	}
	for ip, mac := range arpTable {
		if ip == serverIP {
			continue
		}
		if _, ok := inSubnet[ip]; !ok {
			continue
		}
		if normalizeMAC(mac) == "" {
			continue
		}
		if _, ok := seen[ip]; !ok {
			seen[ip] = struct{}{}
			targets = append(targets, ip)
		}
	}
	return targets
}

func probeTCPPair(ctx context.Context, ip string, timeout time.Duration) (smbOpen, rdpOpen bool) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		smbOpen = probeTCPPort(ctx, ip, 445, timeout)
	}()
	go func() {
		defer wg.Done()
		rdpOpen = probeTCPPort(ctx, ip, 3389, timeout)
	}()
	wg.Wait()
	return smbOpen, rdpOpen
}

func probeTCPPort(ctx context.Context, ip string, port int, timeout time.Duration) bool {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp4", net.JoinHostPort(ip, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

var pingSem = make(chan struct{}, 16)

func pingHostOnce(ctx context.Context, ip string, timeout time.Duration) (bool, float64) {
	select {
	case pingSem <- struct{}{}:
		defer func() { <-pingSem }()
	case <-ctx.Done():
		return false, 0
	}
	ms := int(timeout / time.Millisecond)
	if ms < 200 {
		ms = 200
	}
	pCtx, cancel := context.WithTimeout(ctx, timeout+600*time.Millisecond)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(pCtx, "ping", "-n", "1", "-w", strconv.Itoa(ms), ip)
	} else {
		sec := int((timeout + time.Second - 1) / time.Second)
		if sec < 1 {
			sec = 1
		}
		cmd = exec.CommandContext(pCtx, "ping", "-c", "1", "-W", strconv.Itoa(sec), ip)
	}
	start := time.Now()
	out, err := cmd.CombinedOutput()
	elapsed := float64(time.Since(start).Microseconds()) / 1000.0
	if err != nil {
		return false, 0
	}
	if m := pingRTTRe.FindSubmatch(out); len(m) == 2 {
		if v, pErr := strconv.ParseFloat(string(m[1]), 64); pErr == nil {
			return true, v
		}
	}
	return true, elapsed
}

func defaultLookupHostname(ctx context.Context, ip string) string {
	lCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	names, err := net.DefaultResolver.LookupAddr(lCtx, ip)
	if err != nil || len(names) == 0 {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSpace(names[0]), ".")
}

// ParseWindowsARPOutput parses `arp -a` stdout into an IPv4 -> normalized lowercase MAC map.
func ParseWindowsARPOutput(raw string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		ip := net.ParseIP(fields[0]).To4()
		if ip == nil {
			continue
		}
		if mac := normalizeMAC(fields[1]); mac != "" {
			out[ip.String()] = mac
		}
	}
	return out
}

// ParseLinuxProcARP parses `/proc/net/arp` content into an IPv4 -> normalized lowercase MAC map.
func ParseLinuxProcARP(raw string) map[string]string {
	out := make(map[string]string)
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if i == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if fields[2] == "0x0" {
			continue
		}
		ip := net.ParseIP(fields[0]).To4()
		if ip == nil {
			continue
		}
		if mac := normalizeMAC(fields[3]); mac != "" {
			out[ip.String()] = mac
		}
	}
	return out
}

func normalizeMAC(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", ":")
	hw, err := net.ParseMAC(s)
	if err != nil || len(hw) != 6 {
		return ""
	}
	norm := hw.String()
	// Filter incomplete (00:00:00:00:00:00), broadcast (ff:ff:ff:ff:ff:ff), and IPv4 multicast (01:00:5e:...)
	if norm == "00:00:00:00:00:00" || norm == "ff:ff:ff:ff:ff:ff" || strings.HasPrefix(norm, "01:00:5e:") {
		return ""
	}
	return norm
}

func ipv4ToUint32(ipStr string) uint32 {
	ip := net.ParseIP(ipStr).To4()
	if ip == nil {
		return 0
	}
	return binary.BigEndian.Uint32(ip)
}
