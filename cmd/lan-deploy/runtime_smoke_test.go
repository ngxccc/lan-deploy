package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func reserveLoopbackPort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// TestRuntimeServerHTTPAndSSESmoke builds and runs the real lan-deploy binary
// (`init` + `server -no-pxe -no-firewall`) and exercises the live WebUI,
// JSON APIs, and SSE event stream end-to-end.
func TestRuntimeServerHTTPAndSSESmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live binary runtime smoke test in -short mode")
	}

	tmpDir := t.TempDir()
	binName := "lan-deploy"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmpDir, binName)
	runtimeDir := filepath.Join(tmpDir, "runtime")

	buildCtx, buildCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer buildCancel()
	buildCmd := exec.CommandContext(buildCtx, "go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/lan-deploy failed: %v\n%s", err, string(out))
	}

	initCtx, initCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer initCancel()
	initCmd := exec.CommandContext(initCtx, binPath, "init", "-dir", runtimeDir)
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("lan-deploy init failed: %v\n%s", err, string(out))
	}

	port := reserveLoopbackPort(t)
	srvCtx, srvCancel := context.WithCancel(context.Background())
	defer srvCancel()

	srvCmd := exec.CommandContext(
		srvCtx,
		binPath,
		"server",
		"-no-pxe",
		"-no-firewall",
		"-no-browser",
		"-http-port", fmt.Sprintf("%d", port),
		"-dir", runtimeDir,
	)
	var srvLogs strings.Builder
	srvCmd.Stdout = &srvLogs
	srvCmd.Stderr = &srvLogs
	if err := srvCmd.Start(); err != nil {
		t.Fatalf("start lan-deploy server: %v", err)
	}
	t.Cleanup(func() {
		srvCancel()
		_ = srvCmd.Wait()
	})

	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 3 * time.Second}

	// 1. Wait for live server to answer /api/auth/status
	var authStatus map[string]any
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+contract.APIPathAuthStatus, nil)
		resp, err := client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && json.Unmarshal(body, &authStatus) == nil {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if authStatus == nil {
		t.Fatalf("server did not become ready on %s within 15s\nlogs:\n%s", baseURL, srvLogs.String())
	}

	// 2. Verify embedded WebUI HTML is served at /
	reqRoot, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+"/", nil)
	respRoot, err := client.Do(reqRoot)
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	rootBody, _ := io.ReadAll(respRoot.Body)
	_ = respRoot.Body.Close()
	if respRoot.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", respRoot.StatusCode)
	}
	if !strings.Contains(strings.ToLower(string(rootBody)), "<!doctype html") {
		t.Fatalf("GET / did not return embedded HTML document (len=%d)", len(rootBody))
	}

	// 3. Verify /api/snapshot returns valid JSON snapshot
	reqSnap, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, baseURL+contract.RouteSnapshot, nil)
	respSnap, err := client.Do(reqSnap)
	if err != nil {
		t.Fatalf("GET %s: %v", contract.RouteSnapshot, err)
	}
	snapBody, _ := io.ReadAll(respSnap.Body)
	_ = respSnap.Body.Close()
	if respSnap.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body=%s)", contract.RouteSnapshot, respSnap.StatusCode, string(snapBody))
	}
	var snap contract.ServerSnapshot
	if err := json.Unmarshal(snapBody, &snap); err != nil {
		t.Fatalf("decode snapshot JSON: %v", err)
	}

	// 4. Verify live SSE stream on /api/events opens with text/event-stream and emits an event
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer sseCancel()
	reqSSE, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, baseURL+contract.APIPathEvents, nil)
	sseClient := &http.Client{}
	respSSE, err := sseClient.Do(reqSSE)
	if err != nil {
		t.Fatalf("GET %s: %v", contract.APIPathEvents, err)
	}
	defer func() { _ = respSSE.Body.Close() }()
	if respSSE.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", contract.APIPathEvents, respSSE.StatusCode)
	}
	if ct := respSSE.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("GET %s Content-Type = %q, want text/event-stream", contract.APIPathEvents, ct)
	}
	scanner := bufio.NewScanner(respSSE.Body)
	gotEventLine := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "data:") || strings.HasPrefix(line, ":") {
			gotEventLine = true
			break
		}
	}
	if !gotEventLine {
		t.Fatalf("SSE stream %s closed without emitting any event line (err=%v)", contract.APIPathEvents, scanner.Err())
	}
	sseCancel()

	// 5. Verify runtime directory persisted expected layout
	if _, err := os.Stat(runtimeDir); err != nil {
		t.Fatalf("runtime dir missing: %v", err)
	}
}
