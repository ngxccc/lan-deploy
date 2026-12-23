package server

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

const (
	winAgentOfflineAfter = 45 * time.Second
	winAgentPurgeAfter   = 24 * time.Hour
)

type winAgentRecord struct {
	status           contract.WinAgentStatus
	displayNameLower string
	pendingJob       *contract.WinAgentJob
	logText          string
}

type winAgentSnapshotCache struct {
	agents      []contract.WinAgentStatus
	onlineCount int
	busyCount   int
}

// WinAgentManager tracks already-installed Windows machines running `lan-deploy-agent.exe winagent`,
// queues remote batch jobs, stores capped execution logs, and builds filtered post-install manifests.
type WinAgentManager struct {
	mu        sync.RWMutex
	queue     *QueueManager
	agents    map[string]*winAgentRecord
	order     []string
	jobSeq    uint64
	nowFunc   func() time.Time
	snapCache atomic.Pointer[winAgentSnapshotCache]
	snapDirty atomic.Bool
}

// NewWinAgentManager constructs a WinAgentManager optionally linked to QueueManager for machine naming & config.
func NewWinAgentManager(queue *QueueManager) *WinAgentManager {
	m := &WinAgentManager{
		queue:   queue,
		agents:  make(map[string]*winAgentRecord),
		nowFunc: time.Now,
	}
	m.snapCache.Store(&winAgentSnapshotCache{agents: []contract.WinAgentStatus{}})
	return m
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
		if mi, ok := m.queue.KnownMachine(id); ok {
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
	rec.displayNameLower = strings.ToLower(displayName)
	rec.status.Registration = reg
	rec.status.LastSeen = now
	if rec.status.State == contract.WinAgentStateOffline || rec.status.State == "" {
		rec.status.State = contract.WinAgentStateOnline
	}
	m.snapDirty.Store(true)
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
	dirty := false
	if rec.status.State == contract.WinAgentStateOffline {
		rec.status.State = contract.WinAgentStateOnline
		dirty = true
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
		dirty = true
	}
	if dirty {
		m.snapDirty.Store(true)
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
			m.snapDirty.Store(true)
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
	m.snapDirty.Store(true)
	return cloneWinAgentStatus(rec.status), true
}

// SaveLog stores a capped log payload for the given Windows agent.
func (m *WinAgentManager) SaveLog(id, content string) bool {
	normID := normalizeClientID(id)
	content = string(contract.TrimUTF8Tail([]byte(content), contract.MaxPostInstallLogBytes))
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.agents[normID]
	if !ok {
		return false
	}
	rec.logText = content
	rec.status.HasLog = strings.TrimSpace(content) != ""
	rec.status.LastSeen = now
	m.snapDirty.Store(true)
	return true
}

// GetStatus returns the latest tracked WinAgentStatus for one agent ID.
func (m *WinAgentManager) GetStatus(id string) (contract.WinAgentStatus, bool) {
	normID := normalizeClientID(id)
	if normID == "" {
		return contract.WinAgentStatus{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, ok := m.agents[normID]
	if !ok {
		return contract.WinAgentStatus{}, false
	}
	return cloneWinAgentStatus(rec.status), true
}

func (m *WinAgentManager) GetLog(id string) (string, bool) {
	normID := normalizeClientID(id)
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, ok := m.agents[normID]
	if !ok {
		return "", false
	}
	return rec.logText, true
}

// Dispatch queues a remote job (manifest groups or reboot/shutdown/uninstall) to all requested agents.
func (m *WinAgentManager) Dispatch(
	req contract.WinAgentDispatchRequest,
	cfg contract.DeployConfig,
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
		contract.WinAgentActionUWFUnfreeze,
		contract.WinAgentActionRunScript,
		contract.WinAgentActionCollectFiles:
	default:
		return contract.WinAgentDispatchResponse{}, fmt.Errorf("hành động không hợp lệ: %q", req.Action)
	}

	if len(req.AgentIDs) == 0 {
		return contract.WinAgentDispatchResponse{}, fmt.Errorf("vui lòng chọn ít nhất 1 máy Windows")
	}

	var normalizedScript *contract.WinAgentScriptPayload
	if action == contract.WinAgentActionRunScript {
		if req.Script == nil || strings.TrimSpace(req.Script.Content) == "" {
			return contract.WinAgentDispatchResponse{}, fmt.Errorf("vui lòng nhập nội dung script cần thực thi")
		}
		if len(req.Script.Content) > contract.MaxWinAgentInlineScriptBytes {
			return contract.WinAgentDispatchResponse{}, fmt.Errorf("nội dung script vượt quá giới hạn %d KiB", contract.MaxWinAgentInlineScriptBytes/1024)
		}
		shell := strings.ToLower(strings.TrimSpace(req.Script.Shell))
		if shell == "" {
			shell = "powershell"
		}
		if shell != "powershell" && shell != "cmd" {
			return contract.WinAgentDispatchResponse{}, fmt.Errorf("shell không hợp lệ: %q (chỉ hỗ trợ powershell hoặc cmd)", req.Script.Shell)
		}
		timeoutSec := req.Script.TimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = 300
		} else if timeoutSec > 1800 {
			timeoutSec = 1800
		}
		normalizedScript = &contract.WinAgentScriptPayload{
			Shell:          shell,
			Content:        req.Script.Content,
			TimeoutSeconds: timeoutSec,
		}
	}

	var normalizedCollect *contract.WinAgentCollectPayload
	if action == contract.WinAgentActionCollectFiles {
		if req.Collect == nil {
			return contract.WinAgentDispatchResponse{}, fmt.Errorf("vui lòng nhập ít nhất 1 đường dẫn file/thư mục cần thu thập")
		}
		var paths []string
		seenPaths := make(map[string]bool)
		for _, rawPath := range req.Collect.Paths {
			p := strings.TrimSpace(rawPath)
			if p == "" || seenPaths[p] {
				continue
			}
			seenPaths[p] = true
			paths = append(paths, p)
		}
		if len(paths) == 0 {
			return contract.WinAgentDispatchResponse{}, fmt.Errorf("vui lòng nhập ít nhất 1 đường dẫn file/thư mục cần thu thập")
		}
		maxMB := req.Collect.MaxSizeMB
		if maxMB <= 0 {
			maxMB = contract.DefaultWinAgentCollectMaxMB
		} else if maxMB > contract.MaxWinAgentCollectMaxMB {
			maxMB = contract.MaxWinAgentCollectMaxMB
		}
		maxFiles := req.Collect.MaxFiles
		if maxFiles <= 0 {
			maxFiles = contract.DefaultWinAgentCollectMaxFiles
		} else if maxFiles > contract.MaxWinAgentCollectMaxFiles {
			maxFiles = contract.MaxWinAgentCollectMaxFiles
		}
		normalizedCollect = &contract.WinAgentCollectPayload{
			Paths:     paths,
			Label:     trimMax(req.Collect.Label, 80),
			MaxSizeMB: maxMB,
			MaxFiles:  maxFiles,
		}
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
	offlineTransition := false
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
			if rec.status.State != contract.WinAgentStateOffline {
				rec.status.State = contract.WinAgentStateOffline
				offlineTransition = true
			}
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
		} else if action == contract.WinAgentActionRunScript && normalizedScript != nil {
			scriptCopy := *normalizedScript
			job.Script = &scriptCopy
		} else if action == contract.WinAgentActionCollectFiles && normalizedCollect != nil {
			collectCopy := *normalizedCollect
			collectCopy.Paths = append([]string(nil), normalizedCollect.Paths...)
			job.Collect = &collectCopy
		}
		rec.pendingJob = job
		resp.Dispatched++
	}
	if offlineTransition {
		m.snapDirty.Store(true)
	}
	return resp, nil
}

func (m *WinAgentManager) needsSnapshotTransition(snap *winAgentSnapshotCache, now time.Time) bool {
	for i := range snap.agents {
		age := now.Sub(snap.agents[i].LastSeen)
		if age > winAgentPurgeAfter {
			return true
		}
		if age > winAgentOfflineAfter && snap.agents[i].State != contract.WinAgentStateOffline {
			return true
		}
	}
	return false
}

func (m *WinAgentManager) rebuildSnapshotLocked(now time.Time) *winAgentSnapshotCache {
	keptOrder := m.order[:0]
	onlineCount := 0
	busyCount := 0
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
	}
	m.order = keptOrder

	sort.SliceStable(m.order, func(i, j int) bool {
		return m.agents[m.order[i]].displayNameLower < m.agents[m.order[j]].displayNameLower
	})
	agents := make([]contract.WinAgentStatus, 0, len(m.order))
	for _, id := range m.order {
		agents = append(agents, cloneWinAgentStatus(m.agents[id].status))
	}
	snap := &winAgentSnapshotCache{
		agents:      agents,
		onlineCount: onlineCount,
		busyCount:   busyCount,
	}
	m.snapCache.Store(snap)
	m.snapDirty.Store(false)
	return snap
}

