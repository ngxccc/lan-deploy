package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

var (
	errClientTerminal        = errors.New("client already in terminal state")
	errClientNotFound        = errors.New("client not found")
	errClientLogInvalidState = errors.New("client state does not accept post-install logs")
	ErrConfigPersist         = errors.New("failed to persist config")
)

const (
	clientLogTruncatedBanner = "[... log truncated to last 64 KiB ...]\n"

	// DefaultClientStaleTimeout is how long a live-polling PXE client may go
	// without heartbeating before being removed from the dashboard.
	DefaultClientStaleTimeout = 15 * time.Second
	// DefaultClientReapInterval is how often the background stale-client reaper runs.
	DefaultClientReapInterval = 5 * time.Second
)

type clientLogEntry struct {
	text      string
	sizeBytes int
	truncated bool
	updatedAt time.Time
}

// QueueManager manages registered PXE clients, safety-gate approvals, Smart Concurrency Queue,
// SMB configuration, and Multicast wave batching.
type QueueManager struct {
	mu                sync.RWMutex
	dhcpMode          protocol.DHCPMode
	config            protocol.DeployConfig
	scanner           *Scanner
	smbDetector       *SMBDetector
	multicastMgr      *MulticastManager
	serverIP          string
	ifaceName         string
	clients           map[string]*protocol.ClientStatus
	clientOrder       []string
	waitQueue         []string
	clientTasks       map[string]string                  // clientID -> current TaskID
	clientMulticast   map[string]*protocol.MulticastTask // clientID -> active multicast wave task
	clientLogs        map[string]clientLogEntry
	activeWaveID      string
	activeWaveImage   string
	activeWavePort    int
	activeWaveClients map[string]bool
	waveSeq           uint64
	lastWaveErr       string
	configSaveFn      func(protocol.DeployConfig) error
	configPersisted   bool
	configRestored    bool
	nextHostSeq       int
	taskSeq           uint64
	anonClientID      uint64

	observerSeq uint64
	observers   map[uint64]func()
}

// NewQueueManager creates a thread-safe QueueManager with safety-gate enforcement.
func NewQueueManager(mode protocol.DHCPMode, cfg protocol.DeployConfig, scanner *Scanner) *QueueManager {
	if mode != protocol.DHCPModeStandalone {
		mode = protocol.DHCPModeProxy
	}
	cfg = normalizeConfig(cfg)
	// Safety gate: ProxyDHCP must never allow AutoApprove.
	if mode == protocol.DHCPModeProxy {
		cfg.AutoApprove = false
	}

	return &QueueManager{
		dhcpMode:          mode,
		config:            cfg,
		scanner:           scanner,
		smbDetector:       NewSMBDetector(),
		clients:           make(map[string]*protocol.ClientStatus),
		clientOrder:       make([]string, 0),
		waitQueue:         make([]string, 0),
		clientTasks:       make(map[string]string),
		clientMulticast:   make(map[string]*protocol.MulticastTask),
		clientLogs:        make(map[string]clientLogEntry),
		activeWaveClients: make(map[string]bool),
		nextHostSeq:       cfg.HostnameStartNum,
		observers:         make(map[uint64]func()),
	}
}

// SetNetworkIdentity records the server's LAN IP and interface name for multicast wave coordination.
func (q *QueueManager) SetNetworkIdentity(serverIP, ifaceName string) {
	q.mu.Lock()
	q.serverIP = strings.TrimSpace(serverIP)
	q.ifaceName = strings.TrimSpace(ifaceName)
	q.mu.Unlock()
}

// SetSMBDetector overrides the SMB share auto-detector (useful in tests).
func (q *QueueManager) SetSMBDetector(det *SMBDetector) {
	q.mu.Lock()
	q.smbDetector = det
	q.mu.Unlock()
}

// SetMulticastManager attaches a MulticastManager and subscribes to its wave exit lifecycle.
func (q *QueueManager) SetMulticastManager(mgr *MulticastManager) {
	q.mu.Lock()
	q.multicastMgr = mgr
	q.mu.Unlock()
	if mgr != nil {
		mgr.SetOnExit(q.onMulticastExit)
	}
}

// SetConfigSaver registers an atomic persistence callback invoked before committing config updates.
func (q *QueueManager) SetConfigSaver(fn func(protocol.DeployConfig) error) {
	q.mu.Lock()
	q.configSaveFn = fn
	q.configPersisted = fn != nil
	q.mu.Unlock()
}

// SetConfigStatus records whether server config persistence is active and whether config.json was restored at startup.
func (q *QueueManager) SetConfigStatus(persisted, restored bool) {
	q.mu.Lock()
	q.configPersisted = persisted
	q.configRestored = restored
	q.mu.Unlock()
}

// Subscribe registers an observer invoked after queue/config mutations (outside internal locks).
// Call the returned unsubscribe function to detach the observer cleanly.
func (q *QueueManager) Subscribe(fn func()) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	q.mu.Lock()
	q.observerSeq++
	id := q.observerSeq
	q.observers[id] = fn
	q.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			delete(q.observers, id)
			q.mu.Unlock()
		})
	}
}

func (q *QueueManager) snapshotObserversLocked() []func() {
	if len(q.observers) == 0 {
		return nil
	}
	out := make([]func(), 0, len(q.observers))
	for _, fn := range q.observers {
		out = append(out, fn)
	}
	return out
}

func notifyObservers(obs []func()) {
	for _, fn := range obs {
		fn()
	}
}

func sanitizeSMBShareURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) >= 4 && strings.EqualFold(s[:4], "smb:") {
		s = s[4:]
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimLeft(s, "/")
	s = strings.TrimRight(s, "/")
	if s == "" {
		return ""
	}
	return "//" + s
}

