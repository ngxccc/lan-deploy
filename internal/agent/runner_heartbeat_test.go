package agent

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestStartDeployHeartbeat_UploadsChangedClientLogsPeriodically(t *testing.T) {
	var (
		mu          sync.Mutex
		logUploads  []string
		lastSources []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case contract.RouteClientsPrefix + "/client-live-log/progress":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case contract.RouteClientsPrefix + "/client-live-log/logs":
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			logUploads = append(logUploads, string(raw))
			lastSources = append(lastSources, r.Header.Get(contract.HeaderClientLogSource))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var sink bytes.Buffer
	logger := NewConsoleLogger(ConsoleLoggerOptions{
		Primary: &sink,
	})
	defer func() { _ = logger.Close() }()

	runner, err := NewRunner(RunnerConfig{
		ServerURL:         srv.URL,
		HeartbeatInterval: 20 * time.Millisecond,
		HTTPClient:        srv.Client(),
		Console:           logger,
	}, &recordingHost{}, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	runner.log("[DEPLOY] starting restore")
	stop := runner.startDeployHeartbeat(context.Background(), "client-live-log", nil)

	waitUploads := func(wantAtLeast int) int {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(logUploads)
			mu.Unlock()
			if n >= wantAtLeast {
				return n
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		return len(logUploads)
	}

	if got := waitUploads(1); got < 1 {
		stop()
		t.Fatalf("expected initial live log upload, got %d", got)
	}

	// Let several ticks pass with no new log output; upload count should stay unchanged.
	time.Sleep(70 * time.Millisecond)
	mu.Lock()
	afterIdle := len(logUploads)
	mu.Unlock()
	if afterIdle != 1 {
		stop()
		t.Fatalf("expected deduplicated upload count=1 during idle log period, got %d", afterIdle)
	}

	// Appending a new line should trigger a second upload on the next heartbeat tick.
	runner.log("[DEPLOY] %d%% restored", 50)
	if got := waitUploads(2); got < 2 {
		stop()
		t.Fatalf("expected second upload after new log line, got %d", got)
	}
	stop()

	mu.Lock()
	defer mu.Unlock()
	if lastSources[0] != contract.ClientLogSourcePXE || lastSources[len(lastSources)-1] != contract.ClientLogSourcePXE {
		t.Fatalf("expected X-Log-Source=%q on all uploads, got %v", contract.ClientLogSourcePXE, lastSources)
	}
	if !strings.Contains(logUploads[len(logUploads)-1], "[DEPLOY] 50% restored") {
		t.Fatalf("latest upload missing new log line: %q", logUploads[len(logUploads)-1])
	}
}
