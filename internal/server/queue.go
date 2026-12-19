package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
	"lan-deploy/internal/hostops"
	"lan-deploy/internal/mcast"
	"lan-deploy/internal/netdiag"
	"lan-deploy/internal/protocol"
)

var (
	errClientTerminal        = errors.New("client already in terminal state")
	errClientNotFound        = errors.New("client not found")
	errClientLogInvalidState = errors.New("client state does not accept post-install logs")
)

const (
	// DefaultClientStaleTimeout is how long a live-polling PXE client may go
	// without heartbeating before being removed from the dashboard.
	DefaultClientStaleTimeout = 15 * time.Second
	// DefaultClientReapInterval is how often the background stale-client reaper runs.
	DefaultClientReapInterval = 5 * time.Second
)

// QueueOptions configures all dependencies of QueueManager at construction time.
type QueueOptions struct {
	ConfigStore   *ConfigStore
	MachineStore  *MachineStore
	Scanner       *Scanner
	SMBDetector   *SMBDetector
	Multicast     *NativeMulticastService
	LogStore      *PostInstallLogStore
	ServerIP      string
	InterfaceName string
}

type activeMulticastWave struct {
	id        string
	imageName string
	portBase  int
	clients   map[string]bool
	cancel    context.CancelFunc
	stats     mcast.SenderStats
}

type pendingWaveLaunch struct {
	sessionID string
	req       MulticastRequest
	ctx       context.Context
	cancel    context.CancelFunc
	batchIDs  []string
}

// QueueManager manages registered PXE clients, the Approve-to-Deploy Safety Gate,
// the Smart Concurrency Queue, and single-lock Multicast wave coordination.
type QueueManager struct {
	mu           sync.RWMutex
	configStore  *ConfigStore
	machineStore *MachineStore
	scanner      *Scanner
	smbDetector  *SMBDetector
	multicast    *NativeMulticastService
	logStore     *PostInstallLogStore
	serverIP     string
	ifaceName    string

	clients         map[string]*protocol.ClientStatus
	clientOrder     []string
	waitQueue       []string
	clientTasks     map[string]string                  // clientID -> current TaskID
	clientMulticast map[string]*protocol.MulticastTask // clientID -> active multicast wave task
	activeWave      *activeMulticastWave
	waveSeq         uint64
	lastWaveErr     string
	nextHostSeq     int
	taskSeq         uint64
	anonClientID    uint64

	serverNICCache            protocol.ServerNetworkInfo
	serverNICCacheAt          time.Time
	serverNICOverride         *protocol.ServerNetworkInfo
	netProbeQueue             []string
	activeHTTPProbeID         string
	activeHTTPProbeClient     string
	activeHTTPProbeSentAt     time.Time
	netProbeSeq               uint64
	mcProbeReport             protocol.MulticastProbeReport
	activeMCProbe             *activeMulticastProbe
	concurrencyThrottled      bool
	concurrencyThrottleReason string

	observerSeq uint64
	observers   map[uint64]func()
}

