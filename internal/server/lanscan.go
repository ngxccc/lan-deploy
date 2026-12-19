package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/netdiag"
	"lan-deploy/internal/protocol"
)

var errLANScanInProgress = errors.New("đang quét mạng LAN, vui lòng chờ hoàn tất")

// LANScanManager coordinates on-demand subnet scans and enriches discovered hosts
// with known machines.json identities and active PXE client telemetry.
type LANScanManager struct {
	mu          sync.Mutex
	queue       *QueueManager
	scanFn      func(ctx context.Context, serverIP string) (netdiag.LANScanResult, error)
	scanning    bool
	report      protocol.LANScanReport
}

// NewLANScanManager constructs a LANScanManager backed by netdiag.ScanLocalSubnet.
func NewLANScanManager(queue *QueueManager) *LANScanManager {
	return &LANScanManager{
		queue: queue,
		scanFn: func(ctx context.Context, serverIP string) (netdiag.LANScanResult, error) {
			return netdiag.ScanLocalSubnet(ctx, netdiag.LANScanOptions{
				ServerIP: serverIP,
			})
		},
		report: protocol.LANScanReport{
			Hosts: []protocol.LANScanHost{},
		},
	}
}

// Status returns a deep-copied snapshot of the latest LAN scan state.
func (m *LANScanManager) Status(serverIP string, httpPort int) protocol.LANScanReport {
	if m == nil {
		return protocol.LANScanReport{Hosts: []protocol.LANScanHost{}}
	}
	m.mu.Lock()
	out := m.report
	out.Scanning = m.scanning
	if m.report.StartedAt != nil {
		t := *m.report.StartedAt
		out.StartedAt = &t
	}
	if m.report.CompletedAt != nil {
		t := *m.report.CompletedAt
		out.CompletedAt = &t
	}
	if m.report.Hosts != nil {
		out.Hosts = make([]protocol.LANScanHost, len(m.report.Hosts))
		copy(out.Hosts, m.report.Hosts)
	} else {
		out.Hosts = []protocol.LANScanHost{}
	}
	m.mu.Unlock()

	if ip := strings.TrimSpace(serverIP); ip != "" && httpPort > 0 {
		out.FixCmdURL = fmt.Sprintf("http://%s:%d%s", ip, httpPort, protocol.RouteLANFixCmd)
	}
	return out
}

// StartScan starts an asynchronous subnet discovery sweep and notifies onChange on start & finish.
func (m *LANScanManager) StartScan(serverIP string, httpPort int, onChange func()) (protocol.LANScanReport, error) {
	if m == nil {
		return protocol.LANScanReport{}, errors.New("LANScanManager chưa được khởi tạo")
	}
	ip := strings.TrimSpace(serverIP)
	if ip == "" {
		return protocol.LANScanReport{}, errors.New("chưa xác định được địa chỉ IPv4 máy chủ để quét mạng LAN")
	}

	now := time.Now().UTC()
	m.mu.Lock()
	if m.scanning {
		m.mu.Unlock()
		return m.Status(ip, httpPort), errLANScanInProgress
	}
	m.scanning = true
	m.report.Scanning = true
	m.report.Error = ""
	m.report.StartedAt = &now
	m.mu.Unlock()

	if onChange != nil {
		onChange()
	}

	go m.runScan(ip, onChange)
	return m.Status(ip, httpPort), nil
}