func normalizeConfig(cfg protocol.DeployConfig) protocol.DeployConfig {
	def := protocol.DefaultDeployConfig()
	if cfg.Engine == "" {
		cfg.Engine = def.Engine
	}
	if cfg.LayoutMode == "" {
		cfg.LayoutMode = def.LayoutMode
	}
	if cfg.CSizeGB <= 0 {
		cfg.CSizeGB = def.CSizeGB
	}
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = def.MaxConcurrency
	}
	if cfg.MaxConcurrency > 20 {
		cfg.MaxConcurrency = 20
	}
	if cfg.HostnamePrefix == "" {
		cfg.HostnamePrefix = def.HostnamePrefix
	}
	if cfg.HostnameStartNum < 1 {
		cfg.HostnameStartNum = def.HostnameStartNum
	}
	if cfg.PostAction == "" {
		cfg.PostAction = def.PostAction
	}
	if cfg.TBIImagePartID == "" {
		cfg.TBIImagePartID = def.TBIImagePartID
	}
	cfg.SMBShareURL = sanitizeSMBShareURL(cfg.SMBShareURL)
	cfg.SMBUsername = strings.TrimSpace(cfg.SMBUsername)
	if cfg.SMBShareURL == "" {
		cfg.SMBPassword = ""
	}
	cfg.HasSMBPassword = false
	cfg.ClearSMBPassword = false

	if cfg.MulticastMinClients <= 0 {
		cfg.MulticastMinClients = def.MulticastMinClients
	}
	if cfg.MulticastWaitSec <= 0 {
		cfg.MulticastWaitSec = def.MulticastWaitSec
	}
	if cfg.MulticastPortBase <= 0 {
		cfg.MulticastPortBase = def.MulticastPortBase
	}
	cfg.MulticastMaxBitrate = strings.TrimSpace(cfg.MulticastMaxBitrate)

	cfg.PostInstall = cfg.PostInstall.Normalize()
	return cloneConfig(cfg)
}

func cloneConfig(cfg protocol.DeployConfig) protocol.DeployConfig {
	out := cfg
	if cfg.PostInstall.Scripts != nil {
		out.PostInstall.Scripts = make([]string, len(cfg.PostInstall.Scripts))
		copy(out.PostInstall.Scripts, cfg.PostInstall.Scripts)
	}
	if cfg.PostInstall.DriverModelRules != nil {
		out.PostInstall.DriverModelRules = make([]protocol.ModelDriverRule, len(cfg.PostInstall.DriverModelRules))
		copy(out.PostInstall.DriverModelRules, cfg.PostInstall.DriverModelRules)
	}
	return out
}

func maskConfigSecrets(cfg protocol.DeployConfig) protocol.DeployConfig {
	out := cloneConfig(cfg)
	out.HasSMBPassword = out.SMBPassword != ""
	out.SMBPassword = ""
	out.ClearSMBPassword = false
	return out
}

func validateDeployConfig(mode protocol.DHCPMode, cfg protocol.DeployConfig) error {
	if mode == protocol.DHCPModeProxy && cfg.AutoApprove {
		return errors.New("không thể bật Auto-Approve khi đang chạy chế độ ProxyDHCP (bảo vệ máy lạ trong mạng LAN)")
	}
	if cfg.MaxConcurrency < 1 || cfg.MaxConcurrency > 20 {
		return errors.New("số máy bung đồng thời (MaxConcurrency) phải từ 1 đến 20")
	}
	if cfg.LayoutMode != "" && cfg.LayoutMode != protocol.LayoutSplitCD && cfg.LayoutMode != protocol.LayoutFullC {
		return fmt.Errorf("chế độ chia ổ đĩa không hợp lệ: %s", cfg.LayoutMode)
	}
	if cfg.PostAction != "" && cfg.PostAction != protocol.PostActionReboot && cfg.PostAction != protocol.PostActionShutdown && cfg.PostAction != protocol.PostActionIdle {
		return fmt.Errorf("hành động sau khi bung không hợp lệ: %s", cfg.PostAction)
	}
	if strings.ContainsAny(cfg.SMBShareURL, "\r\n\x00") {
		return errors.New("địa chỉ SMB Share URL chứa ký tự điều khiển không hợp lệ")
	}
	if trimmedSMB := strings.TrimSpace(cfg.SMBShareURL); trimmedSMB != "" {
		norm := sanitizeSMBShareURL(trimmedSMB)
		parts := strings.Split(strings.TrimPrefix(norm, "//"), "/")
		if len(parts) < 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return fmt.Errorf("địa chỉ SMB Share URL không hợp lệ (%q): dùng dạng //IP-May-Chu/TenShare (ví dụ //172.168.2.207/images)", cfg.SMBShareURL)
		}
	}
	if strings.ContainsAny(cfg.SMBUsername, "\r\n\x00") {
		return errors.New("tài khoản SMB chứa ký tự điều khiển không hợp lệ")
	}
	if strings.ContainsAny(cfg.SMBPassword, "\r\n\x00") {
		return errors.New("mật khẩu SMB chứa ký tự điều khiển không hợp lệ")
	}
	if cfg.MulticastMinClients != 0 && (cfg.MulticastMinClients < 1 || cfg.MulticastMinClients > 100) {
		return errors.New("số máy tối thiểu để phát Multicast phải từ 1 đến 100")
	}
	if cfg.MulticastWaitSec != 0 && (cfg.MulticastWaitSec < 5 || cfg.MulticastWaitSec > 600) {
		return errors.New("thời gian chờ Multicast (WaitSec) phải từ 5 đến 600 giây")
	}
	if cfg.MulticastPortBase != 0 && (cfg.MulticastPortBase < 1024 || cfg.MulticastPortBase > 65500 || cfg.MulticastPortBase%2 != 0) {
		return errors.New("cổng UDP Multicast (PortBase) phải là số chẵn từ 1024 đến 65500")
	}
	if err := deploy.ValidateMulticastBitrate(cfg.MulticastMaxBitrate); err != nil {
		return err
	}
	if err := deploy.ValidatePostInstallConfig(cfg.PostInstall); err != nil {
		return fmt.Errorf("cấu hình Post-Install không hợp lệ: %w", err)
	}
	return nil
}

// DHCPMode returns the active DHCP operating mode.
func (q *QueueManager) DHCPMode() protocol.DHCPMode {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return q.dhcpMode
}

