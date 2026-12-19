package server

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

const (
	winAgentOfflineAfter = 45 * time.Second
	winAgentPurgeAfter   = 24 * time.Hour
)

type winAgentRecord struct {
	status     contract.WinAgentStatus
	pendingJob *contract.WinAgentJob
	logText    string
}

// WinAgentManager tracks already-installed Windows machines running `lan-deploy.exe winagent`,
// queues remote batch jobs, stores capped execution logs, and builds filtered post-install manifests.
type WinAgentManager struct {
	mu      sync.Mutex
	queue   *QueueManager
	agents  map[string]*winAgentRecord
	order   []string
	jobSeq  uint64
	nowFunc func() time.Time
}

// NewWinAgentManager constructs a WinAgentManager optionally linked to QueueManager for machine naming & config.
func NewWinAgentManager(queue *QueueManager) *WinAgentManager {
	return &WinAgentManager{
		queue:   queue,
		agents:  make(map[string]*winAgentRecord),
		nowFunc: time.Now,
	}
}

func (m *WinAgentManager) now() time.Time {
	if m.nowFunc != nil {
		return m.nowFunc().UTC()
	}
	return time.Now().UTC()
}

// Register creates or updates a Windows agent record from its heartbeat/registration payload.
func (m *WinAgentManager) Register(reg contract.WinAgentRegistration) (contract.WinAgentStatus, error) {
	id := normalizeClientID(reg.ID)
	if id == "" {
		id = normalizeClientID(reg.Hostname + "-" + reg.IP)
	}
	if id == "" {
		return contract.WinAgentStatus{}, fmt.Errorf("thiếu định danh máy Windows (id/hostname)")
	}
	reg.ID = id
	reg.Hostname = strings.TrimSpace(reg.Hostname)
	reg.IP = strings.TrimSpace(reg.IP)
	reg.Model = strings.TrimSpace(reg.Model)
	reg.OSVersion = strings.TrimSpace(reg.OSVersion)
	reg.Arch = strings.TrimSpace(reg.Arch)
	reg.AgentVersion = strings.TrimSpace(reg.AgentVersion)
	reg.AgentSHA256 = strings.TrimSpace(reg.AgentSHA256)

	displayName := reg.Hostname
	if m.queue != nil {
		known := m.queue.KnownMachines()
		if mi, ok := known[id]; ok {
			if strings.TrimSpace(mi.Label) != "" {
				displayName = strings.TrimSpace(mi.Label)
			} else if strings.TrimSpace(mi.DefaultHostname) != "" && displayName == "" {
				displayName = strings.TrimSpace(mi.DefaultHostname)
			}
		}
	}
	if displayName == "" {
		displayName = id
	}

	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()

	rec, exists := m.agents[id]
	if !exists {
		rec = &winAgentRecord{
			status: contract.WinAgentStatus{
				ID:        id,
				FirstSeen: now,
				State:     contract.WinAgentStateOnline,
			},
		}
		m.agents[id] = rec
		m.order = append(m.order, id)
	}
	rec.status.DisplayName = displayName
	rec.status.Registration = reg
	rec.status.LastSeen = now
	if rec.status.State == contract.WinAgentStateOffline || rec.status.State == "" {
		rec.status.State = contract.WinAgentStateOnline
	}
	return cloneWinAgentStatus(rec.status), nil
}

// Poll refreshes LastSeen for agent id and pops any pending remote job.
func (m *WinAgentManager) Poll(id string) (contract.WinAgentPollResponse, bool) {
	normID := normalizeClientID(id)
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.agents[normID]
	if !ok {
		return contract.WinAgentPollResponse{ServerTime: now.Unix()}, false
	}
	rec.status.LastSeen = now
	if rec.status.State == contract.WinAgentStateOffline {
		rec.status.State = contract.WinAgentStateOnline
	}

	resp := contract.WinAgentPollResponse{ServerTime: now.Unix()}
	if rec.pendingJob != nil {
		job := *rec.pendingJob
		rec.pendingJob = nil
		if job.Action == contract.WinAgentActionUninstall {
			rec.status.State = contract.WinAgentStateUninstalling
		} else {
			rec.status.State = contract.WinAgentStateBusy
		}
		rec.status.CurrentJobID = job.JobID
		rec.status.CurrentAction = job.Action
		rec.status.ProgressPercent = 0
		rec.status.CurrentStep = "Đang tiếp nhận tác vụ..."
		rec.status.LastError = ""
		rec.status.Warnings = nil
		resp.Job = &job
	}
	return resp, true
}

