package server

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"lan-deploy/internal/deploy"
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

// MulticastProcessAdapter is a stateless subprocess adapter that validates and runs udp-sender
// waves on behalf of QueueManager without mirroring wave state or holding a second lock.
type MulticastProcessAdapter struct {
	scanner *Scanner
	runner  MulticastRunner
	logf    func(string, ...interface{})
}

// NewMulticastProcessAdapter creates a MulticastProcessAdapter backed by runner
// (defaulting to deploy.RunCommandStream when runner is nil).
func NewMulticastProcessAdapter(scanner *Scanner, runner MulticastRunner, logf func(string, ...interface{})) *MulticastProcessAdapter {
	if runner == nil {
		runner = deploy.RunCommandStream
	}
	return &MulticastProcessAdapter{
		scanner: scanner,
		runner:  runner,
		logf:    logf,
	}
}

// BinaryStatus reports whether udp-sender is available on the host.
func (a *MulticastProcessAdapter) BinaryStatus() (path string, available bool, notes string) {
	if a == nil || a.scanner == nil {
		return "", false, "Chưa cấu hình thư mục dữ liệu để tìm udp-sender."
	}
	return a.scanner.FindUDPSender()
}

// Launch validates req synchronously and spawns udp-sender in a background goroutine bound to ctx.
// When the subprocess exits, onExit is invoked asynchronously with its terminal error.
// Callers cancel an in-flight wave by cancelling ctx; no shadow state is kept on the adapter.
func (a *MulticastProcessAdapter) Launch(ctx context.Context, req MulticastRequest, onExit func(err error)) error {
	if a == nil {
		return errors.New("dịch vụ Multicast (udp-sender) chưa được khởi tạo trên máy chủ")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if strings.TrimSpace(req.BinaryPath) == "" {
		binPath, ok, notes := a.BinaryStatus()
		if !ok {
			return errors.New(notes)
		}
		req.BinaryPath = binPath
	}

	spec, err := BuildUDPSenderSpec(req)
	if err != nil {
		return err
	}

	if a.logf != nil {
		a.logf("[Multicast] Khởi chạy đợt %s: %s", req.SessionID, spec.String())
	}

	runner := a.runner
	logf := a.logf
	go func() {
		runErr := runner(ctx, spec, func(line string) {
			if logf != nil && strings.TrimSpace(line) != "" {
				logf("[udp-sender] %s", strings.TrimSpace(line))
			}
		})
		if logf != nil {
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				logf("[Multicast] Đợt %s kết thúc với lỗi: %v", req.SessionID, runErr)
			} else {
				logf("[Multicast] Đợt %s đã kết thúc.", req.SessionID)
			}
		}
		if onExit != nil {
			onExit(runErr)
		}
	}()

	return nil
}