// Snapshot returns a sorted list of tracked Windows agents and live online/busy counters.
// Fast path is wait-free via atomic.Pointer and avoids locking or sorting unless a mutation
// occurred or an agent crosses an offline/purge time boundary.
func (m *WinAgentManager) Snapshot() (agents []contract.WinAgentStatus, onlineCount int, busyCount int) {
	now := m.now()
	if !m.snapDirty.Load() {
		if snap := m.snapCache.Load(); snap != nil && !m.needsSnapshotTransition(snap, now) {
			return snap.agents, snap.onlineCount, snap.busyCount
		}
	}

	m.mu.Lock()
	snap := m.rebuildSnapshotLocked(now)
	m.mu.Unlock()
	return snap.agents, snap.onlineCount, snap.busyCount
}

// BuildCustomWinAgentManifest builds a PostInstallManifest directly from explicit per-item selections
// chosen in the "Máy Windows (Online)" tab without altering the saved PXE post-install config.
func BuildCustomWinAgentManifest(
	sel *contract.WinAgentCustomSelection,
	model string,
	cfg contract.DeployConfig,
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
	cfg contract.DeployConfig,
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
// lan-deploy-agent.exe to %TEMP%, runs selected post-install groups once, and removes all temp files (0 service).
func RenderOneShotCmd(serverURL, token string) string {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	token = strings.TrimSpace(token)
	b := newCmdScript("LAN Deploy - Cai dat 1-Click cho may da cai Windows (Khong cai Service)", false)
	b.RequireAdmin(`[LOI] Vui long nhap chuot phai chon "Run as administrator".`)
	b.Linef(`set "SERVER_URL=%s"`, serverURL)
	b.Linef(`set "AGENT_TOKEN=%s"`, token)
	b.Line(`set "GROUPS=%~1"`)
	b.Line(`if "%GROUPS%"=="" (`)
	b.EchoIndent("  ", "============================================================")
	b.EchoIndent("  ", "  LAN DEPLOY - CHAY 1 LAN KHONG CAI SERVICE (0 SERVICE THUA)")
	b.EchoIndent("  ", "============================================================")
	b.EchoIndent("  ", "  1. Chi cai Driver (theo Model may + Windows Update)")
	b.EchoIndent("  ", "  2. Chi cai Phan mem, Office 365 & Script")
	b.EchoIndent("  ", "  3. Chi chay Tien ich Windows (30 tac vu)")
	b.EchoIndent("  ", "  4. Chay TOAN BO (Driver + Phan mem/Office + Tien ich)")
	b.EchoIndent("  ", "  5. Chi sua mang LAN / Firewall")
	b.EchoIndent("  ", "============================================================")
	b.Line(`  set /p "CHOICE=Chon che do (1-5, mac dinh 4): "`)
	b.Line(`  if "%CHOICE%"=="1" set "GROUPS=drivers"`)
	b.Line(`  if "%CHOICE%"=="2" set "GROUPS=apps"`)
	b.Line(`  if "%CHOICE%"=="3" set "GROUPS=utilities"`)
	b.Line(`  if "%CHOICE%"=="5" set "GROUPS=lan_fix"`)
	b.Line(`  if "%GROUPS%"=="" set "GROUPS=all"`)
	b.Line(")")
	b.Blank()
	b.Line(`set "WORK_DIR=%TEMP%\LanDeployOneShot"`)
	b.Line(`if exist "%WORK_DIR%" rmdir /s /q "%WORK_DIR%"`)
	b.Line(`mkdir "%WORK_DIR%"`)
	b.Echo("[1/3] Dang tai lan-deploy-agent.exe tu %SERVER_URL%...")
	b.Line(`curl.exe -fsSL "%SERVER_URL%` + contract.RouteWinRunnerBinary + `" -o "%WORK_DIR%\lan-deploy-agent.exe"`)
	b.Line("if %errorlevel% neq 0 (")
	b.EchoIndent("  ", "[LOI] Khong the tai lan-deploy-agent.exe tu server.")
	b.Line(`  rmdir /s /q "%WORK_DIR%" >nul 2>&1`)
	b.Line("  pause")
	b.Line("  exit /b 1")
	b.Line(")")
	b.Blank()
	b.Echo("[2/3] Dang thuc thi nhom tac vu: %GROUPS%...")
	b.Line(`"%WORK_DIR%\lan-deploy-agent.exe" winagent -oneshot -server "%SERVER_URL%" -token "%AGENT_TOKEN%" -groups "%GROUPS%"`)
	b.Line(`set "RC=%errorlevel%"`)
	b.Blank()
	b.Echo("[3/3] Dang don sach file tam (khong de lai Service)...")
	b.Line(`rmdir /s /q "%WORK_DIR%" >nul 2>&1`)
	b.Echo("Hoan tat (ma thoat: %RC%).")
	b.Line("pause")
	b.Line("exit /b %RC%")
	return b.String()
}

// RenderInstallAgentCmd generates a standalone Windows Administrator .cmd script that installs
// and starts the persistent LanDeployAgent Windows Service with the server's Cluster Token embedded.
func RenderInstallAgentCmd(serverURL, token string) string {
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	token = strings.TrimSpace(token)
	b := newCmdScript("LAN Deploy - Cai dat Windows Lab Agent (Dieu khien tu xa)", false)
	b.RequireAdmin(`[LOI] Vui long nhap chuot phai chon "Run as administrator".`)
	b.Linef(`set "SERVER_URL=%s"`, serverURL)
	b.Linef(`set "AGENT_TOKEN=%s"`, token)
	b.Line(`set "INSTALL_DIR=` + contract.PostInstallWindowsBaseDir + `"`)
	b.Line(`if not exist "%INSTALL_DIR%" mkdir "%INSTALL_DIR%"`)
	b.Blank()
	b.Line("sc stop " + contract.WinAgentServiceName + " >nul 2>&1")
	b.Line("timeout /t 2 /nobreak >nul")
	b.Blank()
	b.Echo("[1/3] Dang tu dong sua mang LAN & Firewall (Public sang Private, mo Ping & SMB 445)...")
	b.PowerShell("Get-NetConnectionProfile | Where-Object {$_.NetworkCategory -eq 'Public'} | Set-NetConnectionProfile -NetworkCategory Private", true)
	b.Line("sc config LanmanServer start= auto >nul 2>&1")
	b.Line("net start LanmanServer >nul 2>&1")
	b.Line(`netsh advfirewall firewall delete rule name="LanDeploy-LAN-ICMPv4-In" >nul 2>&1`)
	b.Line(`netsh advfirewall firewall add rule name="LanDeploy-LAN-ICMPv4-In" dir=in action=allow protocol=icmpv4:8,any remoteip=localsubnet profile=any >nul 2>&1`)
	b.Line(`netsh advfirewall firewall delete rule name="LanDeploy-LAN-SMB-In" >nul 2>&1`)
	b.Line(`netsh advfirewall firewall add rule name="LanDeploy-LAN-SMB-In" dir=in action=allow protocol=TCP localport=445 remoteip=localsubnet profile=any >nul 2>&1`)
	b.Line(`netsh advfirewall firewall set rule group="File and Printer Sharing" new enable=Yes >nul 2>&1`)
	b.Echo("[OK] Da mo mang LAN / Firewall / SMB 445.")
	b.Blank()
	b.Echo("[2/3] Dang tai lan-deploy-agent.exe tu %SERVER_URL%...")
	b.Line(`curl.exe -fsSL "%SERVER_URL%` + contract.RouteWinRunnerBinary + `" -o "%INSTALL_DIR%\lan-deploy-agent.exe"`)
	b.Line("if %errorlevel% neq 0 (")
	b.EchoIndent("  ", "[LOI] Khong the tai lan-deploy-agent.exe tu server.")
	b.Line("  pause")
	b.Line("  exit /b 1")
	b.Line(")")
	b.Blank()
	b.Echo("[3/3] Dang cai dat & khoi chay Windows Service " + contract.WinAgentServiceName + "...")
	b.Line(`"%INSTALL_DIR%\lan-deploy-agent.exe" winagent -install -server "%SERVER_URL%" -token "%AGENT_TOKEN%"`)
	b.Line("if %errorlevel% neq 0 (")
	b.EchoIndent("  ", "[LOI] Khong the cai dat Windows Service.")
	b.Line("  pause")
	b.Line("  exit /b 1")
	b.Line(")")
	b.Echo("")
	b.Echo("[OK] May nay da san sang nhan lenh tu xa tu Web UI (co the go sach 1-click tu Web UI).")
	b.Line("pause")
	return b.String()
}

// RenderUninstallAgentCmd generates a standalone Windows Administrator .cmd script that stops,
// removes the LanDeployAgent Windows Service, terminates any lingering process, and deletes
// C:\ProgramData\LanDeploy cleanly (works even if the machine is offline or half-installed).
func RenderUninstallAgentCmd() string {
	b := newCmdScript("LAN Deploy - Go sach Windows Lab Agent", false)
	b.RequireAdmin(`[LOI] Vui long nhap chuot phai chon "Run as administrator".`)
	b.Line(`set "INSTALL_DIR=` + contract.PostInstallWindowsBaseDir + `"`)
	b.Echo("[1/3] Dang dung & go Windows Service " + contract.WinAgentServiceName + "...")
	b.Line(`if exist "%INSTALL_DIR%\lan-deploy-agent.exe" (`)
	b.Line(`  "%INSTALL_DIR%\lan-deploy-agent.exe" winagent -uninstall`)
	b.Line(")")
	b.Line("sc stop " + contract.WinAgentServiceName + " >nul 2>&1")
	b.Line("timeout /t 2 /nobreak >nul")
	b.Line("sc delete " + contract.WinAgentServiceName + " >nul 2>&1")
	b.Line("taskkill /F /IM lan-deploy-agent.exe >nul 2>&1")
	b.Line("timeout /t 1 /nobreak >nul")
	b.Blank()
	b.Echo("[2/3] Dang xoa thu muc cai dat %INSTALL_DIR%...")
	b.Line(`if exist "%INSTALL_DIR%" rmdir /S /Q "%INSTALL_DIR%" >nul 2>&1`)
	b.Blank()
	b.Echo("[3/3] Dang kiem tra ket qua...")
	b.Line("sc query " + contract.WinAgentServiceName + " >nul 2>&1")
	b.Line("if %errorlevel% equ 0 (")
	b.EchoIndent("  ", "[CANH BAO] Service "+contract.WinAgentServiceName+" dang cho Windows xoa khi khoi dong lai.")
	b.Line(") else (")
	b.EchoIndent("  ", "[OK] Da go sach hoan toan Windows Service "+contract.WinAgentServiceName+" va thu muc cai dat.")
	b.Line(")")
	b.Line("pause")
	return b.String()
}