// ReportProgress updates an agent's running job progress and finalizes completion/uninstall.
func (m *WinAgentManager) ReportProgress(id string, upd contract.WinAgentProgressUpdate) (contract.WinAgentStatus, bool) {
	normID := normalizeClientID(id)
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()

	rec, ok := m.agents[normID]
	if !ok {
		return contract.WinAgentStatus{}, false
	}
	rec.status.LastSeen = now
	if upd.JobID != "" {
		rec.status.CurrentJobID = upd.JobID
	}
	if upd.ProgressPercent >= 0 {
		rec.status.ProgressPercent = upd.ProgressPercent
	}
	if strings.TrimSpace(upd.CurrentStep) != "" {
		rec.status.CurrentStep = strings.TrimSpace(upd.CurrentStep)
	}
	if upd.ErrorMessage != "" {
		rec.status.LastError = strings.TrimSpace(upd.ErrorMessage)
	}
	if len(upd.Warnings) > 0 {
		rec.status.Warnings = append([]string(nil), upd.Warnings...)
	}
	if upd.MissingDriversCount != nil {
		rec.status.Registration.MissingDriversCount = *upd.MissingDriversCount
	}
	if strings.TrimSpace(upd.UWFState) != "" {
		rec.status.Registration.UWFState = strings.TrimSpace(upd.UWFState)
	}

	switch strings.ToLower(strings.TrimSpace(upd.State)) {
	case "completed":
		if rec.status.CurrentAction == contract.WinAgentActionUninstall {
			delete(m.agents, normID)
			for i, oid := range m.order {
				if oid == normID {
					m.order = append(m.order[:i], m.order[i+1:]...)
					break
				}
			}
			return cloneWinAgentStatus(rec.status), true
		}
		rec.status.State = contract.WinAgentStateOnline
		rec.status.ProgressPercent = 100
	case "failed":
		rec.status.State = contract.WinAgentStateOnline
	default:
		if rec.status.CurrentAction == contract.WinAgentActionUninstall {
			rec.status.State = contract.WinAgentStateUninstalling
		} else {
			rec.status.State = contract.WinAgentStateBusy
		}
	}
	return cloneWinAgentStatus(rec.status), true
}

