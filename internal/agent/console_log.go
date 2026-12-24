package agent

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
)

const (
	// MaxConsoleLogBufferBytes caps the in-memory ring buffer so uploads always fit
	// within the server's 256 KiB /api/clients/{id}/logs limit.
	MaxConsoleLogBufferBytes = 256 * 1024

	// DefaultProgressLogInterval throttles repetitive [PROGRESS] lines on tty0/ttyS0.
	DefaultProgressLogInterval = 1500 * time.Millisecond

	// DefaultProgressHeartbeatInterval limits identical, unchanged [PROGRESS] lines to a
	// periodic liveness heartbeat instead of repeating every progressInterval.
	DefaultProgressHeartbeatInterval = 15 * time.Second

	truncationNotice = "[... older log lines truncated ...]\n"
)

// ConsoleLoggerOptions configures a ConsoleLogger.
type ConsoleLoggerOptions struct {
	// Primary is used as the fallback writer when no TTY devices are opened
	// (for example, in unit tests or desktop dry-run mode).
	Primary io.Writer

	// AutoOpenTTYs opens TTYPaths (default: /dev/tty0 and /dev/ttyS0) so logs
	// appear on both the local VGA/UEFI console and serial console simultaneously.
	AutoOpenTTYs bool

	// TTYPaths overrides the default TTY device list when AutoOpenTTYs is true.
	TTYPaths []string

	// LogFilePath optionally mirrors all logs to a local file (e.g. /var/log/lan-deploy.log).
	LogFilePath string

	// InitLogPath optionally seeds the in-memory buffer with early initramfs logs
	// (e.g. /var/log/lan-deploy-init.log) so server uploads include boot diagnostics.
	InitLogPath string

	// MaxBufferBytes caps the in-memory log buffer (defaults to MaxConsoleLogBufferBytes).
	MaxBufferBytes int

	// ProgressInterval throttles repeated [PROGRESS] lines (defaults to DefaultProgressLogInterval).
	ProgressInterval time.Duration

	// Now provides the current time for timestamps and progress throttling.
	Now func() time.Time
}

// ConsoleLogger writes structured agent logs simultaneously to VGA/UEFI (/dev/tty0),
// serial (/dev/ttyS0), an optional local log file, and a capped in-memory ring buffer
// for automatic upload to POST /api/clients/{id}/logs.
type ConsoleLogger struct {
	mu               sync.Mutex
	writers          []io.Writer
	closers          []io.Closer
	buf              []byte
	truncated        bool
	maxBufBytes      int
	progressInterval time.Duration
	now              func() time.Time

	lastProgressAt    time.Time
	lastProgressStep  string
	lastProgressState contract.ClientState
	lastProgressPct   float64
	lastProgressLine  string
}