// Config returns a copy of the active DeployConfig (including persisted SMB credentials for internal callers).
func (q *QueueManager) Config() protocol.DeployConfig {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return cloneConfig(q.config)
}

// MaskedConfig returns a copy of DeployConfig safe for Web UI REST/SSE responses with SMBPassword redacted.
func (q *QueueManager) MaskedConfig() protocol.DeployConfig {
	q.mu.RLock()
	defer q.mu.RUnlock()
	return maskConfigSecrets(q.config)
}

// UpdateConfig validates and applies new deployment settings.
// In ProxyDHCP mode, enabling AutoApprove is strictly rejected.
func (q *QueueManager) UpdateConfig(cfg protocol.DeployConfig) error {
	q.mu.Lock()

	if err := validateDeployConfig(q.dhcpMode, cfg); err != nil {
		q.mu.Unlock()
		return err
	}

	// Preserve saved SMB password when omitted unless explicitly cleared or SMBShareURL is emptied.
	if cfg.ClearSMBPassword || strings.TrimSpace(cfg.SMBShareURL) == "" {
		cfg.SMBPassword = ""
	} else if cfg.SMBPassword == "" && q.config.SMBPassword != "" {
		cfg.SMBPassword = q.config.SMBPassword
	}

	prevStart := q.config.HostnameStartNum
	cfg = normalizeConfig(cfg)
	if q.dhcpMode == protocol.DHCPModeProxy {
		cfg.AutoApprove = false
	}

	// Sync engine with scanned image if available.
	if q.scanner != nil && cfg.ImageName != "" {
		if img, ok := q.scanner.FindImage(cfg.ImageName); ok {
			cfg.Engine = img.Engine
		}
	}

	// Persist before committing in-memory state so disk errors never leave mutated config or promoted slots.
	if q.configSaveFn != nil {
		if err := q.configSaveFn(cloneConfig(cfg)); err != nil {
			q.mu.Unlock()
			return fmt.Errorf("%w: %v", ErrConfigPersist, err)
		}
	}

	q.config = cfg
	if cfg.HostnameStartNum != prevStart {
		q.nextHostSeq = cfg.HostnameStartNum
	}

	// Increasing MaxConcurrency or toggling Multicast can immediately promote waiting clients.
	q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return nil
}

// RegisterClient registers or refreshes a PXE-booted client and evaluates the safety gate.
func (q *QueueManager) RegisterClient(reg protocol.ClientRegistration) protocol.ClientStatus {
	q.mu.Lock()

	now := time.Now()
	id := normalizeClientID(reg.MAC)
	if id == "" {
		q.anonClientID++
		if strings.TrimSpace(reg.IP) != "" {
			id = "ip-" + strings.ReplaceAll(strings.TrimSpace(reg.IP), ".", "-")
		} else {
			id = fmt.Sprintf("client-%d", q.anonClientID)
		}
	}

	internalDisks := deploy.SelectInternalDisks(reg.Disks)
	selectedDisk := ""
	if len(internalDisks) > 0 {
		selectedDisk = internalDisks[0].Path
	}

	warnings := buildClientWarnings(reg, internalDisks, selectedDisk, q.config)

	existing, exists := q.clients[id]
	if exists && (existing.State == protocol.StateQueued || existing.State == protocol.StateDeploying || existing.State == protocol.StatePostDeploy || existing.State == protocol.StatePostInstall || existing.State == protocol.StateFailed) {
		// Preserve active/queued/failed lifecycle so errors stay visible until operator retries; refresh hardware/heartbeat metadata.
		existing.Registration = cloneRegistration(reg)
		existing.LastSeen = now
		existing.Warnings = warnings
		if existing.TargetDisk == "" {
			existing.TargetDisk = selectedDisk
		}
		out := cloneClientStatus(existing)
		obs := q.snapshotObserversLocked()
		q.mu.Unlock()
		notifyObservers(obs)
		return out
	}

	var status *protocol.ClientStatus
	if exists {
		status = existing
		status.Registration = cloneRegistration(reg)
		status.LastSeen = now
		status.State = protocol.StatePendingApproval
		status.QueuePosition = 0
		status.ProgressPercent = 0
		status.SpeedMBps = 0
		status.ErrorMessage = ""
		status.StartedAt = nil
		status.FinishedAt = nil
		status.HasPostInstallLog = false
		status.PostInstallLogUpdatedAt = nil
		delete(q.clientLogs, status.ID)
		delete(q.clientMulticast, status.ID)
		delete(q.activeWaveClients, status.ID)
		if status.TargetDisk == "" || !diskExists(internalDisks, status.TargetDisk) {
			status.TargetDisk = selectedDisk
		}
		status.Warnings = buildClientWarnings(reg, internalDisks, status.TargetDisk, q.config)
		status.CurrentStep = "Đang chờ quản trị viên duyệt"
	} else {
		status = &protocol.ClientStatus{
			ID:           id,
			Registration: cloneRegistration(reg),
			State:        protocol.StatePendingApproval,
			TargetDisk:   selectedDisk,
			CurrentStep:  "Đang chờ quản trị viên duyệt",
			Warnings:     warnings,
			FirstSeen:    now,
			LastSeen:     now,
		}
		q.clients[id] = status
		q.clientOrder = append(q.clientOrder, id)
	}

	// Safety Gate: ONLY auto-approve when Standalone DHCP + AutoApprove enabled + internal disk found + selected image ready.
	if q.dhcpMode == protocol.DHCPModeStandalone &&
		q.config.AutoApprove &&
		len(internalDisks) > 0 &&
		q.isSelectedImageReadyLocked() {
		q.enqueueApprovedLocked(status, status.TargetDisk, "")
		q.scheduleLocked()
	}

	out := cloneClientStatus(status)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return out
}