// SaveLog stores a capped log payload for the given Windows agent.
func (m *WinAgentManager) SaveLog(id, content string) bool {
	normID := normalizeClientID(id)
	if len(content) > contract.MaxPostInstallLogBytes {
		content = content[len(content)-contract.MaxPostInstallLogBytes:]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.agents[normID]
	if !ok {
		return false
	}
	rec.logText = content
	rec.status.HasLog = strings.TrimSpace(content) != ""
	rec.status.LastSeen = m.now()
	return true
}

// GetLog retrieves the latest execution log for a Windows agent.
func (m *WinAgentManager) GetLog(id string) (string, bool) {
	normID := normalizeClientID(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.agents[normID]
	if !ok {
		return "", false
	}
	return rec.logText, true
}

// Dispatch queues a remote job (manifest groups or reboot/shutdown/uninstall) to all requested agents.
func (m *WinAgentManager) Dispatch(
	req contract.WinAgentDispatchRequest,
	cfg protocol.DeployConfig,
	serverURL string,
	postSMBURL string,
) (contract.WinAgentDispatchResponse, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = contract.WinAgentActionRunManifest
	}
	switch action {
	case contract.WinAgentActionRunManifest,
		contract.WinAgentActionReboot,
		contract.WinAgentActionShutdown,
		contract.WinAgentActionUninstall,
		contract.WinAgentActionUWFFreeze,
		contract.WinAgentActionUWFUnfreeze:
	default:
		return contract.WinAgentDispatchResponse{}, fmt.Errorf("hành động không hợp lệ: %q", req.Action)
	}

	if len(req.AgentIDs) == 0 {
		return contract.WinAgentDispatchResponse{}, fmt.Errorf("vui lòng chọn ít nhất 1 máy Windows")
	}

	groups := normalizeWinAgentGroups(req.Groups)
	if action == contract.WinAgentActionRunManifest {
		if req.Custom != nil {
			if !req.Custom.HasItems() {
				return contract.WinAgentDispatchResponse{}, fmt.Errorf("vui lòng chọn ít nhất 1 tính năng/tác vụ để đẩy xuống máy Windows")
			}
		} else if len(groups) == 0 {
			return contract.WinAgentDispatchResponse{}, fmt.Errorf("vui lòng chọn ít nhất 1 nhóm tác vụ (drivers, apps, utilities, lan_fix)")
		}
	}

	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()

	var resp contract.WinAgentDispatchResponse
	seen := make(map[string]bool, len(req.AgentIDs))
	for _, rawID := range req.AgentIDs {
		id := normalizeClientID(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true

		rec, ok := m.agents[id]
		if !ok {
			resp.Skipped = append(resp.Skipped, rawID+" (không tìm thấy)")
			continue
		}
		if rec.status.State == contract.WinAgentStateOffline || now.Sub(rec.status.LastSeen) > winAgentOfflineAfter {
			rec.status.State = contract.WinAgentStateOffline
			resp.Skipped = append(resp.Skipped, rec.status.DisplayName+" (đang ngoại tuyến)")
			continue
		}
		if rec.status.State == contract.WinAgentStateBusy || rec.status.State == contract.WinAgentStateUninstalling || rec.pendingJob != nil {
			resp.Skipped = append(resp.Skipped, rec.status.DisplayName+" (đang bận)")
			continue
		}

		m.jobSeq++
		job := &contract.WinAgentJob{
			JobID:     fmt.Sprintf("winjob-%d-%d", now.Unix(), m.jobSeq),
			Action:    action,
			Groups:    groups,
			CreatedAt: now,
		}
		if action == contract.WinAgentActionRunManifest {
			var manifest contract.PostInstallManifest
			if req.Custom != nil {
				manifest = BuildCustomWinAgentManifest(req.Custom, rec.status.Registration.Model, cfg, serverURL, postSMBURL, id)
			} else {
				manifest = BuildFilteredWinAgentManifest(groups, rec.status.Registration.Model, cfg, serverURL, postSMBURL, id)
			}
			job.Manifest = &manifest
		}
		rec.pendingJob = job
		resp.Dispatched++
	}
	return resp, nil
}

// Snapshot returns a sorted list of tracked Windows agents and live online/busy counters.
func (m *WinAgentManager) Snapshot() (agents []contract.WinAgentStatus, onlineCount int, busyCount int) {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()

	agents = make([]contract.WinAgentStatus, 0, len(m.order))
	keptOrder := m.order[:0]
	for _, id := range m.order {
		rec, ok := m.agents[id]
		if !ok {
			continue
		}
		age := now.Sub(rec.status.LastSeen)
		if age > winAgentPurgeAfter {
			delete(m.agents, id)
			continue
		}
		if age > winAgentOfflineAfter && rec.status.State != contract.WinAgentStateOffline {
			rec.status.State = contract.WinAgentStateOffline
		}
		keptOrder = append(keptOrder, id)
		if rec.status.State == contract.WinAgentStateOnline {
			onlineCount++
		} else if rec.status.State == contract.WinAgentStateBusy || rec.status.State == contract.WinAgentStateUninstalling {
			busyCount++
			onlineCount++
		}
		agents = append(agents, cloneWinAgentStatus(rec.status))
	}
	m.order = keptOrder

	sort.SliceStable(agents, func(i, j int) bool {
		return strings.ToLower(agents[i].DisplayName) < strings.ToLower(agents[j].DisplayName)
	})
	return agents, onlineCount, busyCount
}

// BuildCustomWinAgentManifest builds a PostInstallManifest directly from explicit per-item selections
// chosen in the "Máy Windows (Online)" tab without altering the saved PXE post-install config.
func BuildCustomWinAgentManifest(
	sel *contract.WinAgentCustomSelection,
	model string,
	cfg protocol.DeployConfig,
	serverURL string,
	postSMBURL string,
	clientID string,
) contract.PostInstallManifest {
	pi := cfg.PostInstall.Normalize()
	m := contract.PostInstallManifest{
		SchemaVersion:   contract.ManifestSchemaVersion,
		ClientID:        strings.TrimSpace(clientID),
		ServerURL:       strings.TrimRight(strings.TrimSpace(serverURL), "/"),
		KeepStagedFiles: false,
		RebootAfter:     false,
	}
	if sel == nil {
		return m
	}

	if sel.OnlineDrivers {
		m.OnlineDrivers = true
	}
	if pack := strings.TrimSpace(sel.DriverPack); pack != "" {
		m.DriverPack = pack
	} else if sel.UseConfigDrivers {
		m.DriverPack = deploy.ResolveDriverPackForModel(model, pi)
		m.DriverTool = pi.DriverTool
	}

	seenWg := make(map[string]bool)
	for _, raw := range sel.WingetPackages {
		id := strings.TrimSpace(raw)
		key := strings.ToLower(id)
		if id == "" || seenWg[key] {
			continue
		}
		seenWg[key] = true
		m.WingetPackages = append(m.WingetPackages, id)
	}

	seenScr := make(map[string]bool)
	for _, raw := range sel.Scripts {
		sc := strings.TrimSpace(raw)
		if sc == "" || seenScr[sc] {
			continue
		}
		seenScr[sc] = true
		m.Scripts = append(m.Scripts, sc)
	}

	if sel.IncludeOffice365 {
		var copyO365 contract.Office365Config
		if pi.Office365 != nil {
			copyO365 = *pi.Office365
		}
		copyO365.Enabled = true
		if postSMBURL != "" {
			if unc := smbURLToUNC(postSMBURL); unc != "" {
				copyO365.SMBSourcePath = unc + `\` + contract.Office365Subdir
				copyO365.SMBUsername = strings.TrimSpace(cfg.SMBUsername)
				copyO365.SMBPassword = cfg.SMBPassword
			}
		}
		m.Office365 = &copyO365
	}

	seenTask := make(map[string]bool)
	for _, raw := range sel.BuiltinTasks {
		t := strings.TrimSpace(raw)
		if t == "" || seenTask[t] {
			continue
		}
		seenTask[t] = true
		m.BuiltinTasks = append(m.BuiltinTasks, t)
	}
	if sel.LANFix && !seenTask[contract.BuiltinTaskLANNetworkFix] {
		m.BuiltinTasks = append(m.BuiltinTasks, contract.BuiltinTaskLANNetworkFix)
	}
	return m
}

// BuildFilteredWinAgentManifest converts the server's active DeployConfig into a PostInstallManifest
// filtered strictly to the requested task groups (drivers, apps, utilities, lan_fix) for an existing Windows PC.
func BuildFilteredWinAgentManifest(
	groups []string,
	model string,
	cfg protocol.DeployConfig,
	serverURL string,
	postSMBURL string,
	clientID string,
) contract.PostInstallManifest {
	groupSet := make(map[string]bool, len(groups))
	for _, g := range normalizeWinAgentGroups(groups) {
		groupSet[g] = true
	}

	pi := cfg.PostInstall.Normalize()
	m := contract.PostInstallManifest{
		SchemaVersion:   contract.ManifestSchemaVersion,
		ClientID:        strings.TrimSpace(clientID),
		ServerURL:       strings.TrimRight(strings.TrimSpace(serverURL), "/"),
		KeepStagedFiles: false,
		RebootAfter:     false,
	}

	if groupSet[contract.WinAgentGroupDrivers] {
		m.DriverPack = deploy.ResolveDriverPackForModel(model, pi)
		m.DriverTool = pi.DriverTool
		m.OnlineDrivers = pi.OnlineDrivers
		// If user asked for drivers on an existing Windows PC but didn't configure an offline pack/SDIO,
		// automatically enable OnlineDrivers (Windows Update + missing-driver audit) so the action is useful.
		if m.DriverPack == "" && m.DriverTool == "" && !m.OnlineDrivers {
			m.OnlineDrivers = true
		}
	}

	if groupSet[contract.WinAgentGroupApps] {
		m.WingetPackages = append([]string(nil), pi.WingetPackages...)
		m.OnlineInstallers = append([]contract.OnlineInstaller(nil), pi.OnlineInstallers...)
		m.Scripts = append([]string(nil), pi.Scripts...)
		if pi.Office365 != nil && pi.Office365.Enabled {
			copyO365 := *pi.Office365
			if postSMBURL != "" {
				if unc := smbURLToUNC(postSMBURL); unc != "" {
					copyO365.SMBSourcePath = unc + `\` + contract.Office365Subdir
					copyO365.SMBUsername = strings.TrimSpace(cfg.SMBUsername)
					copyO365.SMBPassword = cfg.SMBPassword
				}
			}
			m.Office365 = &copyO365
		}
	}

	if groupSet[contract.WinAgentGroupUtilities] {
		m.BuiltinTasks = append([]string(nil), pi.BuiltinTasks...)
	}

	if groupSet[contract.WinAgentGroupLANFix] {
		hasFix := false
		for _, t := range m.BuiltinTasks {
			if t == contract.BuiltinTaskLANNetworkFix {
				hasFix = true
				break
			}
		}
		if !hasFix {
			m.BuiltinTasks = append(m.BuiltinTasks, contract.BuiltinTaskLANNetworkFix)
		}
	}

	return m
}

func normalizeWinAgentGroups(in []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(in))
	for _, raw := range in {
		for _, part := range strings.Split(raw, ",") {
			g := strings.ToLower(strings.TrimSpace(part))
			switch g {
			case "all":
				for _, allG := range []string{contract.WinAgentGroupDrivers, contract.WinAgentGroupApps, contract.WinAgentGroupUtilities} {
					if !seen[allG] {
						seen[allG] = true
						out = append(out, allG)
					}
				}
			case contract.WinAgentGroupDrivers,
				contract.WinAgentGroupApps,
				contract.WinAgentGroupUtilities,
				contract.WinAgentGroupLANFix:
				if !seen[g] {
					seen[g] = true
					out = append(out, g)
				}
			}
		}
	}
	return out
}

func cloneWinAgentStatus(in contract.WinAgentStatus) contract.WinAgentStatus {
	out := in
	if len(in.Warnings) > 0 {
		out.Warnings = append([]string(nil), in.Warnings...)
	}
	return out
}

// RenderOneShotCmd generates a standalone Windows Administrator .cmd script that downloads
// lan-deploy.exe to %TEMP%, runs selected post-install groups once, and removes all temp files (0 service).
func RenderOneShotCmd(serverURL, token string) string {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	token = strings.TrimSpace(token)
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("setlocal EnableExtensions\r\n")
	b.WriteString("chcp 65001 >nul\r\n")
	b.WriteString("title LAN Deploy - Cai dat 1-Click cho may da cai Windows (Khong cai Service)\r\n")
	b.WriteString("\r\n")
	b.WriteString("net session >nul 2>&1\r\n")
	b.WriteString("if %errorlevel% neq 0 (\r\n")
	b.WriteString("  echo [LOI] Vui long nhap chuot phai chon \"Run as administrator\".\r\n")
	b.WriteString("  pause\r\n")
	b.WriteString("  exit /b 1\r\n")
	b.WriteString(")\r\n\r\n")
	b.WriteString(fmt.Sprintf("set \"SERVER_URL=%s\"\r\n", serverURL))
	b.WriteString(fmt.Sprintf("set \"AGENT_TOKEN=%s\"\r\n", token))
	b.WriteString("set \"GROUPS=%~1\"\r\n")
	b.WriteString("if \"%GROUPS%\"==\"\" (\r\n")
	b.WriteString("  echo ============================================================\r\n")
	b.WriteString("  echo   LAN DEPLOY - CHAY 1 LAN KHONG CAI SERVICE (0 SERVICE THUA)\r\n")
	b.WriteString("  echo ============================================================\r\n")
	b.WriteString("  echo   1. Chi cai Driver (theo Model may + Windows Update)\r\n")
	b.WriteString("  echo   2. Chi cai Phan mem, Office 365 ^& Script\r\n")
	b.WriteString("  echo   3. Chi chay Tien ich Windows (30 tac vu)\r\n")
	b.WriteString("  echo   4. Chay TOAN BO (Driver + Phan mem/Office + Tien ich)\r\n")
	b.WriteString("  echo   5. Chi sua mang LAN / Firewall\r\n")
	b.WriteString("  echo ============================================================\r\n")
	b.WriteString("  set /p \"CHOICE=Chon che do (1-5, mac dinh 4): \"\r\n")
	b.WriteString("  if \"%CHOICE%\"==\"1\" set \"GROUPS=drivers\"\r\n")
	b.WriteString("  if \"%CHOICE%\"==\"2\" set \"GROUPS=apps\"\r\n")
	b.WriteString("  if \"%CHOICE%\"==\"3\" set \"GROUPS=utilities\"\r\n")
	b.WriteString("  if \"%CHOICE%\"==\"5\" set \"GROUPS=lan_fix\"\r\n")
	b.WriteString("  if \"%GROUPS%\"==\"\" set \"GROUPS=all\"\r\n")
	b.WriteString(")\r\n\r\n")
	b.WriteString("set \"WORK_DIR=%TEMP%\\LanDeployOneShot\"\r\n")
	b.WriteString("if exist \"%WORK_DIR%\" rmdir /s /q \"%WORK_DIR%\"\r\n")
	b.WriteString("mkdir \"%WORK_DIR%\"\r\n")
	b.WriteString("echo [1/3] Dang tai lan-deploy.exe tu %SERVER_URL%...\r\n")
	b.WriteString("curl.exe -fsSL \"%SERVER_URL%" + contract.RouteWinRunnerBinary + "\" -o \"%WORK_DIR%\\lan-deploy.exe\"\r\n")
	b.WriteString("if %errorlevel% neq 0 (\r\n")
	b.WriteString("  echo [LOI] Khong the tai lan-deploy.exe tu server.\r\n")
	b.WriteString("  rmdir /s /q \"%WORK_DIR%\" >nul 2>&1\r\n")
	b.WriteString("  pause\r\n")
	b.WriteString("  exit /b 1\r\n")
	b.WriteString(")\r\n\r\n")
	b.WriteString("echo [2/3] Dang thuc thi nhom tac vu: %GROUPS%...\r\n")
	b.WriteString("\"%WORK_DIR%\\lan-deploy.exe\" winagent -oneshot -server \"%SERVER_URL%\" -token \"%AGENT_TOKEN%\" -groups \"%GROUPS%\"\r\n")
	b.WriteString("set \"RC=%errorlevel%\"\r\n\r\n")
	b.WriteString("echo [3/3] Dang don sach file tam (khong de lai Service)...\r\n")
	b.WriteString("rmdir /s /q \"%WORK_DIR%\" >nul 2>&1\r\n")
	b.WriteString("echo Hoan tat (ma thoat: %RC%).\r\n")
	b.WriteString("pause\r\n")
	b.WriteString("exit /b %RC%\r\n")
	return b.String()
}

// RenderInstallAgentCmd generates a standalone Windows Administrator .cmd script that installs
// and starts the persistent LanDeployAgent Windows Service with the server's Cluster Token embedded.
func RenderInstallAgentCmd(serverURL, token string) string {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	token = strings.TrimSpace(token)
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("setlocal EnableExtensions\r\n")
	b.WriteString("chcp 65001 >nul\r\n")
	b.WriteString("title LAN Deploy - Cai dat Windows Lab Agent (Dieu khien tu xa)\r\n")
	b.WriteString("\r\n")
	b.WriteString("net session >nul 2>&1\r\n")
	b.WriteString("if %errorlevel% neq 0 (\r\n")
	b.WriteString("  echo [LOI] Vui long nhap chuot phai chon \"Run as administrator\".\r\n")
	b.WriteString("  pause\r\n")
	b.WriteString("  exit /b 1\r\n")
	b.WriteString(")\r\n\r\n")
	b.WriteString(fmt.Sprintf("set \"SERVER_URL=%s\"\r\n", serverURL))
	b.WriteString(fmt.Sprintf("set \"AGENT_TOKEN=%s\"\r\n", token))
	b.WriteString("set \"INSTALL_DIR=" + contract.PostInstallWindowsBaseDir + "\"\r\n")
	b.WriteString("if not exist \"%INSTALL_DIR%\" mkdir \"%INSTALL_DIR%\"\r\n\r\n")
	b.WriteString("sc stop " + contract.WinAgentServiceName + " >nul 2>&1\r\n")
	b.WriteString("timeout /t 2 /nobreak >nul\r\n\r\n")
	b.WriteString("echo [1/3] Dang tu dong sua mang LAN ^& Firewall (Public sang Private, mo Ping ^& SMB 445)...\r\n")
	b.WriteString("powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command \"Get-NetConnectionProfile | Where-Object {$_.NetworkCategory -eq 'Public'} | Set-NetConnectionProfile -NetworkCategory Private\" >nul 2>&1\r\n")
	b.WriteString("sc config LanmanServer start= auto >nul 2>&1\r\n")
	b.WriteString("net start LanmanServer >nul 2>&1\r\n")
	b.WriteString("netsh advfirewall firewall delete rule name=\"LanDeploy-LAN-ICMPv4-In\" >nul 2>&1\r\n")
	b.WriteString("netsh advfirewall firewall add rule name=\"LanDeploy-LAN-ICMPv4-In\" dir=in action=allow protocol=icmpv4:8,any remoteip=localsubnet profile=any >nul 2>&1\r\n")
	b.WriteString("netsh advfirewall firewall delete rule name=\"LanDeploy-LAN-SMB-In\" >nul 2>&1\r\n")
	b.WriteString("netsh advfirewall firewall add rule name=\"LanDeploy-LAN-SMB-In\" dir=in action=allow protocol=TCP localport=445 remoteip=localsubnet profile=any >nul 2>&1\r\n")
	b.WriteString("netsh advfirewall firewall set rule group=\"File and Printer Sharing\" new enable=Yes >nul 2>&1\r\n")
	b.WriteString("echo [OK] Da mo mang LAN / Firewall / SMB 445.\r\n\r\n")
	b.WriteString("echo [2/3] Dang tai lan-deploy.exe tu %SERVER_URL%...\r\n")
	b.WriteString("curl.exe -fsSL \"%SERVER_URL%" + contract.RouteWinRunnerBinary + "\" -o \"%INSTALL_DIR%\\lan-deploy.exe\"\r\n")
	b.WriteString("if %errorlevel% neq 0 (\r\n")
	b.WriteString("  echo [LOI] Khong the tai lan-deploy.exe tu server.\r\n")
	b.WriteString("  pause\r\n")
	b.WriteString("  exit /b 1\r\n")
	b.WriteString(")\r\n\r\n")
	b.WriteString("echo [3/3] Dang cai dat ^& khoi chay Windows Service " + contract.WinAgentServiceName + "...\r\n")
	b.WriteString("\"%INSTALL_DIR%\\lan-deploy.exe\" winagent -install -server \"%SERVER_URL%\" -token \"%AGENT_TOKEN%\"\r\n")
	b.WriteString("if %errorlevel% neq 0 (\r\n")
	b.WriteString("  echo [LOI] Khong the cai dat Windows Service.\r\n")
	b.WriteString("  pause\r\n")
	b.WriteString("  exit /b 1\r\n")
	b.WriteString(")\r\n")
	b.WriteString("echo.\r\n")
	b.WriteString("echo [OK] May nay da san sang nhan lenh tu xa tu Web UI (co the go sach 1-click tu Web UI).\r\n")
	b.WriteString("pause\r\n")
	return b.String()
}

// RenderUninstallAgentCmd generates a standalone Windows Administrator .cmd script that stops,
// removes the LanDeployAgent Windows Service, terminates any lingering process, and deletes
// C:\ProgramData\LanDeploy cleanly (works even if the machine is offline or half-installed).
func RenderUninstallAgentCmd() string {
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("setlocal EnableExtensions\r\n")
	b.WriteString("chcp 65001 >nul\r\n")
	b.WriteString("title LAN Deploy - Go sach Windows Lab Agent\r\n")
	b.WriteString("\r\n")
	b.WriteString("net session >nul 2>&1\r\n")
	b.WriteString("if %errorlevel% neq 0 (\r\n")
	b.WriteString("  echo [LOI] Vui long nhap chuot phai chon \"Run as administrator\".\r\n")
	b.WriteString("  pause\r\n")
	b.WriteString("  exit /b 1\r\n")
	b.WriteString(")\r\n\r\n")
	b.WriteString("set \"INSTALL_DIR=" + contract.PostInstallWindowsBaseDir + "\"\r\n")
	b.WriteString("echo [1/3] Dang dung ^& go Windows Service " + contract.WinAgentServiceName + "...\r\n")
	b.WriteString("if exist \"%INSTALL_DIR%\\lan-deploy.exe\" (\r\n")
	b.WriteString("  \"%INSTALL_DIR%\\lan-deploy.exe\" winagent -uninstall\r\n")
	b.WriteString(")\r\n")
	b.WriteString("sc stop " + contract.WinAgentServiceName + " >nul 2>&1\r\n")
	b.WriteString("timeout /t 2 /nobreak >nul\r\n")
	b.WriteString("sc delete " + contract.WinAgentServiceName + " >nul 2>&1\r\n")
	b.WriteString("taskkill /F /IM lan-deploy.exe >nul 2>&1\r\n")
	b.WriteString("timeout /t 1 /nobreak >nul\r\n\r\n")
	b.WriteString("echo [2/3] Dang xoa thu muc cai dat %INSTALL_DIR%...\r\n")
	b.WriteString("if exist \"%INSTALL_DIR%\" rmdir /S /Q \"%INSTALL_DIR%\" >nul 2>&1\r\n\r\n")
	b.WriteString("echo [3/3] Dang kiem tra ket qua...\r\n")
	b.WriteString("sc query " + contract.WinAgentServiceName + " >nul 2>&1\r\n")
	b.WriteString("if %errorlevel% equ 0 (\r\n")
	b.WriteString("  echo [CANH BAO] Service " + contract.WinAgentServiceName + " dang cho Windows xoa khi khoi dong lai.\r\n")
	b.WriteString(") else (\r\n")
	b.WriteString("  echo [OK] Da go sach hoan toan Windows Service " + contract.WinAgentServiceName + " va thu muc cai dat.\r\n")
	b.WriteString(")\r\n")
	b.WriteString("pause\r\n")
	return b.String()
}
