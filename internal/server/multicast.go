package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/mcast"
)

// MulticastRequest holds validated parameters for a single native Go multicast wave.
type MulticastRequest struct {
	SessionID                 string
	ImagePath                 string
	ImageName                 string
	ServerIP                  string
	GroupAddr                 string
	PortBase                  int
	MinReceivers              int
	WaitSec                   int
	Interface                 string
	MaxBitrate                string
	InitialBitrateBytesPerSec int64
	AdaptiveBitrate           bool
	OnProgress                func(mcast.SenderStats)
}

// BuildMulticastSenderConfig validates req and builds a mcast.SenderConfig for the native Go multicast engine.
func BuildMulticastSenderConfig(req MulticastRequest) (mcast.SenderConfig, error) {
	if strings.TrimSpace(req.SessionID) == "" {
		return mcast.SenderConfig{}, errors.New("multicast session ID is required")
	}
	imgPath := strings.TrimSpace(req.ImagePath)
	if imgPath == "" {
		return mcast.SenderConfig{}, errors.New("multicast image path is required")
	}
	if err := mcast.ValidatePortBase(req.PortBase); err != nil {
		return mcast.SenderConfig{}, err
	}
	if err := mcast.ValidateBitrate(req.MaxBitrate); err != nil {
		return mcast.SenderConfig{}, err
	}
	minRecv := req.MinReceivers
	if minRecv < 1 {
		minRecv = 1
	}
	waitSec := req.WaitSec
	if waitSec < 5 {
		waitSec = 5
	}
	groupAddr := strings.TrimSpace(req.GroupAddr)
	if groupAddr == "" {
		groupAddr = mcast.GroupAddrForPort(req.PortBase)
	}
	return mcast.SenderConfig{
		SessionID:                 strings.TrimSpace(req.SessionID),
		GroupAddr:                 groupAddr,
		ServerIP:                  strings.TrimSpace(req.ServerIP),
		InterfaceName:             strings.TrimSpace(req.Interface),
		PortBase:                  req.PortBase,
		MinReceivers:              minRecv,
		MinWait:                   2 * time.Second,
		MaxWait:                   time.Duration(waitSec) * time.Second,
		MaxBitrate:                strings.TrimSpace(req.MaxBitrate),
		InitialBitrateBytesPerSec: req.InitialBitrateBytesPerSec,
		AdaptiveBitrate:           req.AdaptiveBitrate,
		OnProgress:                req.OnProgress,
	}, nil
}

// MulticastWaveRunner transmits imagePath for a validated mcast.SenderConfig until completion or cancellation.
type MulticastWaveRunner func(ctx context.Context, cfg mcast.SenderConfig, imagePath string) error

// NativeMulticastService runs built-in Go reliable UDP multicast waves on behalf of QueueManager
// with zero external binaries (works identically out-of-the-box on Windows and Linux).
type NativeMulticastService struct {
	runner        MulticastWaveRunner
	logf          func(string, ...interface{})
	mu            sync.Mutex
	activeSenders map[string]*mcast.Sender
}

// NewNativeMulticastService creates a NativeMulticastService backed by runner
// (defaulting to internal/mcast.Sender.SendFile when runner is nil).
func NewNativeMulticastService(runner MulticastWaveRunner, logf func(string, ...interface{})) *NativeMulticastService {
	return &NativeMulticastService{
		runner:        runner,
		logf:          logf,
		activeSenders: make(map[string]*mcast.Sender),
	}
}

// Status reports built-in native Go multicast readiness.
func (s *NativeMulticastService) Status() (path string, available bool, notes string) {
	return "built-in", true, "Tích hợp sẵn trong LAN Deploy (Native Go Multicast — chạy ngay trên Windows & Linux, không cần cài udpcast)."
}

// CheckSocket validates that the host can open an outbound IPv4 multicast UDP socket.
func (s *NativeMulticastService) CheckSocket(groupAddr, serverIP string, portBase int) error {
	return mcast.CheckMulticastSocket(groupAddr, serverIP, portBase)
}

// KickReceiver removes peerID from an in-flight wave and sends it a unicast ABORT.
func (s *NativeMulticastService) KickReceiver(sessionID, peerID, reason string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	sender := s.activeSenders[strings.TrimSpace(sessionID)]
	s.mu.Unlock()
	if sender == nil {
		return false
	}
	return sender.KickReceiver(peerID, reason)
}

