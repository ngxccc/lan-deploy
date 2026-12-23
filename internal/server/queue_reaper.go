package server

import (
	"context"
	"fmt"
	"time"

	"lan-deploy/internal/contract"
)

const (
	// DefaultClientStaleTimeout is how long a live-polling PXE client may go
	// without heartbeating before being removed from the dashboard.
	DefaultClientStaleTimeout = 15 * time.Second
	// DefaultDeployStaleTimeout is how long an active deploying or post-deploy PXE
	// client may go without sending progress or heartbeat updates before being
	// marked failed and releasing its concurrency slot (e.g. after power loss).
	DefaultDeployStaleTimeout = 60 * time.Second
	// DefaultClientReapInterval is how often the background stale-client reaper runs.
	DefaultClientReapInterval = 5 * time.Second
)

func isPrunableClientState(state contract.ClientState) bool {
	switch state {
	case contract.StatePendingApproval, contract.StateQueued, contract.StateRejected, contract.StateFailed:
		return true
	default:
		return false
	}
}

func isActiveDeployState(state contract.ClientState) bool {
	return state == contract.StateDeploying || state == contract.StatePostDeploy
}

// PruneStaleClients removes PXE clients in live-polling states whose LastSeen is older than timeout
// (e.g. after a machine exits network boot, reboots, or powers off), and marks active deploying or
// post-deploy clients as failed once they stop reporting for longer than DefaultDeployStaleTimeout
// (releasing their concurrency slot and any empty multicast wave, then pruning them if they remain offline).
// Windows post-install and completed clients are never pruned.
func (q *QueueManager) PruneStaleClients(now time.Time, timeout time.Duration) int {
	if timeout <= 0 {
		return 0
	}
	deployTimeout := DefaultDeployStaleTimeout
	if timeout > deployTimeout {
		deployTimeout = timeout
	}
	return q.pruneStaleClients(now, timeout, deployTimeout)
}

func (q *QueueManager) pruneStaleClients(now time.Time, idleTimeout, deployTimeout time.Duration) int {
	if idleTimeout <= 0 {
		return 0
	}

	q.mu.Lock()
	removed := 0
	changed := false
	waitQueueDirty := false
	keptOrder := q.clientOrder[:0]
	for _, id := range q.clientOrder {
		c, ok := q.clients[id]
		if !ok {
			continue
		}
		if isPrunableClientState(c.State) && now.Sub(c.LastSeen) > idleTimeout {
			delete(q.clients, id)
			delete(q.clientTasks, id)
			delete(q.captureTasks, id)
			q.detachClientFromWaveLocked(id)
			q.logStore.Delete(id)
			waitQueueDirty = true
			removed++
			changed = true
			continue
		}
		if isActiveDeployState(c.State) && deployTimeout > 0 && now.Sub(c.LastSeen) > deployTimeout {
			finished := now
			c.State = contract.StateFailed
			c.SpeedMBps = 0
			c.QueuePosition = 0
			c.CurrentStep = "Mất kết nối máy trạm"
			c.ErrorMessage = fmt.Sprintf("Mất kết nối với máy trạm (không nhận tín hiệu quá %d giây — có thể máy đã tắt nguồn hoặc mất mạng)", int(deployTimeout.Seconds()))
			c.FinishedAt = &finished
			// Reset LastSeen so the failure reason remains visible for one idleTimeout
			// window before the powered-off client is pruned automatically.
			c.LastSeen = now
			delete(q.clientTasks, id)
			delete(q.captureTasks, id)
			q.detachClientFromWaveLocked(id)
			waitQueueDirty = true
			changed = true
		}
		keptOrder = append(keptOrder, id)
	}
	q.clientOrder = keptOrder
	if waitQueueDirty {
		q.compactWaitQueueLocked()
	}

	var waveCancel context.CancelFunc
	if q.waves.active != nil && len(q.waves.active.clients) == 0 {
		waveCancel = q.waves.active.cancel
		q.waves.active = nil
		changed = true
	}

	var pending *pendingWaveLaunch
	var obs []func()
	if changed {
		pending = q.scheduleLocked()
		obs = q.snapshotObserversLocked()
	}
	q.mu.Unlock()

	if waveCancel != nil {
		waveCancel()
	}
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
