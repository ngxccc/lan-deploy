package postinstall

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestOnlineInstallersPrefetchOverlapsDownloadsAndSerializesInstalls(t *testing.T) {
	var curDL, maxDL int32
	var curInst, maxInst int32
	var mu sync.Mutex
	var installOrder []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&curDL, 1)
		for {
			prev := atomic.LoadInt32(&maxDL)
			if n <= prev || atomic.CompareAndSwapInt32(&maxDL, prev, n) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "binary-%s", r.URL.Path)
		atomic.AddInt32(&curDL, -1)
	}))
	defer srv.Close()

	baseDir := t.TempDir()
	r := &runnerState{
		baseDir: baseDir,
		logFile: filepath.Join(baseDir, "postinstall.log"),
		deps: RunnerDeps{
			SystemRoot:     `C:\Windows`,
			DownloadClient: srv.Client(),
			Now:            time.Now,
			RunCommand: func(ctx context.Context, workDir, name string, args ...string) CommandResult {
				n := atomic.AddInt32(&curInst, 1)
				for {
					prev := atomic.LoadInt32(&maxInst)
					if n <= prev || atomic.CompareAndSwapInt32(&maxInst, prev, n) {
						break
					}
				}
				time.Sleep(30 * time.Millisecond)
				mu.Lock()
				installOrder = append(installOrder, filepath.Base(name))
				mu.Unlock()
				atomic.AddInt32(&curInst, -1)
				return CommandResult{ExitCode: 0}
			},
		},
	}

	manifest := contract.PostInstallManifest{
		OnlineInstallers: []contract.OnlineInstaller{
			{Name: "app0.exe", URL: srv.URL + "/app0.exe"},
			{Name: "app1.exe", URL: srv.URL + "/app1.exe"},
			{Name: "app2.exe", URL: srv.URL + "/app2.exe"},
			{Name: "app3.exe", URL: srv.URL + "/app3.exe"},
		},
	}

	r.runOnlineInstallers(context.Background(), manifest, false)

	if len(r.errs) != 0 {
		t.Fatalf("unexpected errors: %v", r.errs)
	}
	if got := atomic.LoadInt32(&maxInst); got != 1 {
		t.Fatalf("expected strictly serial installer execution (maxInst=1), got %d", got)
	}
	if got := atomic.LoadInt32(&maxDL); got != 2 {
		t.Fatalf("expected bounded 2-worker download prefetch (maxDL=2), got %d", got)
	}
	wantOrder := []string{"app0.exe", "app1.exe", "app2.exe", "app3.exe"}
	if len(installOrder) != len(wantOrder) {
		t.Fatalf("expected %d installs, got %v", len(wantOrder), installOrder)
	}
	for i := range wantOrder {
		if installOrder[i] != wantOrder[i] {
			t.Fatalf("install order mismatch at %d: got %v, want %v", i, installOrder, wantOrder)
		}
	}
}