// RunProbeWave sends an in-memory mini-burst over native LDMC multicast to measure real switch/NIC readiness.
func (s *NativeMulticastService) RunProbeWave(ctx context.Context, cfg mcast.SenderConfig, payloadBytes int64) (mcast.SenderStats, error) {
	if payloadBytes <= 0 {
		payloadBytes = 1536 * 1024
	}
	var lastStats mcast.SenderStats
	var statsMu sync.Mutex
	origProgress := cfg.OnProgress
	cfg.OnProgress = func(st mcast.SenderStats) {
		statsMu.Lock()
		lastStats = st
		statsMu.Unlock()
		if origProgress != nil {
			origProgress(st)
		}
	}
	if cfg.Logf == nil {
		cfg.Logf = s.logf
	}
	sender, err := mcast.NewSender(cfg)
	if err != nil {
		return mcast.SenderStats{}, err
	}
	// Deterministic non-zero repeating pattern in RAM (zero disk I/O).
	pattern := make([]byte, 32*1024)
	for i := range pattern {
		pattern[i] = byte((i*31 + 17) & 0xFF)
	}
	reader := &patternReader{buf: pattern, remaining: payloadBytes}
	runErr := sender.SendReader(ctx, reader, payloadBytes)
	statsMu.Lock()
	st := lastStats
	statsMu.Unlock()
	return st, runErr
}

type patternReader struct {
	buf       []byte
	offset    int
	remaining int64
}

func (p *patternReader) Read(dst []byte) (int, error) {
	if p.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(dst)) > p.remaining {
		dst = dst[:p.remaining]
	}
	n := 0
	for n < len(dst) {
		copied := copy(dst[n:], p.buf[p.offset:])
		n += copied
		p.offset = (p.offset + copied) % len(p.buf)
	}
	p.remaining -= int64(n)
	return n, nil
}

// Launch validates req synchronously and starts the multicast wave goroutine bound to ctx.
// When the wave completes or fails, onExit is invoked asynchronously with its terminal error.
// Callers cancel an in-flight wave by cancelling ctx; active sender handles are cleaned up on exit.
func (s *NativeMulticastService) Launch(ctx context.Context, req MulticastRequest, onExit func(err error)) error {
	if s == nil {
		return errors.New("dịch vụ Multicast chưa được khởi tạo trên máy chủ")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	cfg, err := BuildMulticastSenderConfig(req)
	if err != nil {
		return err
	}
	if info, statErr := os.Stat(req.ImagePath); statErr != nil || info.IsDir() {
		if statErr != nil {
			return fmt.Errorf("không thể đọc file ảnh Multicast %q: %w", req.ImageName, statErr)
		}
		return fmt.Errorf("đường dẫn ảnh Multicast %q là thư mục, không phải tập tin", req.ImageName)
	}
	cfg.Logf = s.logf

	if s.logf != nil {
		rateNote := cfg.MaxBitrate
		if rateNote == "" {
			if cfg.InitialBitrateBytesPerSec > 0 {
				rateNote = fmt.Sprintf("tự động %.0fm", float64(cfg.InitialBitrateBytesPerSec)*8.0/1000000.0)
			} else {
				rateNote = "mặc định ~800m"
			}
		}
		s.logf("[Multicast] Khởi chạy đợt %s (Native Go): %s -> %s:%d (ctrl :%d, tối thiểu %d máy, chờ %v, tốc độ %s, AIMD=%v)",
			cfg.SessionID, req.ImageName, cfg.GroupAddr, cfg.PortBase, cfg.PortBase+1, cfg.MinReceivers, cfg.MaxWait, rateNote, cfg.AdaptiveBitrate)
	}

	customRunner := s.runner
	logf := s.logf
	imgPath := req.ImagePath
	go func() {
		var runErr error
		if customRunner != nil {
			runErr = customRunner(ctx, cfg, imgPath)
		} else {
			sender, serr := mcast.NewSender(cfg)
			if serr != nil {
				runErr = serr
			} else {
				s.mu.Lock()
				s.activeSenders[cfg.SessionID] = sender
				s.mu.Unlock()
				defer func() {
					s.mu.Lock()
					delete(s.activeSenders, cfg.SessionID)
					s.mu.Unlock()
				}()
				runErr = sender.SendFile(ctx, imgPath)
			}
		}
		if logf != nil {
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				logf("[Multicast] Đợt %s kết thúc với lỗi: %v", cfg.SessionID, runErr)
			} else {
				logf("[Multicast] Đợt %s đã kết thúc.", cfg.SessionID)
			}
		}
		if onExit != nil {
			onExit(runErr)
		}
	}()

	return nil
}

// Ensure bytes package isn't unused if patternReader stays pure slice copy.
var _ = bytes.NewReader