// NewQueueManager creates a thread-safe QueueManager with all dependencies wired upfront.
func NewQueueManager(opts QueueOptions) *QueueManager {
	cfgStore := opts.ConfigStore
	if cfgStore == nil {
		cfgStore = NewConfigStore(protocol.DHCPModeProxy, protocol.DefaultDeployConfig(), nil)
	}
	machineStore := opts.MachineStore
	if machineStore == nil {
		machineStore = NewMachineStore(nil)
	}
	smbDet := opts.SMBDetector
	if smbDet == nil {
		smbDet = NewSMBDetector()
	}
	mcSvc := opts.Multicast
	if mcSvc == nil {
		mcSvc = NewNativeMulticastService(nil, nil)
	}
	logStore := opts.LogStore
	if logStore == nil {
		logStore = NewPostInstallLogStore(deploy.MaxPostInstallLogBytes)
	}

	return &QueueManager{
		configStore:     cfgStore,
		machineStore:    machineStore,
		scanner:         opts.Scanner,
		smbDetector:     smbDet,
		multicast:       mcSvc,
		logStore:        logStore,
		serverIP:        strings.TrimSpace(opts.ServerIP),
		ifaceName:       strings.TrimSpace(opts.InterfaceName),
		clients:         make(map[string]*protocol.ClientStatus),
		clientOrder:     make([]string, 0),
		waitQueue:       make([]string, 0),
		clientTasks:     make(map[string]string),
		clientMulticast: make(map[string]*protocol.MulticastTask),
		nextHostSeq:     cfgStore.Get().HostnameStartNum,
		observers:       make(map[uint64]func()),
	}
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

// DHCPMode returns the active DHCP operating mode.
func (q *QueueManager) DHCPMode() protocol.DHCPMode {
	return q.configStore.Mode()
}

// Config returns a copy of the active DeployConfig (including persisted SMB credentials for internal callers).
func (q *QueueManager) Config() protocol.DeployConfig {
	return q.configStore.Get()
}

// MaskedConfig returns a copy of DeployConfig safe for Web UI REST/SSE responses with SMBPassword redacted.
func (q *QueueManager) MaskedConfig() protocol.DeployConfig {
	return q.configStore.Masked()
}

// InvalidateSMBDetection clears the cached SMB share discovery state on the queue manager.
func (q *QueueManager) InvalidateSMBDetection() {
	if q != nil && q.smbDetector != nil {
		q.smbDetector.Invalidate()
	}
}

// UpdateConfig validates, atomically persists, and applies new deployment settings.
// In ProxyDHCP mode, enabling AutoApprove is strictly rejected.
func (q *QueueManager) UpdateConfig(cfg protocol.DeployConfig) error {
	prev, committed, err := q.configStore.Update(cfg, q.scanner)
	if err != nil {
		return err
	}

	if committed.SMBShareURL != "" {
		if fwErr := hostops.EnsureSMBFirewallRule(context.Background()); fwErr != nil {
			log.Printf("[SMB] Không mở được Firewall TCP 445 cho SMB: %v", fwErr)
		}
	}

	imgSize := q.resolveImageSize(committed.ImageName)
	q.mu.Lock()
	if committed.HostnameStartNum != prev.HostnameStartNum {
		q.nextHostSeq = committed.HostnameStartNum
	}
	for _, c := range q.clients {
		if c.State == protocol.StatePendingApproval || c.State == protocol.StateQueued || c.State == protocol.StateFailed {
			evaluateClientDiskAndWarnings(c, committed, imgSize)
		}
	}
	pending := q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

// RegisterClient registers or refreshes a PXE-booted client and evaluates the safety gate.
func (q *QueueManager) RegisterClient(reg protocol.ClientRegistration) protocol.ClientStatus {
	q.mu.Lock()

	cfg := q.configStore.Get()
	mode := q.configStore.Mode()
	now := time.Now()
	enriched := enrichRegistration(reg)

	id := normalizeClientID(enriched.MAC)
	if id == "" {
		q.anonClientID++
		if strings.TrimSpace(enriched.IP) != "" {
			id = "ip-" + strings.ReplaceAll(strings.TrimSpace(enriched.IP), ".", "-")
		} else {
			id = fmt.Sprintf("client-%d", q.anonClientID)
		}
	}

	internalDisks := deploy.SelectInternalDisks(enriched.Disks)
	selectedDisk := ""
	if len(internalDisks) > 0 {
		selectedDisk = internalDisks[0].Path
	}

	imgSize := q.resolveImageSize(cfg.ImageName)

	existing, exists := q.clients[id]
	if exists && (existing.State == protocol.StateQueued || existing.State == protocol.StateDeploying || existing.State == protocol.StatePostDeploy || existing.State == protocol.StatePostInstall || existing.State == protocol.StateFailed) {
		// Preserve active/queued/failed lifecycle so errors stay visible until operator retries; refresh hardware/heartbeat metadata.
		existing.Registration = enriched
		existing.LastSeen = now
		if existing.TargetDisk == "" {
			existing.TargetDisk = selectedDisk
		}
		q.applyIdentityLocked(existing)
		evaluateClientDiskAndWarnings(existing, cfg, imgSize)
		evaluateClientNetworkLocked(existing)
		out := cloneClientStatus(existing)
		obs := q.snapshotObserversLocked()
		q.mu.Unlock()
		notifyObservers(obs)
		return out
	}

	var status *protocol.ClientStatus
	if exists {
		status = existing
		status.Registration = enriched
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
		status.AllowRemovableDisk = false
		q.logStore.Delete(status.ID)
		q.detachClientFromWaveLocked(status.ID)
		if status.TargetDisk == "" || !diskExists(internalDisks, status.TargetDisk) {
			status.TargetDisk = selectedDisk
		}
		status.CurrentStep = "Đang chờ quản trị viên duyệt"
	} else {
		status = &protocol.ClientStatus{
			ID:           id,
			Registration: enriched,
			State:        protocol.StatePendingApproval,
			TargetDisk:   selectedDisk,
			CurrentStep:  "Đang chờ quản trị viên duyệt",
			FirstSeen:    now,
			LastSeen:     now,
		}
		q.clients[id] = status
		q.clientOrder = append(q.clientOrder, id)
	}

	q.applyIdentityLocked(status)
	if strings.TrimSpace(status.AssignedHostname) == "" && status.DefaultHostname != "" {
		status.AssignedHostname = status.DefaultHostname
	}
	evaluateClientDiskAndWarnings(status, cfg, imgSize)
	evaluateClientNetworkLocked(status)

	var pending *pendingWaveLaunch
	// Safety Gate: ONLY auto-approve when Standalone DHCP + AutoApprove enabled + internal disk found + no capacity error + selected image ready.
	if mode == protocol.DHCPModeStandalone &&
		cfg.AutoApprove &&
		len(internalDisks) > 0 &&
		status.CapacityError == "" &&
		q.isSelectedImageReadyLocked(cfg) {
		q.enqueueApprovedLocked(status, status.TargetDisk, "", cfg)
		pending = q.scheduleLocked()
	} else if status.State == protocol.StatePendingApproval && status.NetworkProbe == nil {
		q.enqueueNetProbeLocked(status.ID)
	}

	out := cloneClientStatus(status)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return out
}

// SetClientIdentity persists a human-readable label, default NetBIOS hostname, and notes for a client's MAC.
func (q *QueueManager) SetClientIdentity(clientID string, identity protocol.MachineIdentity) (protocol.ClientStatus, error) {
	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return protocol.ClientStatus{}, fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	key := normalizeClientID(c.Registration.MAC)
	if key == "" {
		key = c.ID
	}
	saved, err := q.machineStore.Set(key, identity)
	if err != nil {
		q.mu.Unlock()
		return protocol.ClientStatus{}, err
	}

	q.applyIdentityLocked(c)
	if c.State == protocol.StatePendingApproval || c.State == protocol.StateRejected || c.State == protocol.StateFailed {
		if saved.DefaultHostname != "" {
			c.AssignedHostname = saved.DefaultHostname
		}
	}

	out := cloneClientStatus(c)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return out, nil
}

// SetClientLayout saves or clears a per-client partition layout override prior to deployment.
func (q *QueueManager) SetClientLayout(clientID string, ov *protocol.ClientLayoutOverride) (protocol.ClientStatus, error) {
	if ov != nil {
		if err := protocol.ValidateLayoutOverride(ov); err != nil {
			return protocol.ClientStatus{}, err
		}
	}

	q.mu.Lock()
	c, ok := q.findClientLocked(clientID)
	if !ok {
		q.mu.Unlock()
		return protocol.ClientStatus{}, fmt.Errorf("không tìm thấy máy trạm: %s", clientID)
	}
	if c.State != protocol.StatePendingApproval && c.State != protocol.StateRejected && c.State != protocol.StateFailed {
		q.mu.Unlock()
		return protocol.ClientStatus{}, fmt.Errorf("chỉ có thể đổi bố cục phân vùng khi máy trạm đang chờ duyệt hoặc lỗi (hiện tại: %s)", c.State)
	}

	if ov == nil {
		c.LayoutOverride = nil
	} else {
		cp := protocol.CloneLayoutOverride(ov)
		if cp.LayoutMode == protocol.LayoutCustom {
			cp.CustomPartitions = protocol.NormalizeCustomPartitions(cp.CustomPartitions)
		}
		c.LayoutOverride = cp
	}

	cfg := q.configStore.Get()
	imgSize := q.resolveImageSize(cfg.ImageName)
	evaluateClientDiskAndWarnings(c, cfg, imgSize)

	out := cloneClientStatus(c)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return out, nil
}

// ApproveClient validates target disk, USB safety unlock, and capacity before moving a client into the queue.
func (q *QueueManager) ApproveClient(clientID string, req protocol.ApproveClientRequest) error {
	if err := protocol.ValidateNetBIOSHostname(req.Hostname); err != nil {
		return err
	}
	if req.LayoutOverride != nil {
		if err := protocol.ValidateLayoutOverride(req.LayoutOverride); err != nil {
			return err
		}
	}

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

	diskPath := strings.TrimSpace(req.TargetDisk)
	if diskPath == "" {
		diskPath = c.TargetDisk
	}
	if diskPath == "" {
		q.mu.Unlock()
		return fmt.Errorf("máy trạm %s chưa có ổ cứng gắn trong hợp lệ để bung ảnh", c.ID)
	}

	diskObj, found := findDiskByPath(c.Registration.Disks, diskPath)
	if !found {
		q.mu.Unlock()
		return fmt.Errorf("ổ đĩa %s không tồn tại trên máy trạm %s", diskPath, c.ID)
	}

	cfg := q.configStore.Get()
	imgSize := q.resolveImageSize(cfg.ImageName)

	effectiveOverride := c.LayoutOverride
	if req.LayoutOverride != nil {
		cp := protocol.CloneLayoutOverride(req.LayoutOverride)
		if cp.LayoutMode == protocol.LayoutCustom {
			cp.CustomPartitions = protocol.NormalizeCustomPartitions(cp.CustomPartitions)
		}
		effectiveOverride = cp
	}
	mode, cSize, customParts := resolveEffectiveLayout(effectiveOverride, cfg)

	assess := deploy.AssessDiskPlan(deploy.PartitionPlanRequest{
		Disk:               diskObj,
		Firmware:           c.Registration.Firmware,
		LayoutMode:         mode,
		CSizeGB:            cSize,
		CustomPartitions:   customParts,
		AllowScaleDown:     cfg.AllowScaleDown,
		AllowRemovableDisk: req.AllowRemovableDisk,
		ImageSizeBytes:     imgSize,
	})
	if assess.BlockingError != "" {
		q.mu.Unlock()
		return errors.New(assess.BlockingError)
	}

	c.TargetDisk = diskPath
	c.AllowRemovableDisk = req.AllowRemovableDisk
	c.ForceUnicast = req.ForceUnicast
	c.MulticastKicked = false
	if req.LayoutOverride != nil {
		c.LayoutOverride = effectiveOverride
	}
	evaluateClientDiskAndWarnings(c, cfg, imgSize)
	evaluateClientNetworkLocked(c)
	q.removeFromNetProbeQueueLocked(c.ID)

	q.enqueueApprovedLocked(c, diskPath, req.Hostname, cfg)
	pending := q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

// ApproveAll performs partial approval: valid pending clients enter the queue while clients
// failing capacity or removable-disk safety checks remain pending with explicit reasons.
func (q *QueueManager) ApproveAll() protocol.ApproveAllResult {
	q.mu.Lock()

	cfg := q.configStore.Get()
	imgSize := q.resolveImageSize(cfg.ImageName)
	res := protocol.ApproveAllResult{}

	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok || c.State != protocol.StatePendingApproval {
			continue
		}
		evaluateClientDiskAndWarnings(c, cfg, imgSize)
		if strings.TrimSpace(c.TargetDisk) == "" || c.CapacityError != "" {
			res.Skipped++
			if res.SkippedReasons == nil {
				res.SkippedReasons = make(map[string]string)
			}
			label := c.DisplayName
			if label == "" {
				label = c.ID
			}
			reason := c.CapacityError
			if reason == "" {
				reason = "chưa có ổ cứng gắn trong hợp lệ"
			}
			res.SkippedReasons[label] = reason
			continue
		}
		q.enqueueApprovedLocked(c, c.TargetDisk, "", cfg)
		res.Approved++
	}

	var pending *pendingWaveLaunch
	var obs []func()
	if res.Approved > 0 {
		pending = q.scheduleLocked()
		obs = q.snapshotObserversLocked()
	}
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return res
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
	q.detachClientFromWaveLocked(c.ID)
	q.removeFromWaitQueueLocked(c.ID)
	pending := q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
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
	q.detachClientFromWaveLocked(c.ID)
	q.removeFromWaitQueueLocked(c.ID)
	pending := q.scheduleLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
	return nil
}

// ForceStartMulticast immediately launches a Multicast wave for all currently queued clients,
// even if fewer than MulticastMinClients are waiting.
func (q *QueueManager) ForceStartMulticast() (sessionID string, clientCount int, err error) {
	q.mu.Lock()
	cfg := q.configStore.Get()
	if !cfg.MulticastEnabled {
		q.mu.Unlock()
		return "", 0, errors.New("chế độ Multicast đang tắt — hãy bật Multicast trong cấu hình trước")
	}
	if q.activeWave != nil {
		activeID := q.activeWave.id
		q.mu.Unlock()
		return "", 0, fmt.Errorf("đang có đợt phát Multicast (%s) hoạt động", activeID)
	}
	pending, err := q.planMulticastWaveLocked(cfg, true)
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	if err != nil {
		if len(obs) > 0 {
			notifyObservers(obs)
		}
		return "", 0, err
	}

	if launchErr := q.startPendingWave(pending); launchErr != nil {
		return "", 0, launchErr
	}
	if len(obs) > 0 {
		notifyObservers(obs)
	}
	return pending.sessionID, len(pending.batchIDs), nil
}

// CancelMulticast stops any active multicast wave and marks its deploying clients as failed.
func (q *QueueManager) CancelMulticast() bool {
	q.mu.Lock()
	var cancelFn context.CancelFunc
	wasActive := q.activeWave != nil
	if q.activeWave != nil {
		cancelFn = q.activeWave.cancel
		now := time.Now()
		for id := range q.activeWave.clients {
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
		q.activeWave = nil
	}
	q.lastWaveErr = ""
	q.compactWaitQueueLocked()
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	if len(obs) > 0 {
		notifyObservers(obs)
	}
	return wasActive
}

func (q *QueueManager) startPendingWave(pending *pendingWaveLaunch) error {
	if pending == nil {
		return nil
	}

	err := q.multicast.Launch(pending.ctx, pending.req, func(runErr error) {
		q.finishMulticastWave(pending.sessionID, runErr)
	})
	if err == nil {
		return nil
	}

	// Roll back only if this wave is still the active reservation (not already cancelled by CancelMulticast).
	q.mu.Lock()
	var obs []func()
	if q.activeWave != nil && q.activeWave.id == pending.sessionID {
		q.activeWave.cancel()
		q.activeWave = nil
		q.lastWaveErr = err.Error()

		requeue := make([]string, 0, len(pending.batchIDs)+len(q.waitQueue))
		for _, id := range pending.batchIDs {
			c, ok := q.clients[id]
			if !ok {
				continue
			}
			if mc, hasMC := q.clientMulticast[id]; hasMC && mc != nil && mc.SessionID == pending.sessionID && c.State == protocol.StateDeploying {
				c.State = protocol.StateQueued
				c.StartedAt = nil
				c.CurrentStep = "Đang chờ lượt trong hàng đợi"
				delete(q.clientTasks, id)
				delete(q.clientMulticast, id)
				requeue = append(requeue, id)
			}
		}
		if len(requeue) > 0 {
			q.waitQueue = append(requeue, q.waitQueue...)
		}
		q.compactWaitQueueLocked()
		obs = q.snapshotObserversLocked()
	}
	q.mu.Unlock()

	if len(obs) > 0 {
		notifyObservers(obs)
	}
	return err
}

func (q *QueueManager) finishMulticastWave(sessionID string, runErr error) {
	q.mu.Lock()
	var pending *pendingWaveLaunch
	if q.activeWave != nil && q.activeWave.id == sessionID {
		q.activeWave.cancel()
		q.activeWave = nil
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			q.lastWaveErr = runErr.Error()
		}
		pending = q.scheduleLocked()
	}
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
}

// PollClient returns the client's current state, queue position, and full DeployTask when deploying.
// Image metadata is resolved internally from Scanner under the same config snapshot.
func (q *QueueManager) PollClient(clientID string, serverBaseURL string) (protocol.PollResponse, error) {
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

	if c.State == protocol.StatePendingApproval {
		resp.ProbeRequest = q.nextProbeDirectiveLocked(c, serverBaseURL, now)
	}

	if c.State == protocol.StateDeploying {
		cfg := q.configStore.Get()
		var img protocol.ImageFile
		if q.scanner != nil && strings.TrimSpace(cfg.ImageName) != "" {
			if found, foundOK := q.scanner.FindImage(cfg.ImageName); foundOK {
				img = found
			}
		}

		base := strings.TrimRight(strings.TrimSpace(serverBaseURL), "/")
		imgName := img.Name
		if imgName == "" {
			imgName = cfg.ImageName
		}
		engine := img.Engine
		if engine == "" {
			engine = cfg.Engine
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

		effMode, effCSize, effCustom := resolveEffectiveLayout(c.LayoutOverride, cfg)

		resp.Task = &protocol.DeployTask{
			TaskID:             taskID,
			ImageURL:           imageURL,
			ImageName:          imgName,
			ImageSizeBytes:     img.SizeBytes,
			Engine:             engine,
			PluginURL:          pluginURL,
			TargetDisk:         c.TargetDisk,
			AllowRemovableDisk: c.AllowRemovableDisk,
			Firmware:           c.Registration.Firmware,
			LayoutMode:         effMode,
			CSizeGB:            effCSize,
			CustomPartitions:   effCustom,
			AllowScaleDown:     cfg.AllowScaleDown,
			TBIImagePartID:     cfg.TBIImagePartID,
			SyncRTC:            cfg.SyncRTC,
			AssignedHostname:   c.AssignedHostname,
			PostAction:         cfg.PostAction,
			BCDTemplateURL:     base + bcdRoute,
			SMBShareURL:        strings.TrimSpace(cfg.SMBShareURL),
			SMBUsername:        strings.TrimSpace(cfg.SMBUsername),
			SMBPassword:        cfg.SMBPassword,
			Multicast:          mcTask,
			PostInstall:        q.resolveClientPostInstallLocked(c.Registration.Model, base, cfg),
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
	if upd.NIC != nil {
		if c.Registration.NIC == nil {
			nc := *upd.NIC
			c.Registration.NIC = &nc
		} else {
			if upd.NIC.SpeedMbps > 0 {
				c.Registration.NIC.SpeedMbps = upd.NIC.SpeedMbps
			}
			if upd.NIC.Duplex != "" {
				c.Registration.NIC.Duplex = upd.NIC.Duplex
			}
			if upd.NIC.MTU > 0 {
				c.Registration.NIC.MTU = upd.NIC.MTU
			}
			c.Registration.NIC.LinkUp = upd.NIC.LinkUp
			c.Registration.NIC.RXErrors = upd.NIC.RXErrors
			c.Registration.NIC.TXErrors = upd.NIC.TXErrors
			c.Registration.NIC.RXDropped = upd.NIC.RXDropped
			c.Registration.NIC.TXDropped = upd.NIC.TXDropped
		}
	}

	var pending *pendingWaveLaunch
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
			q.detachClientFromWaveLocked(c.ID)
			q.removeFromWaitQueueLocked(c.ID)
			pending = q.scheduleLocked()
		case protocol.StateCompleted:
			c.ProgressPercent = 100
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.ErrorMessage = ""
			c.FinishedAt = &now
			if c.CurrentStep == "" {
				c.CurrentStep = "Hoàn tất bung ảnh"
			}
			q.detachClientFromWaveLocked(c.ID)
			q.removeFromWaitQueueLocked(c.ID)
			pending = q.scheduleLocked()
		case protocol.StateFailed, protocol.StateRejected:
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.FinishedAt = &now
			q.detachClientFromWaveLocked(c.ID)
			q.removeFromWaitQueueLocked(c.ID)
			pending = q.scheduleLocked()
		}
	}
	evaluateClientNetworkLocked(c)
	if pending == nil && q.concurrencyThrottled && len(q.waitQueue) > 0 {
		pending = q.scheduleLocked()
	}

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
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

func (q *QueueManager) resolveClientPostInstallLocked(model, serverBaseURL string, cfg protocol.DeployConfig) protocol.PostInstallConfig {
	pi := resolveClientPostInstall(model, cfg.PostInstall)
	if pi.Office365 != nil && pi.Office365.Enabled {
		copyO365 := *pi.Office365
		serverIP := ""
		if parsed, err := url.Parse(strings.TrimSpace(serverBaseURL)); err == nil {
			serverIP = strings.TrimSpace(parsed.Hostname())
		}
		if q.smbDetector != nil && q.scanner != nil && serverIP != "" {
			if shareURL, _ := q.smbDetector.DetectDir(serverIP, q.scanner.PostInstallDir()); shareURL != "" {
				unc := smbURLToUNC(shareURL)
				if unc != "" {
					copyO365.SMBSourcePath = unc + `\` + contract.Office365Subdir
					copyO365.SMBUsername = strings.TrimSpace(cfg.SMBUsername)
					copyO365.SMBPassword = cfg.SMBPassword
				}
			}
		}
		pi.Office365 = &copyO365
	}
	if pi.InstallWinAgent {
		pi.WinAgentToken = strings.TrimSpace(cfg.AgentToken)
	} else {
		pi.WinAgentToken = ""
	}
	return pi
}

// PostInstallSMBShareURL returns the locally detected SMB share URL covering postinstall/, if any.
func (q *QueueManager) PostInstallSMBShareURL(serverIP string) string {
	if q == nil || q.smbDetector == nil || q.scanner == nil {
		return ""
	}
	shareURL, _ := q.smbDetector.DetectDir(serverIP, q.scanner.PostInstallDir())
	return shareURL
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

	now := time.Now()
	sizeBytes, truncated := q.logStore.Put(c.ID, raw, now)
	c.HasPostInstallLog = true
	c.PostInstallLogUpdatedAt = &now
	c.LastSeen = now

	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	notifyObservers(obs)
	return sizeBytes, truncated, nil
}

// GetClientLog returns the latest stored Windows Post-Install log for clientID.
func (q *QueueManager) GetClientLog(clientID string) (protocol.ClientLogResponse, bool) {
	q.mu.RLock()
	c, ok := q.findClientLocked(clientID)
	var canonicalID string
	if ok {
		canonicalID = c.ID
	}
	q.mu.RUnlock()

	if !ok {
		return protocol.ClientLogResponse{}, false
	}
	return q.logStore.Get(canonicalID)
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
			q.detachClientFromWaveLocked(id)
			q.logStore.Delete(id)
			q.removeFromWaitQueueLocked(id)
			removed++
			continue
		}
		keptOrder = append(keptOrder, id)
	}
	q.clientOrder = keptOrder

	var pending *pendingWaveLaunch
	var obs []func()
	if removed > 0 {
		pending = q.scheduleLocked()
		obs = q.snapshotObserversLocked()
	}
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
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
	cfg := q.configStore.Masked()
	dhcpMode := q.configStore.Mode()
	configPersisted, configRestored := q.configStore.Status()

	q.mu.RLock()
	activeSlots := q.countActiveLocked()
	maxSlots := cfg.MaxConcurrency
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

	var mcStatus protocol.MulticastStatus
	mcStatus.WaitingClients = waitingCount
	mcStatus.LastError = q.lastWaveErr
	if q.activeWave != nil {
		mcStatus.Active = true
		mcStatus.SessionID = q.activeWave.id
		mcStatus.ImageName = q.activeWave.imageName
		mcStatus.PortBase = q.activeWave.portBase
		st := q.activeWave.stats
		mcStatus.SpeedMBps = st.SpeedMBps
		mcStatus.TargetBitrateMbps = st.TargetBitrateMbps
		mcStatus.CeilingBitrateMbps = st.CeilingBitrateMbps
		mcStatus.AdaptiveEnabled = st.AdaptiveEnabled
		mcStatus.RetransmitRatePct = st.RetransmitRatePct
		mcStatus.Retransmissions = st.Retransmissions
		mcStatus.BytesSent = st.BytesSent
		mcStatus.TotalBytes = st.TotalBytes
		mcStatus.EvictedClients = st.EvictedReceivers
		mcStatus.TopNackClientID = st.TopNackPeerID
		mcStatus.TopNackCount = st.TopNackCount
		if st.TopNackPeerID != "" {
			if offender, ok := q.clients[st.TopNackPeerID]; ok {
				mcStatus.TopNackClientName = resolveClientDisplayName(offender)
			} else {
				mcStatus.TopNackClientName = st.TopNackPeerID
			}
		}
		for id := range q.activeWave.clients {
			if c, ok := q.clients[id]; ok && (c.State == protocol.StateDeploying || c.State == protocol.StatePostDeploy) {
				mcStatus.ActiveClients++
			}
		}
	}

	// Compute live network health telemetry.
	var totalSpeedMBps float64
	if q.activeWave != nil && q.activeWave.stats.SpeedMBps > 0 {
		totalSpeedMBps += q.activeWave.stats.SpeedMBps
	}
	for _, c := range q.clients {
		if c.State == protocol.StateDeploying && c.SpeedMBps > 0 {
			// Avoid double-counting multicast receivers when wave sender already reports aggregate speed.
			if q.activeWave != nil && q.activeWave.clients[c.ID] && q.activeWave.stats.SpeedMBps > 0 {
				continue
			}
			totalSpeedMBps += c.SpeedMBps
		}
	}
	throttled := q.concurrencyThrottled
	throttleReason := q.concurrencyThrottleReason
	activeProbeID := q.activeHTTPProbeClient
	mcProbeCopy := cloneMulticastProbeReport(q.mcProbeReport)
	scanner := q.scanner
	smbDet := q.smbDetector
	mcAdapter := q.multicast
	q.mu.RUnlock()

	// Refresh server NIC & static multicast check under write lock if cache expired.
	q.mu.Lock()
	srvNIC := q.getServerNICLocked(false, serverIP, ifaceName)
	q.refreshStaticMulticastLocked(srvNIC, cfg)
	mcProbeCopy = cloneMulticastProbeReport(q.mcProbeReport)
	q.mu.Unlock()

	images := []protocol.ImageFile{}
	winpeISOs := []string{}
	plugins := []protocol.PluginStatus{}
	postInstall := protocol.PostInstallCatalog{
		Drivers:       []protocol.PostInstallItem{},
		Tools:         []protocol.PostInstallItem{},
		Scripts:       []protocol.PostInstallItem{},
		BuiltinTasks:  contract.BuiltinPostInstallTasks(),
		WingetPresets: contract.BuiltinWingetPresets(),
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

	if mcAdapter != nil {
		binPath, avail, notes := mcAdapter.Status()
		mcStatus.Available = avail
		mcStatus.BinaryPath = binPath
		mcStatus.Notes = notes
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
		Network: func() protocol.NetworkHealthSnapshot {
			var utilPct float64
			if srvNIC.SpeedMbps > 0 && totalSpeedMBps > 0 {
				utilPct = (totalSpeedMBps * 8.0 / float64(srvNIC.SpeedMbps)) * 100.0
				if utilPct > 100 {
					utilPct = 100
				}
			}
			alerts := netdiag.EvaluateServerAlerts(srvNIC, mcProbeCopy, mcStatus, clients, throttled, throttleReason)
			return protocol.NetworkHealthSnapshot{
				Server:                    srvNIC,
				AutoTuneEnabled:           cfg.NetworkAutoTune,
				TotalThroughputMBps:       totalSpeedMBps,
				LinkUtilizationPct:        utilPct,
				ConcurrencyThrottled:      throttled,
				ConcurrencyThrottleReason: throttleReason,
				ActiveProbeClientID:       activeProbeID,
				MulticastProbe:            mcProbeCopy,
				Alerts:                    alerts,
			}
		}(),
		ConfigPersisted: configPersisted,
		ConfigRestored:  configRestored,
		ServerTime:      time.Now(),
	}
}

func (q *QueueManager) detachClientFromWaveLocked(id string) {
	delete(q.clientMulticast, id)
	if q.activeWave != nil {
		delete(q.activeWave.clients, id)
	}
}

func (q *QueueManager) enqueueApprovedLocked(c *protocol.ClientStatus, targetDisk, customHostname string, cfg protocol.DeployConfig) {
	c.TargetDisk = targetDisk
	c.State = protocol.StateQueued
	c.ProgressPercent = 0
	c.SpeedMBps = 0
	c.ErrorMessage = ""
	c.StartedAt = nil
	c.FinishedAt = nil
	c.HasPostInstallLog = false
	c.PostInstallLogUpdatedAt = nil
	q.logStore.Delete(c.ID)
	delete(q.clientTasks, c.ID)
	q.detachClientFromWaveLocked(c.ID)
	c.CurrentStep = "Đang chờ lượt trong hàng đợi"

	custom := strings.TrimSpace(customHostname)
	if custom != "" {
		c.AssignedHostname = custom
	} else if strings.TrimSpace(c.AssignedHostname) == "" && strings.TrimSpace(c.DefaultHostname) != "" {
		c.AssignedHostname = strings.TrimSpace(c.DefaultHostname)
	} else if cfg.AssignHostname && strings.TrimSpace(c.AssignedHostname) == "" {
		prefix := cfg.HostnamePrefix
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

func (q *QueueManager) shouldThrottleUnicastLocked(cfg protocol.DeployConfig, active int) (bool, string) {
	if !cfg.NetworkAutoTune || active < 1 {
		return false, ""
	}
	srvNIC := q.getServerNICLocked(false, "", "")
	if srvNIC.SpeedMbps <= 0 {
		return false, ""
	}
	var totalMBps float64
	for _, c := range q.clients {
		if c.State == protocol.StateDeploying && c.SpeedMBps > 0 {
			totalMBps += c.SpeedMBps
		}
	}
	linkMBps := float64(srvNIC.SpeedMbps) / 8.0
	utilPct := (totalMBps / linkMBps) * 100.0
	if utilPct >= netdiag.UnicastThrottleHighUtilPct || (q.concurrencyThrottled && utilPct >= netdiag.UnicastThrottleLowUtilPct) {
		return true, fmt.Sprintf("Tạm giữ slot mới: đường truyền máy chủ đang tải %.0f%% (%.1f / %.0f MB/s)", utilPct, totalMBps, linkMBps)
	}
	return false, ""
}

func (q *QueueManager) scheduleLocked() *pendingWaveLaunch {
	cfg := q.configStore.Get()
	active := q.countActiveLocked()
	maxSlots := cfg.MaxConcurrency
	if maxSlots < 1 {
		maxSlots = 1
	}

	// Dispatch any ForceUnicast queued clients even when global MulticastEnabled is true.
	if cfg.MulticastEnabled {
		now := time.Now()
		remaining := make([]string, 0, len(q.waitQueue))
		for _, id := range q.waitQueue {
			c, ok := q.clients[id]
			if !ok || c.State != protocol.StateQueued {
				continue
			}
			if c.ForceUnicast && active < maxSlots {
				c.State = protocol.StateDeploying
				c.QueuePosition = 0
				c.CurrentStep = "Đã cấp slot Unicast — đang gửi lệnh bung ảnh"
				started := now
				c.StartedAt = &started
				c.FinishedAt = nil
				delete(q.clientMulticast, c.ID)
				q.taskSeq++
				q.clientTasks[c.ID] = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
				active++
				continue
			}
			remaining = append(remaining, id)
		}
		q.waitQueue = remaining
		q.concurrencyThrottled = false
		q.concurrencyThrottleReason = ""
		return q.scheduleMulticastLocked(cfg)
	}

	now := time.Now()
	throttled, throttleReason := q.shouldThrottleUnicastLocked(cfg, active)
	q.concurrencyThrottled = throttled
	q.concurrencyThrottleReason = throttleReason

	for active < maxSlots && len(q.waitQueue) > 0 {
		if throttled {
			for _, id := range q.waitQueue {
				if c, ok := q.clients[id]; ok && c.State == protocol.StateQueued {
					c.CurrentStep = "Tạm giữ slot — đường truyền máy chủ đang bão hòa"
				}
			}
			break
		}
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
		throttled, throttleReason = q.shouldThrottleUnicastLocked(cfg, active)
		q.concurrencyThrottled = throttled
		q.concurrencyThrottleReason = throttleReason
	}

	if len(q.waitQueue) == 0 {
		q.concurrencyThrottled = false
		q.concurrencyThrottleReason = ""
	}
	q.compactWaitQueueLocked()
	return nil
}

func (q *QueueManager) scheduleMulticastLocked(cfg protocol.DeployConfig) *pendingWaveLaunch {
	q.compactWaitQueueLocked()
	waiting := len(q.waitQueue)
	if waiting == 0 {
		return nil
	}
	if q.activeWave != nil {
		for _, id := range q.waitQueue {
			if c, ok := q.clients[id]; ok {
				c.CurrentStep = fmt.Sprintf("Đang chờ đợt phát Multicast kế tiếp (đợt %s đang chạy)", q.activeWave.id)
			}
		}
		return nil
	}

	minClients := cfg.MulticastMinClients
	if minClients < 1 {
		minClients = 1
	}
	if waiting < minClients {
		for _, id := range q.waitQueue {
			if c, ok := q.clients[id]; ok {
				c.CurrentStep = fmt.Sprintf("Đang chờ đủ máy vào đợt Multicast (%d/%d)", waiting, minClients)
			}
		}
		return nil
	}

	pending, _ := q.planMulticastWaveLocked(cfg, false)
	return pending
}

func (q *QueueManager) planMulticastWaveLocked(cfg protocol.DeployConfig, forced bool) (*pendingWaveLaunch, error) {
	q.compactWaitQueueLocked()
	if len(q.waitQueue) == 0 {
		return nil, errors.New("chưa có máy trạm nào trong hàng đợi để phát Multicast")
	}
	if q.multicast == nil {
		msg := "dịch vụ Multicast chưa được khởi tạo trên máy chủ"
		q.lastWaveErr = msg
		return nil, errors.New(msg)
	}
	if q.scanner == nil || strings.TrimSpace(cfg.ImageName) == "" {
		msg := "chưa chọn file ảnh hợp lệ để phát Multicast"
		q.lastWaveErr = msg
		return nil, errors.New(msg)
	}
	img, ok := q.scanner.FindImage(cfg.ImageName)
	if !ok {
		msg := fmt.Sprintf("không tìm thấy file ảnh %q trong thư mục images/", cfg.ImageName)
		q.lastWaveErr = msg
		return nil, errors.New(msg)
	}
	if !img.EngineReady {
		msg := fmt.Sprintf("engine %s cho file ảnh %q chưa sẵn sàng", img.Engine, img.Name)
		q.lastWaveErr = msg
		return nil, errors.New(msg)
	}

	batch := make([]*protocol.ClientStatus, 0, len(q.waitQueue))
	batchIDs := make([]string, 0, len(q.waitQueue))
	for _, id := range q.waitQueue {
		if c, exists := q.clients[id]; exists && c.State == protocol.StateQueued {
			batch = append(batch, c)
			batchIDs = append(batchIDs, id)
		}
	}
	if len(batch) == 0 {
		return nil, errors.New("chưa có máy trạm nào trong hàng đợi để phát Multicast")
	}

	q.waveSeq++
	sessionID := fmt.Sprintf("wave-%d", q.waveSeq)
	portBase := cfg.MulticastPortBase
	if portBase <= 0 {
		portBase = 9000
	}
	minRecv := len(batch)
	if !forced && cfg.MulticastMinClients > minRecv {
		minRecv = cfg.MulticastMinClients
	}

	ctx, cancel := context.WithCancel(context.Background())
	groupAddr := mcast.GroupAddrForPort(portBase)
	srvNIC := q.getServerNICLocked(false, "", "")
	clientSpeeds := make([]int, 0, len(batch))
	for _, c := range batch {
		if c.Registration.NIC != nil && c.Registration.NIC.SpeedMbps > 0 {
			clientSpeeds = append(clientSpeeds, c.Registration.NIC.SpeedMbps)
		}
	}
	var initialCeilingBps int64
	if cfg.NetworkAutoTune && strings.TrimSpace(cfg.MulticastMaxBitrate) == "" {
		initialCeilingBps, _ = netdiag.ComputeAutoMulticastCeilingBps(srvNIC.SpeedMbps, clientSpeeds, "")
	}
	req := MulticastRequest{
		SessionID:                 sessionID,
		ImagePath:                 filepath.Join(q.scanner.ImagesDir(), img.Name),
		ImageName:                 img.Name,
		ServerIP:                  q.serverIP,
		GroupAddr:                 groupAddr,
		PortBase:                  portBase,
		MinReceivers:              minRecv,
		WaitSec:                   cfg.MulticastWaitSec,
		Interface:                 q.ifaceName,
		MaxBitrate:                cfg.MulticastMaxBitrate,
		InitialBitrateBytesPerSec: initialCeilingBps,
		AdaptiveBitrate:           cfg.NetworkAutoTune,
		OnProgress: func(st mcast.SenderStats) {
			q.updateMulticastWaveStats(sessionID, st)
		},
	}

	now := time.Now()
	waveClients := make(map[string]bool, len(batch))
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
			GroupAddr:      groupAddr,
			PortBase:       portBase,
			StreamToEngine: streamToEngine,
		}
		waveClients[c.ID] = true
	}

	q.activeWave = &activeMulticastWave{
		id:        sessionID,
		imageName: img.Name,
		portBase:  portBase,
		clients:   waveClients,
		cancel:    cancel,
	}
	q.lastWaveErr = ""
	q.waitQueue = q.waitQueue[:0]

	return &pendingWaveLaunch{
		sessionID: sessionID,
		req:       req,
		ctx:       ctx,
		cancel:    cancel,
		batchIDs:  batchIDs,
	}, nil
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

func (q *QueueManager) isSelectedImageReadyLocked(cfg protocol.DeployConfig) bool {
	if strings.TrimSpace(cfg.ImageName) == "" {
		return false
	}
	if q.scanner == nil {
		return true
	}
	img, ok := q.scanner.FindImage(cfg.ImageName)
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
	_, ok := findDiskByPath(disks, path)
	return ok
}

func findDiskByPath(disks []protocol.DiskInfo, path string) (protocol.DiskInfo, bool) {
	for _, d := range disks {
		if d.Path == path {
			return d, true
		}
	}
	return protocol.DiskInfo{}, false
}

func (q *QueueManager) resolveImageSize(imageName string) int64 {
	if q == nil || q.scanner == nil || strings.TrimSpace(imageName) == "" {
		return 0
	}
	for _, img := range q.scanner.ScanImages() {
		if img.Name == imageName {
			return img.SizeBytes
		}
	}
	return 0
}

func (q *QueueManager) applyIdentityLocked(c *protocol.ClientStatus) {
	c.ShortCode = protocol.ShortPairingCode(c.Registration.IP, c.Registration.MAC)
	key := normalizeClientID(c.Registration.MAC)
	if key == "" {
		key = c.ID
	}
	if id, ok := q.machineStore.Get(key); ok {
		c.MachineLabel = id.Label
		c.DefaultHostname = id.DefaultHostname
		c.MachineNotes = id.Notes
	} else {
		c.MachineLabel = ""
		c.DefaultHostname = ""
		c.MachineNotes = ""
	}
	c.DisplayName = resolveClientDisplayName(c)
}

func resolveClientDisplayName(c *protocol.ClientStatus) string {
	if s := strings.TrimSpace(c.MachineLabel); s != "" {
		return s
	}
	if s := strings.TrimSpace(c.DefaultHostname); s != "" {
		return s
	}
	if s := strings.TrimSpace(c.Registration.ExistingHostname); s != "" {
		return s
	}
	if s := strings.TrimSpace(c.Registration.AssetTag); s != "" {
		return s
	}
	if model := strings.TrimSpace(c.Registration.Model); model != "" {
		if c.ShortCode != "" {
			return model + " " + c.ShortCode
		}
		return model
	}
	if mac := strings.TrimSpace(c.Registration.MAC); mac != "" {
		return mac
	}
	return c.ID
}

func resolveEffectiveLayout(ov *protocol.ClientLayoutOverride, cfg protocol.DeployConfig) (protocol.PartitionLayoutMode, int, []protocol.PartitionSpec) {
	if ov != nil && ov.LayoutMode != "" {
		cSize := ov.CSizeGB
		if cSize <= 0 {
			cSize = cfg.CSizeGB
		}
		return ov.LayoutMode, cSize, protocol.CloneCustomPartitions(ov.CustomPartitions)
	}
	return cfg.LayoutMode, cfg.CSizeGB, protocol.CloneCustomPartitions(cfg.CustomPartitions)
}

func evaluateClientDiskAndWarnings(c *protocol.ClientStatus, cfg protocol.DeployConfig, imageSizeBytes int64) {
	warnings := make([]string, 0)
	internalDisks := deploy.SelectInternalDisks(c.Registration.Disks)

	var chosen *protocol.DiskInfo
	if c.TargetDisk != "" {
		if d, ok := findDiskByPath(c.Registration.Disks, c.TargetDisk); ok {
			chosen = &d
		}
	}

	if chosen == nil {
		c.UsableDiskGiB = 0
		if len(c.Registration.Disks) == 0 {
			c.CapacityError = "không tìm thấy ổ đĩa nào trên máy trạm"
			warnings = append(warnings, "Không tìm thấy ổ đĩa nào trên máy trạm.")
		} else {
			c.CapacityError = "chưa chọn ổ cứng gắn trong hợp lệ (chỉ phát hiện ổ USB/di động)"
			warnings = append(warnings, "Không tìm thấy ổ cứng gắn trong (chỉ phát hiện ổ USB/di động) — cần chọn ổ và xác nhận USB nếu muốn bung ảnh.")
		}
	} else {
		mode, cSize, customParts := resolveEffectiveLayout(c.LayoutOverride, cfg)
		assess := deploy.AssessDiskPlan(deploy.PartitionPlanRequest{
			Disk:               *chosen,
			Firmware:           c.Registration.Firmware,
			LayoutMode:         mode,
			CSizeGB:            cSize,
			CustomPartitions:   customParts,
			AllowScaleDown:     cfg.AllowScaleDown,
			AllowRemovableDisk: c.AllowRemovableDisk,
			ImageSizeBytes:     imageSizeBytes,
		})
		c.UsableDiskGiB = assess.UsableGiB
		c.CapacityError = assess.BlockingError
		warnings = append(warnings, assess.Warnings...)
		if len(internalDisks) == 0 {
			warnings = append(warnings, "Máy trạm chỉ có ổ USB/di động — kiểm tra kỹ trước khi ghi đè.")
		}
	}

	if c.Registration.Firmware == protocol.FirmwareUEFI && c.Registration.SecureBoot {
		warnings = append(warnings, "Máy đang bật Secure Boot — có thể cần tắt trong BIOS nếu không khởi động được sau khi bung.")
	}
	c.Warnings = warnings
}

func enrichRegistration(reg protocol.ClientRegistration) protocol.ClientRegistration {
	out := cloneRegistration(reg)
	for i := range out.GPUs {
		if strings.TrimSpace(out.GPUs[i].Name) == "" {
			out.GPUs[i].Name = deploy.ResolveGPUName(out.GPUs[i].VendorID, out.GPUs[i].DeviceID)
		}
	}
	return out
}

func cloneRegistration(reg protocol.ClientRegistration) protocol.ClientRegistration {
	out := reg
	if reg.Disks != nil {
		out.Disks = make([]protocol.DiskInfo, len(reg.Disks))
		for i, d := range reg.Disks {
			dc := d
			if d.Partitions != nil {
				dc.Partitions = make([]protocol.DiskPartitionInfo, len(d.Partitions))
				copy(dc.Partitions, d.Partitions)
			}
			out.Disks[i] = dc
		}
	}
	if reg.GPUs != nil {
		out.GPUs = make([]protocol.GPUInfo, len(reg.GPUs))
		copy(out.GPUs, reg.GPUs)
	}
	if reg.NIC != nil {
		nc := *reg.NIC
		out.NIC = &nc
	}
	return out
}

func cloneClientStatus(c *protocol.ClientStatus) protocol.ClientStatus {
	out := *c
	out.Registration = cloneRegistration(c.Registration)
	out.LayoutOverride = protocol.CloneLayoutOverride(c.LayoutOverride)
	if c.Warnings != nil {
		out.Warnings = make([]string, len(c.Warnings))
		copy(out.Warnings, c.Warnings)
	}
	if c.NetworkProbe != nil {
		np := *c.NetworkProbe
		out.NetworkProbe = &np
	}
	if c.NetworkWarnings != nil {
		out.NetworkWarnings = make([]string, len(c.NetworkWarnings))
		copy(out.NetworkWarnings, c.NetworkWarnings)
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

// KnownMachines returns a copy of saved machines.json identities keyed by lowercase MAC.
func (q *QueueManager) KnownMachines() map[string]protocol.MachineIdentity {
	if q == nil || q.machineStore == nil {
		return map[string]protocol.MachineIdentity{}
	}
	return q.machineStore.List()
}

// ClientSnapshotByMAC returns current PXE client statuses keyed by lowercase MAC.
func (q *QueueManager) ClientSnapshotByMAC() map[string]protocol.ClientStatus {
	out := make(map[string]protocol.ClientStatus)
	if q == nil {
		return out
	}
	q.mu.RLock()
	defer q.mu.RUnlock()
	for _, c := range q.clients {
		mac := normalizeClientID(c.Registration.MAC)
		if mac != "" {
			out[mac] = cloneClientStatus(c)
		}
	}
	return out
}

// SetServerNetwork updates the live server IP, interface name, and DHCP mode (enforcing ProxyDHCP safety).
func (q *QueueManager) SetServerNetwork(serverIP, ifaceName string, mode protocol.DHCPMode) {
	q.mu.Lock()
	q.serverIP = strings.TrimSpace(serverIP)
	q.ifaceName = strings.TrimSpace(ifaceName)
	q.serverNICCacheAt = time.Time{}
	q.serverNICCache = protocol.ServerNetworkInfo{}
	if q.configStore != nil {
		q.configStore.SetMode(mode)
	}
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()
	notifyObservers(obs)
}

// ActiveImagingBusyReason returns a non-empty Vietnamese reason when active imaging or multicast
// prevents changing server network/PXE settings safely.
func (q *QueueManager) ActiveImagingBusyReason() string {
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.activeWave != nil || len(q.clientMulticast) > 0 {
		return "Đang chạy phiên Multicast — hãy hủy hoặc đợi hoàn tất trước khi đổi cấu hình mạng/PXE."
	}
	deploying := 0
	for _, c := range q.clients {
		if c.State == protocol.StateDeploying || c.State == protocol.StatePostDeploy {
			deploying++
		}
	}
	if deploying > 0 {
		return fmt.Sprintf("Đang có %d máy đang nạp ảnh — hãy đợi hoàn tất trước khi đổi cấu hình mạng/PXE.", deploying)
	}
	return ""
}
