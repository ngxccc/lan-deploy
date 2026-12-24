package agent

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestConsoleLoggerMultiOutputAndRingBufferCap(t *testing.T) {
	tmp := t.TempDir()
	tty0Path := filepath.Join(tmp, "tty0")
	ttyS0Path := filepath.Join(tmp, "ttyS0")
	logFilePath := filepath.Join(tmp, "lan-deploy.log")
	initLogPath := filepath.Join(tmp, "lan-deploy-init.log")

	// Pre-create simulated TTY files (os.OpenFile with O_WRONLY without O_CREATE requires existing device/file).
	if err := os.WriteFile(tty0Path, nil, 0o644); err != nil {
		t.Fatalf("create tty0: %v", err)
	}
	if err := os.WriteFile(ttyS0Path, nil, 0o644); err != nil {
		t.Fatalf("create ttyS0: %v", err)
	}
	if err := os.WriteFile(initLogPath, []byte("[init] Booting minimal client...\n"), 0o644); err != nil {
		t.Fatalf("create init log: %v", err)
	}

	fixedNow := time.Date(2026, 12, 19, 10, 20, 30, 0, time.UTC)
	var fallback bytes.Buffer
	cl := NewConsoleLogger(ConsoleLoggerOptions{
		Primary:        &fallback,
		AutoOpenTTYs:   true,
		TTYPaths:       []string{tty0Path, ttyS0Path},
		LogFilePath:    logFilePath,
		InitLogPath:    initLogPath,
		MaxBufferBytes: 256,
		Now:            func() time.Time { return fixedNow },
	})
	defer func() { _ = cl.Close() }()

	cl.PrintBanner("#A1B2", "http://192.168.10.1:8080", "uefi", "aa:bb:cc:dd:ee:ff", "192.168.10.50", "deploy", 2)
	cl.Logf("[RESTORE] Writing Windows partition...")

	// Primary fallback must stay empty when TTYs were opened (prevents duplicate lines on /dev/console).
	if fallback.Len() != 0 {
		t.Fatalf("expected empty fallback when TTYs opened, got %q", fallback.String())
	}

	for name, p := range map[string]string{
		"tty0":     tty0Path,
		"ttyS0":    ttyS0Path,
		"log_file": logFilePath,
	} {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		text := string(data)
		for _, want := range []string{"PAIRING CODE: #A1B2", "Mode     : DEPLOY", "[10:20:30] [RESTORE] Writing Windows partition..."} {
			if !strings.Contains(text, want) {
				t.Errorf("%s missing %q\ngot:\n%s", name, want, text)
			}
		}
	}

	// Ring buffer must be capped at MaxBufferBytes (256) and include the truncation notice + latest line.
	snap := cl.Snapshot()
	if len(snap) > 256 {
		t.Fatalf("snapshot len = %d, want <= 256", len(snap))
	}
	if !strings.Contains(snap, truncationNotice) {
		t.Errorf("expected truncation notice in capped snapshot, got:\n%s", snap)
	}
	if !strings.Contains(snap, "[RESTORE] Writing Windows partition...") {
		t.Errorf("expected latest log line in snapshot, got:\n%s", snap)
	}
}

func TestConsoleLoggerProgressThrottling(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	cl := NewConsoleLogger(ConsoleLoggerOptions{
		Primary:          &out,
		ProgressInterval: 1500 * time.Millisecond,
		Now:              func() time.Time { return now },
	})

	// First progress emits immediately.
	cl.LogProgress(contract.ProgressUpdate{
		State:           contract.StateDeploying,
		ProgressPercent: 10,
		SpeedMBps:       120.5,
		CurrentStep:     "Applying image",
	})
	// 500ms later on same step -> throttled.
	now = now.Add(500 * time.Millisecond)
	cl.LogProgress(contract.ProgressUpdate{
		State:           contract.StateDeploying,
		ProgressPercent: 15,
		SpeedMBps:       125.0,
		CurrentStep:     "Applying image",
	})
	// 1600ms after first -> emits.
	now = now.Add(1100 * time.Millisecond)
	cl.LogProgress(contract.ProgressUpdate{
		State:           contract.StateDeploying,
		ProgressPercent: 45,
		SpeedMBps:       180.0,
		CurrentStep:     "Applying image",
	})
	// Step change 100ms later -> emits immediately.
	now = now.Add(100 * time.Millisecond)
	cl.LogProgress(contract.ProgressUpdate{
		State:           contract.StateDeploying,
		ProgressPercent: 90,
		CurrentStep:     "Patching BCD",
	})
	// Error 100ms later -> emits immediately.
	now = now.Add(100 * time.Millisecond)
	cl.LogProgress(contract.ProgressUpdate{
		State:           contract.StateFailed,
		ProgressPercent: -1,
		CurrentStep:     "Failed",
		ErrorMessage:    "disk full",
	})

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 emitted progress lines, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "10% | 120.5 MB/s | Applying image") {
		t.Errorf("line 0 = %q", lines[0])
	}
	if !strings.Contains(lines[1], "45% | 180.0 MB/s | Applying image") {
		t.Errorf("line 1 = %q", lines[1])
	}
	if !strings.Contains(lines[2], "90% | Patching BCD") {
		t.Errorf("line 2 = %q", lines[2])
	}
	if !strings.Contains(lines[3], "Failed | ERROR: disk full") {
		t.Errorf("line 3 = %q", lines[3])
	}
}