// ApproveClient moves a pending (or previously failed/rejected) client into the deployment queue.
func (q *QueueManager) ApproveClient(clientID, targetDisk, customHostname string) error {
	q.mu.Lock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	if c.State != protocol.StatePendingApproval && c.State != protocol.StateRejected && c.State != protocol.StateFailed {
		q.mu.Unlock()
		return fmt.Errorf("máy trạm %s đang ở trạng thái %s, không thể duyệt lại", c.ID, c.State)
	}

	disk := strings.TrimSpace(targetDisk)
	if disk == "" {
		disk = c.TargetDisk
	}
	if disk == "" {
		q.mu.Unlock()
		return fmt.Errorf("máy trạm %s chưa có ổ cứng gắn trong hợp lệ để bung ảnh", c.ID)
	}

	// Recalculate warnings for the explicitly chosen disk.
	internalDisks := deploy.SelectInternalDisks(c.Registration.Disks)
	c.Warnings = buildClientWarnings(c.Registration, internalDisks, disk, q.config)

	q.enqueueApprovedLocked(c, disk, customHostname)
	q.scheduleLocked()

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return nil
}

// ApproveAll approves all clients currently waiting in StatePendingApproval that have a valid internal disk.
func (q *QueueManager) ApproveAll() int {
	q.mu.Lock()

	approved := 0
	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok || c.State != protocol.StatePendingApproval {
			continue
		}
		if strings.TrimSpace(c.TargetDisk) == "" {
			continue
		}
		q.enqueueApprovedLocked(c, c.TargetDisk, "")
		approved++
	}

	if approved > 0 {
		q.scheduleLocked()
	}
	var obs []func()
	if approved > 0 {
		obs = q.snapshotObserversLocked()
	}
	q.mu.Unlock()

	notifyObservers(obs)
	return approved
}

// RejectClient rejects a client and frees any queue/active slot it held.
func (q *QueueManager) RejectClient(clientID string) error {
	q.mu.Lock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	now := time.Now()
	c.State = protocol.StateRejected
	c.QueuePosition = 0
	c.CurrentStep = "Đã từ chối"
	c.FinishedAt = &now
	delete(q.clientMulticast, c.ID)
	delete(q.activeWaveClients, c.ID)
	q.removeFromWaitQueueLocked(c.ID)
	q.scheduleLocked()

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return nil
}

// CancelClient cancels a queued or active deployment and immediately promotes the next waiting client.
func (q *QueueManager) CancelClient(clientID string) error {
	q.mu.Lock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	now := time.Now()
	c.State = protocol.StateFailed
	c.QueuePosition = 0
	c.SpeedMBps = 0
	c.CurrentStep = "Đã hủy bởi quản trị viên"
	c.ErrorMessage = "Tác vụ đã bị hủy thủ công"
	c.FinishedAt = &now
	delete(q.clientMulticast, c.ID)
	delete(q.activeWaveClients, c.ID)
	q.removeFromWaitQueueLocked(c.ID)
	q.scheduleLocked()

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return nil
}

// ForceStartMulticast immediately launches a Multicast wave for all currently queued clients,
// even if fewer than MulticastMinClients are waiting.
func (q *QueueManager) ForceStartMulticast() (sessionID string, clientCount int, err error) {
	q.mu.Lock()
	if !q.config.MulticastEnabled {
		q.mu.Unlock()
		return "", 0, errors.New("chế độ Multicast đang tắt — hãy bật Multicast trong cấu hình trước")
	}
	if q.activeWaveID != "" {
		activeID := q.activeWaveID
		q.mu.Unlock()
		return "", 0, fmt.Errorf("đang có đợt phát Multicast (%s) hoạt động", activeID)
	}
	sessionID, clientCount, err = q.launchMulticastWaveLocked(true)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	if len(obs) > 0 {
		notifyObservers(obs)
	}
	return sessionID, clientCount, err
}

// CancelMulticast stops any active udp-sender wave and marks its deploying clients as failed.
func (q *QueueManager) CancelMulticast() bool {
	q.mu.Lock()
	wasActive := q.activeWaveID != ""
	if q.multicastMgr != nil {
		if q.multicastMgr.Cancel() {
			wasActive = true
		}
	}
	now := time.Now()
	for id := range q.activeWaveClients {
		if c, ok := q.clients[id]; ok && c.State == protocol.StateDeploying {
			c.State = protocol.StateFailed
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.CurrentStep = "Đợt Multicast đã bị hủy"
			c.ErrorMessage = "Đợt phát Multicast đã bị hủy bởi quản trị viên"
			c.FinishedAt = &now
		}
		delete(q.clientMulticast, id)
	}
	q.activeWaveID = ""
	q.activeWaveImage = ""
	q.activeWavePort = 0
	q.activeWaveClients = make(map[string]bool)
	q.lastWaveErr = ""
	q.compactWaitQueueLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	if len(obs) > 0 {
		notifyObservers(obs)
	}
	return wasActive
}

func (q *QueueManager) onMulticastExit(sessionID string, err error) {
	q.mu.Lock()
	if q.activeWaveID == sessionID {
		q.activeWaveID = ""
		q.activeWaveImage = ""
		q.activeWavePort = 0
		if err != nil && !errors.Is(err, context.Canceled) {
			q.lastWaveErr = err.Error()
		}
		q.scheduleLocked()
	}
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()
	notifyObservers(obs)
}

