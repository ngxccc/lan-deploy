package server

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

// MulticastRequest holds validated parameters for a single udp-sender multicast wave.
type MulticastRequest struct {
	SessionID    string
	BinaryPath   string
	ImagePath    string
	ImageName    string
	PortBase     int
	MinReceivers int
	WaitSec      int
	Interface    string
	MaxBitrate   string
}

// BuildUDPSenderSpec builds a shell-free CommandSpec for launching udp-sender.
func BuildUDPSenderSpec(req MulticastRequest) (deploy.CommandSpec, error) {
	bin := strings.TrimSpace(req.BinaryPath)
	if bin == "" {
		return deploy.CommandSpec{}, errors.New("udp-sender binary path is required")
	}
	imgPath := strings.TrimSpace(req.ImagePath)
	if imgPath == "" {
		return deploy.CommandSpec{}, errors.New("multicast image path is required")
	}
	if req.PortBase < 1024 || req.PortBase > 65500 || req.PortBase%2 != 0 {
		return deploy.CommandSpec{}, fmt.Errorf("multicast portbase phải là số chẵn từ 1024 đến 65500 (nhận %d)", req.PortBase)
	}
	minRecv := req.MinReceivers
	if minRecv < 1 {
		minRecv = 1
	}
	waitSec := req.WaitSec
	if waitSec < 5 {
		waitSec = 5
	}
	if err := deploy.ValidateMulticastBitrate(req.MaxBitrate); err != nil {
		return deploy.CommandSpec{}, err
	}

	args := []string{
		"--nopointopoint",
		"--nokbd",
		"--portbase", strconv.Itoa(req.PortBase),
		"--min-receivers", strconv.Itoa(minRecv),
		"--min-wait", "2",
		"--max-wait", strconv.Itoa(waitSec),
		"--file", imgPath,
	}
	iface := strings.TrimSpace(req.Interface)
	if runtime.GOOS != "windows" && iface != "" && iface != "lo" {
		args = append(args, "--interface", iface)
	}
	if rate := strings.TrimSpace(req.MaxBitrate); rate != "" {
		args = append(args, "--max-bitrate", rate)
	}
	return deploy.CommandSpec{Name: bin, Args: args}, nil
}

// MulticastRunner executes a udp-sender command until completion or cancellation.
type MulticastRunner func(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error

// MulticastManager supervises a single active udp-sender process on the server.
type MulticastManager struct {
	mu      sync.Mutex
	scanner *Scanner
	runner  MulticastRunner
	logf    func(string, ...interface{})
	onExit  func(sessionID string, err error)

	active    bool
	sessionID string
	imageName string
	portBase  int
	lastError string
	cancelFn  context.CancelFunc
	doneCh    chan struct{}
}

// NewMulticastManager creates a MulticastManager backed by deploy.RunCommandStream.
func NewMulticastManager(scanner *Scanner, logf func(string, ...interface{})) *MulticastManager {
	return &MulticastManager{
		scanner: scanner,
		runner:  deploy.RunCommandStream,
		logf:    logf,
	}
}

// SetOnExit registers a callback invoked asynchronously whenever a udp-sender wave exits.
func (m *MulticastManager) SetOnExit(fn func(sessionID string, err error)) {
	m.mu.Lock()
	m.onExit = fn
	m.mu.Unlock()
}

// SetRunner overrides the underlying process runner (for unit tests).
func (m *MulticastManager) SetRunner(fn MulticastRunner) {
	m.mu.Lock()
	if fn != nil {
		m.runner = fn
	}
	m.mu.Unlock()
}

// BinaryStatus reports whether udp-sender is available on the host.
func (m *MulticastManager) BinaryStatus() (path string, available bool, notes string) {
	if m == nil || m.scanner == nil {
		return "", false, "Chưa cấu hình thư mục dữ liệu để tìm udp-sender."
	}
	return m.scanner.FindUDPSender()
}

// StartSession starts a background udp-sender process for req.
func (m *MulticastManager) StartSession(req MulticastRequest) error {
	if m == nil {
		return errors.New("multicast manager chưa được khởi tạo")
	}
	if strings.TrimSpace(req.BinaryPath) == "" {
		binPath, ok, notes := m.BinaryStatus()
		if !ok {
			return errors.New(notes)
		}
		req.BinaryPath = binPath
	}

	spec, err := BuildUDPSenderSpec(req)
	if err != nil {
		return err
	}

	m.mu.Lock()
	if m.active {
		m.mu.Unlock()
		return fmt.Errorf("đang có đợt phát Multicast hoạt động (%s)", m.sessionID)
	}

	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	m.active = true
	m.sessionID = req.SessionID
	m.imageName = req.ImageName
	m.portBase = req.PortBase
	m.lastError = ""
	m.cancelFn = cancel
	m.doneCh = doneCh
	runner := m.runner
	logf := m.logf
	m.mu.Unlock()

	if logf != nil {
		logf("[Multicast] Khởi chạy đợt %s: %s", req.SessionID, spec.String())
	}

	go func() {
		defer close(doneCh)
		runErr := runner(ctx, spec, func(line string) {
			if logf != nil && strings.TrimSpace(line) != "" {
				logf("[udp-sender] %s", strings.TrimSpace(line))
			}
		})

		m.mu.Lock()
		// Ignore stale exit if a newer session somehow replaced this one.
		if m.sessionID == req.SessionID {
			m.active = false
			m.cancelFn = nil
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				m.lastError = runErr.Error()
			}
		}
		onExit := m.onExit
		m.mu.Unlock()

		if logf != nil {
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				logf("[Multicast] Đợt %s kết thúc với lỗi: %v", req.SessionID, runErr)
			} else {
				logf("[Multicast] Đợt %s đã kết thúc.", req.SessionID)
			}
		}
		if onExit != nil {
			onExit(req.SessionID, runErr)
		}
	}()

	return nil
}

// Cancel terminates the currently active udp-sender session (if any).
func (m *MulticastManager) Cancel() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	cancel := m.cancelFn
	wasActive := m.active
	m.active = false
	m.cancelFn = nil
	m.lastError = ""
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return wasActive
}

// Status returns a point-in-time MulticastStatus snapshot.
func (m *MulticastManager) Status() protocol.MulticastStatus {
	binPath, available, notes := m.BinaryStatus()
	st := protocol.MulticastStatus{
		Available:  available,
		BinaryPath: binPath,
		Notes:      notes,
	}
	if m == nil {
		return st
	}
	m.mu.Lock()
	st.Active = m.active
	if m.active {
		st.SessionID = m.sessionID
		st.ImageName = m.imageName
		st.PortBase = m.portBase
	}
	st.LastError = m.lastError
	m.mu.Unlock()
	return st
}
