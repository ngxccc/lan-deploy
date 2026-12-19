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

// RenderLANFixCmd produces a standalone Windows Administrator .cmd script that:
//  1. Diagnoses pre-fix root causes (Public network profile, disabled Firewall rules,
//     stopped LanmanServer/SMB 445, third-party Firewall/AV products),
//  2. Applies safe LocalSubnet-only fixes (Private profile, LanmanServer start,
//     ICMPv4 Ping + SMB TCP 445 inbound rules),
//  3. Re-verifies every check post-fix and prints exact remaining root causes + server
//     reachability results, saving a full report to %TEMP%\lan-deploy-fix-lan-report.txt.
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
	w("title LAN Deploy - Chan doan ^& Tu dong sua mang LAN / Firewall phong may")
	w("")
	w("net session >nul 2>&1")
	w("if not %errorlevel%==0 (")
	w("    echo [LOI] Vui long nhap chuot phai vao file .cmd nay va chon \"Run as administrator\".")
	w("    pause")
	w("    exit /b 1")
	w(")")
	w("")
	w("set \"REPORT=%TEMP%\\lan-deploy-fix-lan-report.txt\"")
	w("set \"PS1=%TEMP%\\lan-deploy-fix-lan.ps1\"")
	w("if exist \"%REPORT%\" del /f /q \"%REPORT%\" >nul 2>&1")
	w("")
	w("echo Dang chay chan doan ^& sua mang LAN (bao cao se luu tai %REPORT%)...")
	w("")
	w("> \"%PS1%\" (")
	psLines := []string{
		"$ErrorActionPreference = 'Continue'",
		"$reportPath = $env:REPORT",
		fmt.Sprintf("$serverURL = '%s'", strings.ReplaceAll(baseURL, "'", "''")),
		"$lines = New-Object System.Collections.Generic.List[string]",
		"function Log([string]$msg) { Write-Host $msg; $lines.Add($msg) | Out-Null }",
		"Log ('=== LAN DEPLOY - BAO CAO CHAN DOAN & SUA MANG LAN (' + (Get-Date -Format 'yyyy-MM-dd HH:mm:ss') + ') ===')",
		"Log ('May tinh: ' + $env:COMPUTERNAME)",
		"try { $os = (Get-CimInstance Win32_OperatingSystem -ErrorAction Stop).Caption; Log ('He dieu hanh: ' + $os) } catch {}",
		"$ips = Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object { $_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*' }",
		"foreach ($ip in $ips) { Log ('IPv4: ' + $ip.IPAddress + ' (' + $ip.InterfaceAlias + ')') }",
		"",
		"Log ''",
		"Log '=== [1/4] CHAN DOAN NGUYEN NHAN TRUOC KHI SUA ==='",
		"$preCauses = New-Object System.Collections.Generic.List[string]",
		"$profilesBefore = @(Get-NetConnectionProfile -ErrorAction SilentlyContinue)",
		"foreach ($p in $profilesBefore) {",
		"    Log ('  Profile mang: ' + $p.InterfaceAlias + ' = ' + $p.NetworkCategory + ' (' + $p.Name + ')')",
		"    if ($p.NetworkCategory -eq 'Public') { $preCauses.Add('Card mang ' + $p.InterfaceAlias + ' dang o che do Public (Windows Firewall mac dinh chan Ping & SMB 445)') }",
		"}",
		"$svcBefore = Get-Service -Name 'LanmanServer' -ErrorAction SilentlyContinue",
		"if ($null -eq $svcBefore -or $svcBefore.Status -ne 'Running') {",
		"    $st = if ($null -eq $svcBefore) { 'Khong ton tai' } else { $svcBefore.Status.ToString() }",
		"    Log ('  Dich vu LanmanServer (SMB): ' + $st)",
		"    $preCauses.Add('Dich vu Server (LanmanServer) dang khong chay (' + $st + ') -> cong SMB 445 dong')",
		"} else { Log '  Dich vu LanmanServer (SMB): Running' }",
		"$listenBefore = @(Get-NetTCPConnection -LocalPort 445 -State Listen -ErrorAction SilentlyContinue)",
		"if ($listenBefore.Count -eq 0) { $preCauses.Add('Cong TCP 445 (SMB) chua mo Listen tren may nay') }",
		"$fwBefore = @(Get-NetFirewallProfile -ErrorAction SilentlyContinue)",
		"foreach ($f in $fwBefore) { Log ('  Firewall ' + $f.Name + ': Enabled=' + $f.Enabled + ', DefaultInbound=' + $f.DefaultInboundAction) }",
		"$thirdPartyFW = @()",
		`try { $thirdPartyFW = @(Get-CimInstance -Namespace 'root\SecurityCenter2' -ClassName 'FirewallProduct' -ErrorAction Stop | Select-Object -ExpandProperty displayName) } catch {}`,
		"$thirdPartyAV = @()",
		`try { $thirdPartyAV = @(Get-CimInstance -Namespace 'root\SecurityCenter2' -ClassName 'AntiVirusProduct' -ErrorAction Stop | Where-Object { $_.displayName -notlike '*Windows Defender*' } | Select-Object -ExpandProperty displayName) } catch {}`,
		"if ($thirdPartyFW.Count -gt 0) { $preCauses.Add('Phat hien Firewall ben thu 3: ' + ($thirdPartyFW -join ', ')) }",
		"if ($thirdPartyAV.Count -gt 0) { $preCauses.Add('Phat hien Antivirus ben thu 3: ' + ($thirdPartyAV -join ', ')) }",
		"if ($preCauses.Count -eq 0) { Log '  -> Khong thay loi ro rang o Profile/LanmanServer truoc khi sua (co the do rule Firewall Ping/SMB bi tat).' }",
		"else { foreach ($c in $preCauses) { Log ('  [PHAT HIEN] ' + $c) } }",
		"",
		"Log ''",
		"Log '=== [2/4] AP DUNG SUA MANG LAN & FIREWALL ==='",
		"try {",
		"    Get-NetConnectionProfile -ErrorAction Stop | Where-Object { $_.NetworkCategory -eq 'Public' } | Set-NetConnectionProfile -NetworkCategory Private -ErrorAction Stop",
		"    Log '  [OK] Da chuyen cac card mang Public sang Private.'",
		"} catch { Log ('  [LOI] Khong doi duoc NetworkCategory sang Private: ' + $_.Exception.Message) }",
		"try {",
		"    if ($null -ne $svcBefore -and $svcBefore.Status -ne 'Running') {",
		"        Set-Service -Name 'LanmanServer' -StartupType Automatic -ErrorAction SilentlyContinue",
		"        Start-Service -Name 'LanmanServer' -ErrorAction Stop",
		"        Log '  [OK] Da khoi dong dich vu LanmanServer (SMB).'",
		"    }",
		"} catch { Log ('  [LOI] Khong khoi dong duoc LanmanServer: ' + $_.Exception.Message) }",
		"& netsh advfirewall firewall delete rule name='LanDeploy-LAN-ICMPv4-In' | Out-Null",
		"$r1 = & netsh advfirewall firewall add rule name='LanDeploy-LAN-ICMPv4-In' dir=in action=allow protocol=icmpv4:8,any remoteip=localsubnet profile=any 2>&1",
		"Log ('  Rule Ping (ICMPv4 LocalSubnet): ' + ($r1 -join ' ').Trim())",
		"& netsh advfirewall firewall delete rule name='LanDeploy-LAN-SMB-In' | Out-Null",
		"$r2 = & netsh advfirewall firewall add rule name='LanDeploy-LAN-SMB-In' dir=in action=allow protocol=TCP localport=445 remoteip=localsubnet profile=any 2>&1",
		"Log ('  Rule SMB (TCP 445 LocalSubnet): ' + ($r2 -join ' ').Trim())",
		"",
		"Log ''",
		"Log '=== [3/4] KIEM TRA LAI SAU KHI SUA & BAO NGUYEN NHAN CON TON TAI ==='",
		"$postIssues = New-Object System.Collections.Generic.List[string]",
		"$profilesAfter = @(Get-NetConnectionProfile -ErrorAction SilentlyContinue)",
		"foreach ($p in $profilesAfter) {",
		"    Log ('  Profile sau sua: ' + $p.InterfaceAlias + ' = ' + $p.NetworkCategory)",
		"    if ($p.NetworkCategory -eq 'Public') {",
		"        $postIssues.Add('Card ' + $p.InterfaceAlias + ' VAN O CHE DO PUBLIC -> Kiem tra Group Policy (Network List Manager) hoac dich vu NlaSvc.')",
		"    }",
		"}",
		"$svcAfter = Get-Service -Name 'LanmanServer' -ErrorAction SilentlyContinue",
		"if ($null -eq $svcAfter -or $svcAfter.Status -ne 'Running') {",
		"    $postIssues.Add('Dich vu LanmanServer VAN KHONG CHAY -> Kiem tra dich vu Server/NetBIOS hoac ban Windows Lite bi cat bo SMB.')",
		"}",
		"$listenAfter = @(Get-NetTCPConnection -LocalPort 445 -State Listen -ErrorAction SilentlyContinue)",
		"if ($listenAfter.Count -eq 0) {",
		"    $postIssues.Add('Cong TCP 445 VAN CHUA MO LISTEN -> Kiem tra File and Printer Sharing for Microsoft Networks trong thuoc tinh card mang (ncpa.cpl).')",
		"} else { Log '  [OK] Cong TCP 445 (SMB) dang Listen.' }",
		"$rulePing = Get-NetFirewallRule -DisplayName 'LanDeploy-LAN-ICMPv4-In' -ErrorAction SilentlyContinue",
		"$ruleSMB  = Get-NetFirewallRule -DisplayName 'LanDeploy-LAN-SMB-In' -ErrorAction SilentlyContinue",
		"if ($null -eq $rulePing -or $rulePing.Enabled -ne 'True') { $postIssues.Add('Rule Firewall LanDeploy-LAN-ICMPv4-In chua bat duoc -> Kiem tra Group Policy hoac dich vu Windows Firewall (mpssvc).') }",
		"if ($null -eq $ruleSMB -or $ruleSMB.Enabled -ne 'True') { $postIssues.Add('Rule Firewall LanDeploy-LAN-SMB-In chua bat duoc -> Kiem tra Group Policy hoac dich vu Windows Firewall (mpssvc).') }",
		"if ($thirdPartyFW.Count -gt 0 -or $thirdPartyAV.Count -gt 0) {",
		"    $all3p = @($thirdPartyFW + $thirdPartyAV) | Select-Object -Unique",
		"    $postIssues.Add('Co Firewall/Antivirus ben thu 3 (' + ($all3p -join ', ') + ') -> Neu Web UI van bao chan sau khi quet lai, hay mo ngoai le Ping/SMB trong phan mem nay.')",
		"}",
		"if ($serverURL -ne '') {",
		"    try {",
		"        $resp = Invoke-WebRequest -UseBasicParsing -TimeoutSec 5 -Uri ($serverURL + '/api/snapshot')",
		"        Log ('  [OK] Ket noi toi may chu ' + $serverURL + ' thanh cong (HTTP ' + $resp.StatusCode + ').')",
		"    } catch {",
		"        $postIssues.Add('KHONG KET NOI DUOC TOI MAY CHU ' + $serverURL + ' (' + $_.Exception.Message + ') -> Kiem tra VLAN/Client Isolation tren Switch/Router hoac Firewall tren may server.')",
		"    }",
		"}",
		"",
		"Log ''",
		"Log '=== [4/4] KET LUAN ==='",
		"if ($postIssues.Count -eq 0) {",
		"    Log '[OK] Tat ca hang muc mang LAN / Firewall / SMB 445 da san sang! Hay bam Quet toan phong may tren Web UI de kiem tra lai.'",
		"} else {",
		"    Log ('[CAN XU LY] Con ' + $postIssues.Count + ' van de can kiem tra thu cong:')",
		"    $idx = 1",
		"    foreach ($iss in $postIssues) { Log ('  ' + $idx + '. ' + $iss); $idx++ }",
		"}",
		"try { $lines | Set-Content -Path $reportPath -Encoding UTF8; Write-Host ('Da luu bao cao chi tiet tai: ' + $reportPath) } catch {}",
	}
	for _, ln := range psLines {
		if ln == "" {
			w("    echo.")
			continue
		}
		// Escape batch special chars inside (...) redirection block: ^, &, |, <, >, ), %
		esc := strings.NewReplacer(
			"^", "^^",
			"&", "^&",
			"|", "^|",
			"<", "^<",
			">", "^>",
			")", "^)",
			"%", "%%",
		).Replace(ln)
		w("    echo " + esc)
	}
	w(")")
	w("")
	w("powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -File \"%PS1%\"")
	w("del /f /q \"%PS1%\" >nul 2>&1")
	w("echo.")
	w("pause")
	return b.String()
}