// PollClient returns the client's current state, queue position, and full DeployTask when deploying.
func (q *QueueManager) PollClient(clientID string, serverBaseURL string, img protocol.ImageFile) (protocol.PollResponse, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		return protocol.PollResponse{}, fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}

	now := time.Now()
	c.LastSeen = now

	resp := protocol.PollResponse{
		State:          c.State,
		QueuePosition:  c.QueuePosition,
		ServerUnixTime: now.Unix(),
	}

	if c.State == protocol.StateDeploying {
		base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")
		imgName := img.Name
		if imgName == "" {
			imgName = q.config.ImageName
		}
		engine := img.Engine
		if engine == "" {
			engine = q.config.Engine
		}

		taskID := q.clientTasks[c.ID]
		if taskID == "" {
			q.taskSeq++
			taskID = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
			q.clientTasks[c.ID] = taskID
		}

		pluginURL := ""
		if engine == protocol.EngineTeraByte {
			pluginURL = base + protocol.TeraBytePluginRoute
		}

		bcdRoute := protocol.RouteBootBCDLegacy
		if c.Registration.Firmware == protocol.FirmwareUEFI {
			bcdRoute = protocol.RouteBootBCDUEFI
		}

		imageURL := ""
		if imgName != "" {
			imageURL = base + protocol.RouteImagesPrefix + url.PathEscape(imgName)
		}

		var mcTask *protocol.MulticastTask
		if assigned, hasMC := q.clientMulticast[c.ID]; hasMC && assigned != nil {
			cp := *assigned
			mcTask = &cp
		}

		resp.Task = &protocol.DeployTask{
			TaskID:           taskID,
			ImageURL:         imageURL,
			ImageName:        imgName,
			ImageSizeBytes:   img.SizeBytes,
			Engine:           engine,
			PluginURL:        pluginURL,
			TargetDisk:       c.TargetDisk,
			Firmware:         c.Registration.Firmware,
			LayoutMode:       q.config.LayoutMode,
			CSizeGB:          q.config.CSizeGB,
			AllowScaleDown:   q.config.AllowScaleDown,
			TBIImagePartID:   q.config.TBIImagePartID,
			SyncRTC:          q.config.SyncRTC,
			AssignedHostname: c.AssignedHostname,
			PostAction:       q.config.PostAction,
			BCDTemplateURL:   base + bcdRoute,
			SMBShareURL:      strings.TrimSpace(q.config.SMBShareURL),
			SMBUsername:      strings.TrimSpace(q.config.SMBUsername),
			SMBPassword:      q.config.SMBPassword,
			Multicast:        mcTask,
			PostInstall:      resolveClientPostInstall(c.Registration.Model, cloneConfig(q.config).PostInstall),
		}
	}

	return resp, nil
}

// UpdateProgress updates a client's deployment telemetry and releases its concurrency slot on terminal states.
func (q *QueueManager) UpdateProgress(upd protocol.ProgressUpdate) error {
	q.mu.Lock()

	c, ok := q.findClientLocked(upd.ClientID)
	if !ok {
		q.mu.Unlock()
		return fmt.Errorf("không tìm thấy máy trạm: %s", upd.ClientID)
	}
	if c.State == protocol.StateFailed || c.State == protocol.StateRejected || c.State == protocol.StateCompleted {
		q.mu.Unlock()
		return fmt.Errorf("%w (%s)", errClientTerminal, c.State)
	}

	now := time.Now()
	c.LastSeen = now

	if upd.ProgressPercent >= 0 {
		if upd.ProgressPercent > 100 {
			c.ProgressPercent = 100
		} else {
			c.ProgressPercent = upd.ProgressPercent
		}
	}
	if upd.SpeedMBps >= 0 {
		c.SpeedMBps = upd.SpeedMBps
	}
	if strings.TrimSpace(upd.CurrentStep) != "" {
		c.CurrentStep = upd.CurrentStep
	}
	if upd.ErrorMessage != "" {
		c.ErrorMessage = upd.ErrorMessage
	}

	if upd.State != "" {
		c.State = upd.State
		switch upd.State {
		case protocol.StatePostInstall:
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.FinishedAt = nil
			if c.CurrentStep == "" {
				c.CurrentStep = "Đang cài driver & phần mềm trong Windows"
			}
			delete(q.clientMulticast, c.ID)
			delete(q.activeWaveClients, c.ID)
			q.removeFromWaitQueueLocked(c.ID)
			q.scheduleLocked()
		case protocol.StateCompleted:
			c.ProgressPercent = 100
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.ErrorMessage = ""
			c.FinishedAt = &now
			if c.CurrentStep == "" {
				c.CurrentStep = "Hoàn tất bung ảnh"
			}
			delete(q.clientMulticast, c.ID)
			delete(q.activeWaveClients, c.ID)
			q.removeFromWaitQueueLocked(c.ID)
			q.scheduleLocked()
		case protocol.StateFailed, protocol.StateRejected:
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.FinishedAt = &now
			delete(q.clientMulticast, c.ID)
			delete(q.activeWaveClients, c.ID)
			q.removeFromWaitQueueLocked(c.ID)
			q.scheduleLocked()
		}
	}

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return nil
}

func resolveClientPostInstall(model string, pi protocol.PostInstallConfig) protocol.PostInstallConfig {
	pi.DriverPack = deploy.ResolveDriverPackForModel(model, pi)
	pi.DriverModelRules = nil
	if pi.Enabled && !pi.HasItems() {
		pi.Enabled = false
	}
	return pi
}

// UpdateClientLog stores a bounded 64 KiB UTF-8-safe tail of a client's Windows Post-Install log.
func (q *QueueManager) UpdateClientLog(clientID string, raw []byte) (int, bool, error) {
	q.mu.Lock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return 0, false, fmt.Errorf("%w: %s", errClientNotFound, clientID)
	}
	if c.State != protocol.StatePostInstall && c.State != protocol.StateCompleted && c.State != protocol.StateFailed {
		q.mu.Unlock()
		return 0, false, fmt.Errorf("%w (%s)", errClientLogInvalidState, c.State)
	}

	// Strip optional UTF-8 BOM produced by Windows PowerShell 5.1 Add-Content -Encoding UTF8.
	cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	truncated := false
	if len(cleaned) > deploy.MaxPostInstallLogBytes {
		tailBudget := deploy.MaxPostInstallLogBytes - len(clientLogTruncatedBanner)
		if tailBudget < 0 {
			tailBudget = 0
		}
		start := len(cleaned) - tailBudget
		for start < len(cleaned) && !utf8.RuneStart(cleaned[start]) {
			start++
		}
		cleaned = cleaned[start:]
		truncated = true
	}
	text := string(cleaned)
	if truncated {
		text = clientLogTruncatedBanner + text
	}

	now := time.Now()
	q.clientLogs[c.ID] = clientLogEntry{
		text:      text,
		sizeBytes: len(text),
		truncated: truncated,
		updatedAt: now,
	}
	c.HasPostInstallLog = true
	c.PostInstallLogUpdatedAt = &now
	c.LastSeen = now

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return len(text), truncated, nil
}

