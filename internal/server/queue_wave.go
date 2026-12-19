package server

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/mcast"
	"lan-deploy/internal/netdiag"
)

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

// waveState owns the active multicast wave, sequence counter, last error, and
// per-client multicast task assignments. All methods assume the caller holds QueueManager.mu.
type waveState struct {
	active      *activeMulticastWave
	seq         uint64
	lastErr     string
	clientTasks map[string]*contract.MulticastTask
}

func newWaveState() waveState {
	return waveState{
		clientTasks: make(map[string]*contract.MulticastTask),
	}
}

func (w *waveState) nextID() string {
	w.seq++
	return fmt.Sprintf("wave-%d", w.seq)
}

func (w *waveState) isActive() bool {
	return w.active != nil
}

func (w *waveState) hasActiveClients() bool {
	return w.active != nil || len(w.clientTasks) > 0
}

func (w *waveState) hasClient(id string) bool {
	return w.active != nil && w.active.clients[id]
}

func (w *waveState) taskFor(id string) *contract.MulticastTask {
	return w.clientTasks[id]
}

func (w *waveState) assignTask(id string, task *contract.MulticastTask) {
	w.clientTasks[id] = task
}

func (w *waveState) clearTask(id string) {
	delete(w.clientTasks, id)
}

func (w *waveState) detachClient(id string) {
	delete(w.clientTasks, id)
	if w.active != nil {
		delete(w.active.clients, id)
	}
}

func (w *waveState) begin(wave *activeMulticastWave) {
	w.active = wave
	w.lastErr = ""
}

func (w *waveState) updateStats(sessionID string, st mcast.SenderStats) bool {
	if w.active == nil || w.active.id != sessionID {
		return false
	}
	w.active.stats = st
	return true
}

func (w *waveState) finish(sessionID string, runErr error) bool {
	if w.active == nil || w.active.id != sessionID {
		return false
	}
	if w.active.cancel != nil {
		w.active.cancel()
	}
	w.active = nil
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		w.lastErr = runErr.Error()
	}
	return true
}