// NewConsoleLogger initializes a thread-safe multi-output ConsoleLogger.
func NewConsoleLogger(opts ConsoleLoggerOptions) *ConsoleLogger {
	maxBuf := opts.MaxBufferBytes
	if maxBuf <= 0 {
		maxBuf = MaxConsoleLogBufferBytes
	}
	interval := opts.ProgressInterval
	if interval <= 0 {
		interval = DefaultProgressLogInterval
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	l := &ConsoleLogger{
		maxBufBytes:      maxBuf,
		progressInterval: interval,
		now:              nowFn,
		lastProgressPct:  -999,
	}

	ttyOpened := false
	if opts.AutoOpenTTYs {
		ttyPaths := opts.TTYPaths
		if len(ttyPaths) == 0 {
			ttyPaths = []string{"/dev/tty0", "/dev/ttyS0"}
		}
		for _, p := range ttyPaths {
			f, err := os.OpenFile(p, os.O_WRONLY, 0)
			if err != nil {
				continue
			}
			l.writers = append(l.writers, f)
			l.closers = append(l.closers, f)
			ttyOpened = true
		}
	}

	if !ttyOpened && opts.Primary != nil {
		l.writers = append(l.writers, opts.Primary)
	}

	if strings.TrimSpace(opts.LogFilePath) != "" {
		_ = os.MkdirAll(filepath.Dir(opts.LogFilePath), 0o755)
		if f, err := os.OpenFile(opts.LogFilePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			l.writers = append(l.writers, f)
			l.closers = append(l.closers, f)
		}
	}

	if strings.TrimSpace(opts.InitLogPath) != "" {
		if raw, err := readFileTail(opts.InitLogPath, l.maxBufBytes); err == nil && len(raw) > 0 {
			l.appendBufferLocked(raw)
		}
	}

	return l
}

// Close closes any opened TTY or log file handles.
func (l *ConsoleLogger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var firstErr error
	for _, c := range l.closers {
		if err := c.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	l.closers = nil
	return firstErr
}

// Logf formats a timestamped line and writes it to all configured outputs and the ring buffer.
func (l *ConsoleLogger) Logf(format string, args ...interface{}) {
	if l == nil {
		return
	}
	msg := strings.TrimRight(fmt.Sprintf(format, args...), "\r\n")
	if msg == "" {
		return
	}
	ts := l.now().Format("15:04:05")
	line := fmt.Sprintf("[%s] %s\n", ts, msg)
	l.writeRaw([]byte(line))
}

// PrintBanner renders a concise, scannable startup banner on the client console
// containing the Pairing Code, Server URL, Firmware, MAC, IP, Mode, and Disk count.
func (l *ConsoleLogger) PrintBanner(shortCode, serverURL, firmware, mac, ip, mode string, diskCount int) {
	if l == nil {
		return
	}
	if strings.TrimSpace(mode) == "" {
		mode = string(contract.AgentModeDeploy)
	}
	lines := []string{
		"============================================================",
		fmt.Sprintf(" LAN DEPLOY CLIENT  |  PAIRING CODE: %s", shortCode),
		"============================================================",
		fmt.Sprintf(" Server   : %s", serverURL),
		fmt.Sprintf(" Mode     : %s", strings.ToUpper(mode)),
		fmt.Sprintf(" Firmware : %s", firmware),
		fmt.Sprintf(" IP / MAC : %s  (%s)", ip, mac),
		fmt.Sprintf(" Disks    : %d detected", diskCount),
		"============================================================",
	}
	l.writeRaw([]byte(strings.Join(lines, "\n") + "\n"))
	ts := l.now().Format("15:04:05")
	summary := fmt.Sprintf("[%s] [AGENT] Pairing Code: %s | Server: %s | Firmware: %s | MAC: %s | IP: %s | Disks: %d\n",
		ts, shortCode, serverURL, firmware, mac, ip, diskCount)
	l.mu.Lock()
	l.appendBufferLocked([]byte(summary))
	l.mu.Unlock()
}

// LogProgress emits a throttled [PROGRESS] line on the client console.
// Step changes, state transitions, completion (100%), and errors always emit immediately.
// Identical, unchanged lines are suppressed until DefaultProgressHeartbeatInterval elapses.
func (l *ConsoleLogger) LogProgress(upd contract.ProgressUpdate) {
	if l == nil {
		return
	}
	now := l.now()
	step := strings.TrimSpace(upd.CurrentStep)
	errMsg := strings.TrimSpace(upd.ErrorMessage)

	var parts []string
	if upd.ProgressPercent >= 0 {
		parts = append(parts, fmt.Sprintf("%.0f%%", upd.ProgressPercent))
	}
	if upd.SpeedMBps > 0 {
		parts = append(parts, fmt.Sprintf("%.1f MB/s", upd.SpeedMBps))
	}
	if step != "" {
		parts = append(parts, step)
	} else if upd.State != "" {
		parts = append(parts, string(upd.State))
	}
	if errMsg != "" {
		parts = append(parts, "ERROR: "+errMsg)
	}
	if len(parts) == 0 {
		return
	}
	line := strings.Join(parts, " | ")

	heartbeatInterval := DefaultProgressHeartbeatInterval
	if l.progressInterval > heartbeatInterval {
		heartbeatInterval = l.progressInterval
	}

	l.mu.Lock()
	shouldEmit := false
	switch {
	case errMsg != "":
		shouldEmit = true
	case upd.State != "" && upd.State != l.lastProgressState:
		shouldEmit = true
	case step != "" && step != l.lastProgressStep:
		shouldEmit = true
	case upd.ProgressPercent >= 100 && l.lastProgressPct < 100:
		shouldEmit = true
	case l.lastProgressAt.IsZero():
		shouldEmit = true
	case line == l.lastProgressLine:
		shouldEmit = now.Sub(l.lastProgressAt) >= heartbeatInterval
	case now.Sub(l.lastProgressAt) >= l.progressInterval:
		shouldEmit = true
	}
	if !shouldEmit {
		l.mu.Unlock()
		return
	}
	l.lastProgressAt = now
	l.lastProgressStep = step
	l.lastProgressState = upd.State
	l.lastProgressPct = upd.ProgressPercent
	l.lastProgressLine = line
	l.mu.Unlock()

	l.Logf("[PROGRESS] %s", line)
}

// Snapshot returns the buffered client logs (capped at MaxBufferBytes).
func (l *ConsoleLogger) Snapshot() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.truncated || l.maxBufBytes <= len(truncationNotice) {
		return string(l.buf)
	}
	keep := l.maxBufBytes - len(truncationNotice)
	tail := l.buf
	if len(tail) > keep {
		tail = tail[len(tail)-keep:]
		if nl := bytes.IndexByte(tail, '\n'); nl >= 0 && nl+1 < len(tail) {
			tail = tail[nl+1:]
		}
	}
	var sb strings.Builder
	sb.Grow(len(truncationNotice) + len(tail))
	sb.WriteString(truncationNotice)
	sb.Write(tail)
	return sb.String()
}

func (l *ConsoleLogger) writeRaw(data []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range l.writers {
		_, _ = w.Write(data)
	}
	l.appendBufferLocked(data)
}

func (l *ConsoleLogger) appendBufferLocked(data []byte) {
	if len(data) == 0 || l.maxBufBytes <= 0 {
		return
	}
	l.buf = append(l.buf, data...)
	noticeLen := len(truncationNotice)
	if l.maxBufBytes <= noticeLen {
		if len(l.buf) > l.maxBufBytes {
			copy(l.buf, l.buf[len(l.buf)-l.maxBufBytes:])
			l.buf = l.buf[:l.maxBufBytes]
		}
		return
	}
	if !l.truncated && len(l.buf) <= l.maxBufBytes {
		return
	}
	l.truncated = true
	keep := l.maxBufBytes - noticeLen
	slack := l.maxBufBytes / 4
	if slack < 4096 {
		slack = 4096
	}
	if len(l.buf) <= keep+slack {
		return
	}
	tail := l.buf[len(l.buf)-keep:]
	if nl := bytes.IndexByte(tail, '\n'); nl >= 0 && nl+1 < len(tail) {
		tail = tail[nl+1:]
	}
	copy(l.buf, tail)
	l.buf = l.buf[:len(tail)]
}

func readFileTail(path string, maxBytes int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		return nil, nil
	}
	readCap := int64(maxBytes)
	if info.Size() > readCap {
		if _, err := f.Seek(info.Size()-readCap, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, readCap))
}