// GetClientLog returns the latest stored Windows Post-Install log for clientID.
func (q *QueueManager) GetClientLog(clientID string) (protocol.ClientLogResponse, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		return protocol.ClientLogResponse{}, false
	}
	entry, hasLog := q.clientLogs[c.ID]
	if !hasLog {
		return protocol.ClientLogResponse{}, false
	}
	return protocol.ClientLogResponse{
		ClientID:  c.ID,
		Log:       entry.text,
		SizeBytes: entry.sizeBytes,
		Truncated: entry.truncated,
		UpdatedAt: entry.updatedAt,
	}, true
}

func isPrunableClientState(state protocol.ClientState) bool {
	switch state {
	case protocol.StatePendingApproval, protocol.StateQueued, protocol.StateRejected, protocol.StateFailed:
		return true
	default:
		return false
	}
}

// PruneStaleClients removes PXE clients in live-polling states whose LastSeen is older than timeout
// (e.g. after a machine exits network boot, reboots, or powers off).
// Active deployment, post-deploy, Windows post-install, and completed clients are never pruned.
func (q *QueueManager) PruneStaleClients(now time.Time, timeout time.Duration) int {
	if timeout <= 0 {
		return 0
	}

	q.mu.Lock()
	removed := 0
	keptOrder := q.clientOrder[:0]
	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok {
			continue
		}
		if isPrunableClientState(c.State) && now.Sub(c.LastSeen) > timeout {
			delete(q.clients, id)
			delete(q.clientTasks, id)
			delete(q.clientMulticast, id)
			delete(q.activeWaveClients, id)
			delete(q.clientLogs, id)
			q.removeFromWaitQueueLocked(id)
			removed++
			continue
		}
		keptOrder = append(keptOrder, id)
	}
	q.clientOrder = keptOrder

	var obs []func()
	if removed > 0 {
		q.scheduleLocked()
		obs = q.snapshotObserversLocked()
	}
	q.mu.Unlock()

	if len(obs) > 0 {
		notifyObservers(obs)
	}
	return removed
}

// StartStaleReaper periodically prunes disconnected PXE clients until ctx is cancelled.
func (q *QueueManager) StartStaleReaper(ctx context.Context, interval, timeout time.Duration) {
	if interval <= 0 {
		interval = DefaultClientReapInterval
	}
	if timeout <= 0 {
		timeout = DefaultClientStaleTimeout
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			q.PruneStaleClients(now, timeout)
		}
	}
}

// GetClient returns a copy of a single client's status.
func (q *QueueManager) GetClient(clientID string) (protocol.ClientStatus, bool) {
	q.mu.RLock()
	defer q.mu.RUnlock()

	c, ok := q.findClientLocked(clientID)
	if !ok {
		return protocol.ClientStatus{}, false
	}
	return cloneClientStatus(c), true
}

// Snapshot builds a complete ServerSnapshot safe for JSON marshaling and SSE broadcasting.
func (q *QueueManager) Snapshot(serverIP, ifaceName string, httpPort int, pxeActive bool) protocol.ServerSnapshot {
	q.mu.RLock()
	cfg := maskConfigSecrets(q.config)
	dhcpMode := q.dhcpMode
	activeSlots := q.countActiveLocked()
	maxSlots := q.config.MaxConcurrency
	configPersisted := q.configPersisted
	configRestored := q.configRestored
	clients := make([]protocol.ClientStatus, 0, len(q.clientOrder))
	for _, id := range q.clientOrder {
		if c, ok := q.clients[id]; ok {
			clients = append(clients, cloneClientStatus(c))
		}
	}
	waitingCount := 0
	for _, id := range q.waitQueue {
		if c, ok := q.clients[id]; ok && c.State == protocol.StateQueued {
			waitingCount++
		}
	}
	waveActiveClients := 0
	for id := range q.activeWaveClients {
		if c, ok := q.clients[id]; ok && (c.State == protocol.StateDeploying || c.State == protocol.StatePostDeploy) {
			waveActiveClients++
		}
	}
	activeWaveID := q.activeWaveID
	activeWaveImage := q.activeWaveImage
	activeWavePort := q.activeWavePort
	lastWaveErr := q.lastWaveErr
	scanner := q.scanner
	smbDet := q.smbDetector
	mcMgr := q.multicastMgr
	q.mu.RUnlock()

	images := []protocol.ImageFile{}
	winpeISOs := []string{}
	plugins := []protocol.PluginStatus{}
	postInstall := protocol.PostInstallCatalog{
		Drivers: []protocol.PostInstallItem{},
		Tools:   []protocol.PostInstallItem{},
		Scripts: []protocol.PostInstallItem{},
	}
	imagesDir := ""
	if scanner != nil {
		images = scanner.ScanImages()
		winpeISOs = scanner.ScanWinPEISOs()
		plugins = scanner.ScanPlugins()
		postInstall = scanner.ScanPostInstall()
		imagesDir = scanner.ImagesDir()
	}

	var smbInfo protocol.SMBDetectionInfo
	if smbDet != nil {
		smbInfo = smbDet.Detect(serverIP, imagesDir)
	}

	var mcStatus protocol.MulticastStatus
	if mcMgr != nil {
		mcStatus = mcMgr.Status()
	} else if scanner != nil {
		binPath, avail, notes := scanner.FindUDPSender()
		mcStatus = protocol.MulticastStatus{
			Available:  avail,
			BinaryPath: binPath,
			Notes:      notes,
		}
	}
	if activeWaveID != "" {
		mcStatus.Active = true
		mcStatus.SessionID = activeWaveID
		mcStatus.ImageName = activeWaveImage
		mcStatus.PortBase = activeWavePort
	}
	mcStatus.WaitingClients = waitingCount
	mcStatus.ActiveClients = waveActiveClients
	if mcStatus.LastError == "" && lastWaveErr != "" {
		mcStatus.LastError = lastWaveErr
	}

	return protocol.ServerSnapshot{
		DHCPMode:        dhcpMode,
		ServerIP:        serverIP,
		InterfaceName:   ifaceName,
		HTTPPort:        httpPort,
		PXEActive:       pxeActive,
		Config:          cfg,
		Images:          images,
		WinPEISOs:       winpeISOs,
		Plugins:         plugins,
		PostInstall:     postInstall,
		Clients:         clients,
		ActiveSlots:     activeSlots,
		MaxSlots:        maxSlots,
		SMBDetection:    smbInfo,
		Multicast:       mcStatus,
		ConfigPersisted: configPersisted,
		ConfigRestored:  configRestored,
		ServerTime:      time.Now(),
	}
}