func TestAgentRunnerUploadLogs(t *testing.T) {
	var (
		mu           sync.Mutex
		gotPath      string
		gotBody      string
		gotMediaType string
		gotLogSource string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotPath = r.URL.Path
		gotBody = string(body)
		gotMediaType = r.Header.Get("Content-Type")
		gotLogSource = r.Header.Get(contract.HeaderClientLogSource)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var out bytes.Buffer
	cl := NewConsoleLogger(ConsoleLoggerOptions{Primary: &out})
	cl.Logf("[AGENT] Booted in deploy mode")
	cl.Logf("[RESTORE] Failed: simulated error")

	runner, err := NewRunner(RunnerConfig{
		ServerURL:  srv.URL,
		DryRun:     true,
		HTTPClient: srv.Client(),
		Console:    cl,
	}, &DryRunHost{}, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	if err := runner.UploadLogs(context.Background(), "client-42"); err != nil {
		t.Fatalf("UploadLogs: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/api/clients/client-42/logs" {
		t.Errorf("upload path = %q, want /api/clients/client-42/logs", gotPath)
	}
	if !strings.HasPrefix(gotMediaType, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain*", gotMediaType)
	}
	if gotLogSource != contract.ClientLogSourcePXE {
		t.Errorf("%s = %q, want %q", contract.HeaderClientLogSource, gotLogSource, contract.ClientLogSourcePXE)
	}
	if !strings.Contains(gotBody, "[RESTORE] Failed: simulated error") {
		t.Errorf("uploaded body missing expected log line:\n%s", gotBody)
	}
}

func TestAgentRunnerUploadLogsLogsWarningOnHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"invalid state"}`)
	}))
	defer srv.Close()

	var out bytes.Buffer
	cl := NewConsoleLogger(ConsoleLoggerOptions{Primary: &out})
	cl.Logf("[AGENT] Booted in deploy mode")

	runner, err := NewRunner(RunnerConfig{
		ServerURL:  srv.URL,
		DryRun:     true,
		HTTPClient: srv.Client(),
		Console:    cl,
	}, &DryRunHost{}, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	if err := runner.UploadLogs(context.Background(), "client-42"); err == nil {
		t.Fatalf("expected error on HTTP 409, got nil")
	}
	if !strings.Contains(out.String(), "[AGENT] WARN: upload client logs HTTP 409") {
		t.Errorf("expected console warning on HTTP 409, got:\n%s", out.String())
	}
}

func TestConsoleLoggerSuppressesIdenticalProgressUntilHeartbeat(t *testing.T) {
	now := time.Date(2026, 12, 23, 8, 55, 0, 0, time.UTC)
	var out bytes.Buffer
	cl := NewConsoleLogger(ConsoleLoggerOptions{
		Primary:          &out,
		ProgressInterval: 1500 * time.Millisecond,
		Now:              func() time.Time { return now },
	})

	upd := contract.ProgressUpdate{
		State:           contract.StateDeploying,
		ProgressPercent: 58,
		CurrentStep:     "Đang capture /dev/sda1 -> TVL.wim (44.0%)...",
	}
	cl.LogProgress(upd)

	// Identical updates every 2s for 12s must be suppressed.
	for i := 0; i < 6; i++ {
		now = now.Add(2 * time.Second)
		cl.LogProgress(upd)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 line before heartbeat, got %d:\n%s", len(lines), out.String())
	}

	// Advancing past DefaultProgressHeartbeatInterval emits one liveness heartbeat.
	now = now.Add(5 * time.Second)
	cl.LogProgress(upd)
	lines = strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines after heartbeat, got %d:\n%s", len(lines), out.String())
	}
}