func (m *LANScanManager) runScan(serverIP string, onChange func()) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	scanFn := m.scanFn
	res, err := scanFn(ctx, serverIP)
	doneAt := time.Now().UTC()

	if err != nil {
		m.mu.Lock()
		m.scanning = false
		m.report.Scanning = false
		m.report.Error = err.Error()
		m.report.CompletedAt = &doneAt
		m.mu.Unlock()
		if onChange != nil {
			onChange()
		}
		return
	}

	knownMachines := map[string]protocol.MachineIdentity{}
	pxeByMAC := map[string]protocol.ClientStatus{}
	if m.queue != nil {
		knownMachines = m.queue.KnownMachines()
		pxeByMAC = m.queue.ClientSnapshotByMAC()
	}

	hosts := make([]protocol.LANScanHost, 0, len(res.Hosts))
	knownCount := 0
	fwSuspectedCount := 0

	for _, h := range res.Hosts {
		macDisplay := strings.ToLower(strings.TrimSpace(h.MAC))
		macKey := normalizeClientID(macDisplay)
		entry := protocol.LANScanHost{
			IP:                h.IP,
			MAC:               macDisplay,
			Hostname:          h.Hostname,
			PingOK:            h.PingOK,
			PingRTTMs:         h.PingRTTMs,
			SMBOpen:           h.SMBOpen,
			RDPOpen:           h.RDPOpen,
			FirewallSuspected: h.FirewallSuspected,
			IsServer:          h.IsServer,
		}
		if macKey != "" {
			if id, ok := knownMachines[macKey]; ok {
				if name := strings.TrimSpace(id.Label); name != "" {
					entry.KnownName = name
				} else if host := strings.TrimSpace(id.DefaultHostname); host != "" {
					entry.KnownName = host
				}
			}
			if cli, ok := pxeByMAC[macKey]; ok {
				if entry.KnownName == "" {
					if name := strings.TrimSpace(cli.DisplayName); name != "" {
						entry.KnownName = name
					} else if host := strings.TrimSpace(cli.AssignedHostname); host != "" {
						entry.KnownName = host
					}
				}
				entry.KnownModel = strings.TrimSpace(cli.Registration.Model)
				entry.KnownPXEState = cli.State
			}
		}
		if entry.KnownName != "" {
			knownCount++
		}
		if entry.FirewallSuspected {
			fwSuspectedCount++
		}
		hosts = append(hosts, entry)
	}

	m.mu.Lock()
	m.scanning = false
	m.report.Scanning = false
	m.report.Subnet = res.Subnet
	m.report.ScannedHosts = res.ScannedHosts
	m.report.OnlineCount = len(hosts)
	m.report.KnownCount = knownCount
	m.report.FirewallSuspectedCount = fwSuspectedCount
	m.report.CompletedAt = &doneAt
	m.report.Error = ""
	m.report.Hosts = hosts
	m.mu.Unlock()

	if onChange != nil {
		onChange()
	}
}

// RenderLANFixCmd produces a standalone Windows Administrator .cmd script that fixes
// common lab LAN visibility issues: switches Public network profiles to Private, opens
// Inbound Ping (ICMPv4) and SMB (TCP 445) strictly for LocalSubnet, and tests the server URL.
func RenderLANFixCmd(serverURL string) string {
	baseURL := strings.TrimRight(strings.TrimSpace(serverURL), "/")
	var b strings.Builder
	w := func(line string) {
		b.WriteString(line)
		b.WriteString("\r\n")
	}

	w("@echo off")
	w("setlocal EnableExtensions")
	w("chcp 65001 >nul 2>&1")
	w("title LAN Deploy - Tu dong sua mang LAN & Firewall phong may")
	w("")
	w("net session >nul 2>&1")
	w("if not %errorlevel%==0 (")
	w("    echo [LOI] Vui long nhap chuot phai vao file .cmd nay va chon \"Run as administrator\".")
	w("    pause")
	w("    exit /b 1")
	w(")")
	w("")
	w("echo === [1/3] Chuyen card mang tu Public sang Private ===")
	w("powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command \"Get-NetConnectionProfile | Where-Object {$_.NetworkCategory -eq 'Public'} | Set-NetConnectionProfile -NetworkCategory Private; Get-NetConnectionProfile | Format-Table Name,InterfaceAlias,NetworkCategory -AutoSize\"")
	w("")
	w("echo === [2/3] Mo Firewall noi bo LAN (Ping ICMPv4 + SMB TCP 445, chi trong LocalSubnet) ===")
	w("netsh advfirewall firewall delete rule name=\"LanDeploy-LAN-ICMPv4-In\" >nul 2>&1")
	w("netsh advfirewall firewall add rule name=\"LanDeploy-LAN-ICMPv4-In\" dir=in action=allow protocol=icmpv4:8,any remoteip=localsubnet profile=any")
	w("netsh advfirewall firewall delete rule name=\"LanDeploy-LAN-SMB-In\" >nul 2>&1")
	w("netsh advfirewall firewall add rule name=\"LanDeploy-LAN-SMB-In\" dir=in action=allow protocol=TCP localport=445 remoteip=localsubnet profile=any")
	w("")
	w("echo === [3/3] Kiem tra IP/MAC may nay va ket noi toi may chu LAN Deploy ===")
	w("powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command \"Get-NetIPAddress -AddressFamily IPv4 | Where-Object {$_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*'} | Select-Object InterfaceAlias,IPAddress | Format-Table -AutoSize\"")
	if baseURL != "" {
		w(fmt.Sprintf("powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command \"try { $r = Invoke-WebRequest -UseBasicParsing -TimeoutSec 5 -Uri '%s/api/snapshot'; Write-Host '[OK] Ket noi may chu %s thanh cong (HTTP' $r.StatusCode ')' } catch { Write-Host '[LOI] Khong ket noi duoc toi %s:' $_.Exception.Message }\"", baseURL, baseURL, baseURL))
	}
	w("")
	w("echo === Hoan tat! Hay bam Quet phong may (LAN) tren Web UI may chu de kiem tra. ===")
	w("pause")
	return b.String()
}