func (q *QueueManager) enqueueApprovedLocked(c *protocol.ClientStatus, targetDisk, customHostname string) {
	c.TargetDisk = targetDisk
	c.State = protocol.StateQueued
	c.ProgressPercent = 0
	c.SpeedMBps = 0
	c.ErrorMessage = ""
	c.StartedAt = nil
	c.FinishedAt = nil
	c.HasPostInstallLog = false
	c.PostInstallLogUpdatedAt = nil
	delete(q.clientLogs, c.ID)
	delete(q.clientTasks, c.ID)
	delete(q.clientMulticast, c.ID)
	delete(q.activeWaveClients, c.ID)
	c.CurrentStep = "Đang chờ lượt trong hàng đợi"

	custom := strings.TrimSpace(customHostname)
	if custom != "" {
		c.AssignedHostname = custom
	} else if q.config.AssignHostname && strings.TrimSpace(c.AssignedHostname) == "" {
		prefix := q.config.HostnamePrefix
		if prefix == "" {
			prefix = "PC-"
		}
		if q.nextHostSeq < 1 {
			q.nextHostSeq = 1
		}
		c.AssignedHostname = fmt.Sprintf("%s%02d", prefix, q.nextHostSeq)
		q.nextHostSeq++
	}

	q.removeFromWaitQueueLocked(c.ID)
	q.waitQueue = append(q.waitQueue, c.ID)
}

func (q *QueueManager) compactWaitQueueLocked() {
	compacted := q.waitQueue[:0]
	pos := 1
	for _, id := range q.waitQueue {
		c, ok := q.clients[id]
		if !ok || c.State != protocol.StateQueued {
			continue
		}
		c.QueuePosition = pos
		pos++
		compacted = append(compacted, id)
	}
	q.waitQueue = compacted
}

func (q *QueueManager) scheduleLocked() {
	if q.config.MulticastEnabled {
		q.scheduleMulticastLocked()
		return
	}

	active := q.countActiveLocked()
	maxSlots := q.config.MaxConcurrency
	if maxSlots < 1 {
		maxSlots = 1
	}

	now := time.Now()
	for active < maxSlots && len(q.waitQueue) > 0 {
		nextID := q.waitQueue[0]
		q.waitQueue = q.waitQueue[1:]

		c, ok := q.clients[nextID]
		if !ok || c.State != protocol.StateQueued {
			continue
		}

		c.State = protocol.StateDeploying
		c.QueuePosition = 0
		c.CurrentStep = "Đã cấp slot — đang gửi lệnh bung ảnh"
		started := now
		c.StartedAt = &started
		c.FinishedAt = nil
		delete(q.clientMulticast, c.ID)

		q.taskSeq++
		q.clientTasks[c.ID] = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
		active++
	}

	q.compactWaitQueueLocked()
}

func (q *QueueManager) scheduleMulticastLocked() {
	q.compactWaitQueueLocked()
	waiting := len(q.waitQueue)
	if waiting == 0 {
		return
	}
	if q.activeWaveID != "" {
		for _, id := range q.waitQueue {
			if c, ok := q.clients[id]; ok {
				c.CurrentStep = fmt.Sprintf("Đang chờ đợt phát Multicast kế tiếp (đợt %s đang chạy)", q.activeWaveID)
			}
		}
		return
	}

	minClients := q.config.MulticastMinClients
	if minClients < 1 {
		minClients = 1
	}
	if waiting < minClients {
		for _, id := range q.waitQueue {
			if c, ok := q.clients[id]; ok {
				c.CurrentStep = fmt.Sprintf("Đang chờ đủ máy vào đợt Multicast (%d/%d)", waiting, minClients)
			}
		}
		return
	}

	_, _, _ = q.launchMulticastWaveLocked(false)
}