func (w *waveState) cancelAll() (wasActive bool, cancelFn context.CancelFunc, clientIDs []string) {
	wasActive = w.active != nil
	if w.active != nil {
		cancelFn = w.active.cancel
		clientIDs = make([]string, 0, len(w.active.clients))
		for id := range w.active.clients {
			clientIDs = append(clientIDs, id)
			delete(w.clientTasks, id)
		}
		w.active = nil
	}
	w.lastErr = ""
	return wasActive, cancelFn, clientIDs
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
	if q.waves.active != nil {
		activeID := q.waves.active.id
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
	wasActive := q.waves.active != nil
	if q.waves.active != nil {
		cancelFn = q.waves.active.cancel
		now := time.Now()
		for id := range q.waves.active.clients {
			if c, ok := q.clients[id]; ok && c.State == contract.StateDeploying {
				c.State = contract.StateFailed
				c.SpeedMBps = 0
				c.QueuePosition = 0
				c.CurrentStep = "Đợt Multicast đã bị hủy"
				c.ErrorMessage = "Đợt phát Multicast đã bị hủy bởi quản trị viên"
				c.FinishedAt = &now
			}
			delete(q.waves.clientTasks, id)
		}
		q.waves.active = nil
	}
	q.waves.lastErr = ""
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
	if q.waves.active != nil && q.waves.active.id == pending.sessionID {
		q.waves.active.cancel()
		q.waves.active = nil
		q.waves.lastErr = err.Error()

		requeue := make([]string, 0, len(pending.batchIDs)+len(q.waitQueue))
		for _, id := range pending.batchIDs {
			c, ok := q.clients[id]
			if !ok {
				continue
			}
			if mc, hasMC := q.waves.clientTasks[id]; hasMC && mc != nil && mc.SessionID == pending.sessionID && c.State == contract.StateDeploying {
				c.State = contract.StateQueued
				c.StartedAt = nil
				c.CurrentStep = "Đang chờ lượt trong hàng đợi"
				delete(q.clientTasks, id)
				delete(q.waves.clientTasks, id)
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
	if q.waves.active != nil && q.waves.active.id == sessionID {
		q.waves.active.cancel()
		q.waves.active = nil
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			q.waves.lastErr = runErr.Error()
		}
		pending = q.scheduleLocked()
	}
	obs := q.snapshotObserversLocked()
	q.mu.Unlock()

	_ = q.startPendingWave(pending)
	notifyObservers(obs)
}

func (q *QueueManager) detachClientFromWaveLocked(id string) {
	delete(q.waves.clientTasks, id)
	if q.waves.active != nil {
		delete(q.waves.active.clients, id)
	}
}

func (q *QueueManager) scheduleMulticastLocked(cfg contract.DeployConfig) *pendingWaveLaunch {
	q.compactWaitQueueLocked()
	waiting := len(q.waitQueue)
	if waiting == 0 {
		return nil
	}
	if q.waves.active != nil {
		for _, id := range q.waitQueue {
			if c, ok := q.clients[id]; ok {
				c.CurrentStep = fmt.Sprintf("Đang chờ đợt phát Multicast kế tiếp (đợt %s đang chạy)", q.waves.active.id)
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

func (q *QueueManager) planMulticastWaveLocked(cfg contract.DeployConfig, forced bool) (*pendingWaveLaunch, error) {
	q.compactWaitQueueLocked()
	if len(q.waitQueue) == 0 {
		return nil, errors.New("chưa có máy trạm nào trong hàng đợi để phát Multicast")
	}
	if q.multicast == nil {
		msg := "dịch vụ Multicast chưa được khởi tạo trên máy chủ"
		q.waves.lastErr = msg
		return nil, errors.New(msg)
	}
	if q.scanner == nil || strings.TrimSpace(cfg.ImageName) == "" {
		msg := "chưa chọn file ảnh hợp lệ để phát Multicast"
		q.waves.lastErr = msg
		return nil, errors.New(msg)
	}
	img, ok := q.scanner.FindImage(cfg.ImageName)
	if !ok {
		msg := fmt.Sprintf("không tìm thấy file ảnh %q trong thư mục images/", cfg.ImageName)
		q.waves.lastErr = msg
		return nil, errors.New(msg)
	}
	if !img.EngineReady {
		msg := fmt.Sprintf("engine %s cho file ảnh %q chưa sẵn sàng", img.Engine, img.Name)
		q.waves.lastErr = msg
		return nil, errors.New(msg)
	}

	batch := make([]*contract.ClientStatus, 0, len(q.waitQueue))
	batchIDs := make([]string, 0, len(q.waitQueue))
	for _, id := range q.waitQueue {
		if c, exists := q.clients[id]; exists && c.State == contract.StateQueued {
			batch = append(batch, c)
			batchIDs = append(batchIDs, id)
		}
	}
	if len(batch) == 0 {
		return nil, errors.New("chưa có máy trạm nào trong hàng đợi để phát Multicast")
	}

	q.waves.seq++
	sessionID := fmt.Sprintf("wave-%d", q.waves.seq)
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
	streamToEngine := img.Engine == contract.EnginePartclone

	for _, c := range batch {
		c.State = contract.StateDeploying
		c.QueuePosition = 0
		c.CurrentStep = fmt.Sprintf("Đợt Multicast %s — đang đồng bộ %d máy", sessionID, len(batch))
		started := now
		c.StartedAt = &started
		c.FinishedAt = nil

		q.taskSeq++
		q.clientTasks[c.ID] = fmt.Sprintf("task-%d-%s", q.taskSeq, c.ID)
		q.waves.clientTasks[c.ID] = &contract.MulticastTask{
			SessionID:      sessionID,
			ServerIP:       q.serverIP,
			GroupAddr:      groupAddr,
			PortBase:       portBase,
			StreamToEngine: streamToEngine,
		}
		waveClients[c.ID] = true
	}

	q.waves.active = &activeMulticastWave{
		id:        sessionID,
		imageName: img.Name,
		portBase:  portBase,
		clients:   waveClients,
		cancel:    cancel,
	}
	q.waves.lastErr = ""
	q.waitQueue = q.waitQueue[:0]

	return &pendingWaveLaunch{
		sessionID: sessionID,
		req:       req,
		ctx:       ctx,
		cancel:    cancel,
		batchIDs:  batchIDs,
	}, nil
}
