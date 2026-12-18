package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"lan-deploy/internal/mcast"
)

// MulticastRequest holds validated parameters for a single native Go multicast wave.
type MulticastRequest struct {
	SessionID    string
	ImagePath    string
	ImageName    string
	ServerIP     string
	GroupAddr    string
	PortBase     int
	MinReceivers int
	WaitSec      int
	Interface    string
	MaxBitrate   string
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
		SessionID:     strings.TrimSpace(req.SessionID),
		GroupAddr:     groupAddr,
		ServerIP:      strings.TrimSpace(req.ServerIP),
		InterfaceName: strings.TrimSpace(req.Interface),
		PortBase:      req.PortBase,
		MinReceivers:  minRecv,
		MinWait:       2 * time.Second,
		MaxWait:       time.Duration(waitSec) * time.Second,
		MaxBitrate:    strings.TrimSpace(req.MaxBitrate),
	}, nil
}

// MulticastWaveRunner transmits imagePath for a validated mcast.SenderConfig until completion or cancellation.
type MulticastWaveRunner func(ctx context.Context, cfg mcast.SenderConfig, imagePath string) error

func defaultMulticastWaveRunner(ctx context.Context, cfg mcast.SenderConfig, imagePath string) error {
	sender, err := mcast.NewSender(cfg)
	if err != nil {
		return err
	}
	return sender.SendFile(ctx, imagePath)
}

// NativeMulticastService runs built-in Go reliable UDP multicast waves on behalf of QueueManager
// with zero external binaries (works identically out-of-the-box on Windows and Linux).
type NativeMulticastService struct {
	runner MulticastWaveRunner
	logf   func(string, ...interface{})
}

// NewNativeMulticastService creates a NativeMulticastService backed by runner
// (defaulting to internal/mcast.Sender.SendFile when runner is nil).
func NewNativeMulticastService(runner MulticastWaveRunner, logf func(string, ...interface{})) *NativeMulticastService {
	if runner == nil {
		runner = defaultMulticastWaveRunner
	}
	return &NativeMulticastService{
		runner: runner,
		logf:   logf,
	}
}

// Status reports built-in native Go multicast readiness.
func (s *NativeMulticastService) Status() (path string, available bool, notes string) {
	return "built-in", true, "Tích hợp sẵn trong LAN Deploy (Native Go Multicast — chạy ngay trên Windows & Linux, không cần cài udpcast)."
}

// Launch validates req synchronously and starts the multicast wave goroutine bound to ctx.
// When the wave completes or fails, onExit is invoked asynchronously with its terminal error.
// Callers cancel an in-flight wave by cancelling ctx; no shadow state is kept on the service.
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
			rateNote = "mặc định ~800m"
		}
		s.logf("[Multicast] Khởi chạy đợt %s (Native Go): %s -> %s:%d (ctrl :%d, tối thiểu %d máy, chờ %v, tốc độ %s)",
			cfg.SessionID, req.ImageName, cfg.GroupAddr, cfg.PortBase, cfg.PortBase+1, cfg.MinReceivers, cfg.MaxWait, rateNote)
	}

	runner := s.runner
	logf := s.logf
	imgPath := req.ImagePath
	go func() {
		runErr := runner(ctx, cfg, imgPath)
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