func (q *QueueManager) launchMulticastWaveLocked(forced bool) (string, int, error) {
	q.compactWaitQueueLocked()
	if len(q.waitQueue) == 0 {
		return "", 0, errors.New("chưa có máy trạm nào trong hàng đợi để phát Multicast")
	}
	if q.multicastMgr == nil {
		msg := "dịch vụ Multicast (udp-sender) chưa được khởi tạo trên máy chủ"
		q.lastWaveErr = msg
		return "", 0, errors.New(msg)
	}
	binPath, avail, notes := q.multicastMgr.BinaryStatus()
	if !avail {
		q.lastWaveErr = notes
		return "", 0, errors.New(notes)
	}
	if q.scanner == nil || strings.TrimSpace(q.config.ImageName) == "" {
		msg := "chưa chọn file ảnh hợp lệ để phát Multicast"
		q.lastWaveErr = msg
		return "", 0, errors.New(msg)
	}
	img, ok := q.scanner.FindImage(q.config.ImageName)
	if !ok {
		msg := fmt.Sprintf("không tìm thấy file ảnh %q trong thư mục images/", q.config.ImageName)
		q.lastWaveErr = msg
		return "", 0, errors.New(msg)
	}
	if !img.EngineReady {
		msg := fmt.Sprintf("engine %s cho file ảnh %q chưa sẵn sàng", img.Engine, img.Name)
		q.lastWaveErr = msg
		return "", 0, errors.New(msg)
	}

	batch := make([]*protocol.ClientStatus, 0, len(q.waitQueue))
	for _, id := range q.waitQueue {
		if c, exists := q.clients[id]; exists && c.State == protocol.StateQueued {
			batch = append(batch, c)
		}
	}
	if len(batch) == 0 {
		return "", 0, errors.New("chưa có máy trạm nào trong hàng đợi để phát Multicast")
	}

	q.waveSeq++
	sessionID := fmt.Sprintf("wave-%d", q.waveSeq)
	portBase := q.config.MulticastPortBase
	if portBase <= 0 {
		portBase = 9000
	}
	minRecv := len(batch)
	if !forced && q.config.MulticastMinClients > minRecv {
		minRecv = q.config.MulticastMinClients
	}
	req := MulticastRequest{
		SessionID:    sessionID,
		BinaryPath:   binPath,
		ImagePath:    filepath.Join(q.scanner.ImagesDir(), img.Name),
		ImageName:    img.Name,
		PortBase:     portBase,
		MinReceivers: minRecv,
		WaitSec:      q.config.MulticastWaitSec,
		Interface:    q.ifaceName,
		MaxBitrate:   q.config.MulticastMaxBitrate,
	}

	if err := q.multicastMgr.StartSession(req); err != nil {
		q.lastWaveErr = err.Error()
		return "", 0, err
	}

	now := time.Now()
	q.activeWaveID = sessionID
	q.activeWaveImage = img.Name
	q.activeWavePort = portBase
	q.activeWaveClients = make(map[string]bool, len(batch))
	q.lastWaveErr = ""
	streamToEngine := img.Engine == protocol.EnginePartclone

	for _, c := range batch {
		c.State = protocol.StateDeploying
		c.QueuePosition = 0
		c.CurrentStep = fmt.Sprintf("Đợt Multicast %s — đang đồng bộ %d máy", sessionID, len(batch))
		started := now
		c.StartedAt = &started
		c.FinishedAt = nil

		q.taskSeq++
		q.clientTasks[c.ID] = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
		q.clientMulticast[c.ID] = &protocol.MulticastTask{
			SessionID:      sessionID,
			ServerIP:       q.serverIP,
			PortBase:       portBase,
			StreamToEngine: streamToEngine,
		}
		q.activeWaveClients[c.ID] = true
	}
	q.waitQueue = q.waitQueue[:0]
	return sessionID, len(batch), nil
}

func (q *QueueManager) countActiveLocked() int {
	count := 0
	for _, c := range q.clients {
		if c.State == protocol.StateDeploying || c.State == protocol.StatePostDeploy {
			count++
		}
	}
	return count
}

func (q *QueueManager) removeFromWaitQueueLocked(id string) {
	if len(q.waitQueue) == 0 {
		return
	}
	filtered := q.waitQueue[:0]
	for _, qid := range q.waitQueue {
		if qid != id {
			filtered = append(filtered, qid)
		}
	}
	q.waitQueue = filtered
}

func (q *QueueManager) isSelectedImageReadyLocked() bool {
	if strings.TrimSpace(q.config.ImageName) == "" {
		return false
	}
	if q.scanner == nil {
		return true
	}
	img, ok := q.scanner.FindImage(q.config.ImageName)
	return ok && img.EngineReady
}

func (q *QueueManager) findClientLocked(rawID string) (*protocol.ClientStatus, bool) {
	if c, ok := q.clients[rawID]; ok {
		return c, true
	}
	norm := normalizeClientID(rawID)
	if norm != "" {
		if c, ok := q.clients[norm]; ok {
			return c, true
		}
	}
	return nil, false
}

// normalizeClientID converts MAC strings like "AA:BB:CC:DD:EE:FF" or "aa-bb-cc-dd-ee-ff"
// into a canonical URL-safe lowercase hyphenated form "aa-bb-cc-dd-ee-ff".
func normalizeClientID(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return ""
	}
	stripped := strings.NewReplacer(":", "", "-", "", ".", "").Replace(s)
	if len(stripped) == 12 && isHexString(stripped) {
		return fmt.Sprintf("%s-%s-%s-%s-%s-%s",
			stripped[0:2], stripped[2:4], stripped[4:6],
			stripped[6:8], stripped[8:10], stripped[10:12])
	}
	return s
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func diskExists(disks []protocol.DiskInfo, path string) bool {
	for _, d := range disks {
		if d.Path == path {
			return true
		}
	}
	return false
}

func buildClientWarnings(reg protocol.ClientRegistration, internalDisks []protocol.DiskInfo, selectedDisk string, cfg protocol.DeployConfig) []string {
	warnings := make([]string, 0)

	if len(internalDisks) == 0 {
		warnings = append(warnings, "Không tìm thấy ổ cứng gắn trong (đã lọc bỏ ổ USB/di động) — không thể tự động bung ảnh.")
	} else {
		var chosen *protocol.DiskInfo
		for i := range internalDisks {
			if internalDisks[i].Path == selectedDisk {
				chosen = &internalDisks[i]
				break
			}
		}
		if chosen == nil {
			chosen = &internalDisks[0]
		}

		warnings = append(warnings, deploy.AssessDiskCapacity(*chosen, reg.Firmware, cfg.LayoutMode, cfg.CSizeGB, cfg.AllowScaleDown)...)
	}

	if reg.Firmware == protocol.FirmwareUEFI && reg.SecureBoot {
		warnings = append(warnings, "Máy đang bật Secure Boot — có thể cần tắt trong BIOS nếu không khởi động được sau khi bung.")
	}

	return warnings
}

func cloneRegistration(reg protocol.ClientRegistration) protocol.ClientRegistration {
	out := reg
	if reg.Disks != nil {
		out.Disks = make([]protocol.DiskInfo, len(reg.Disks))
		copy(out.Disks, reg.Disks)
	}
	return out
}

func cloneClientStatus(c *protocol.ClientStatus) protocol.ClientStatus {
	out := *c
	out.Registration = cloneRegistration(c.Registration)
	if c.Warnings != nil {
		out.Warnings = make([]string, len(c.Warnings))
		copy(out.Warnings, c.Warnings)
	}
	if c.StartedAt != nil {
		t := *c.StartedAt
		out.StartedAt = &t
	}
	if c.FinishedAt != nil {
		t := *c.FinishedAt
		out.FinishedAt = &t
	}
	if c.PostInstallLogUpdatedAt != nil {
		t := *c.PostInstallLogUpdatedAt
		out.PostInstallLogUpdatedAt = &t
	}
	return out
}
