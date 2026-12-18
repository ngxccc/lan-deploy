package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

func isRunningAsRoot() bool {
	return os.Geteuid() == 0
}

func TestE2EConfigStorePermissionsCorruptionAndProxyDHCP(t *testing.T) {
	t.Run("atomic 0600 permissions and SMB secret preservation/clear", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		store, warnings, err := OpenConfigStore(cfgPath, protocol.DHCPModeStandalone)
		if err != nil {
			t.Fatalf("OpenConfigStore: %v", err)
		}
		if len(warnings) != 0 {
			t.Fatalf("unexpected warnings on fresh config dir: %v", warnings)
		}

		// Persist an SMB password and confirm file mode is strictly 0600 on disk.
		next := store.Get()
		next.SMBShareURL = `\\192.168.10.2\images\`
		next.SMBUsername = "labadmin"
		next.SMBPassword = "SuperSecret!123"
		if _, _, err := store.Update(next, nil); err != nil {
			t.Fatalf("Update with SMB secret: %v", err)
		}
		info, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatalf("stat config.json: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("config.json perm = %#o, want 0600", perm)
		}

		// Masked snapshot must never leak plaintext password.
		masked := store.Masked()
		if masked.SMBPassword != "" {
			t.Fatalf("Masked() leaked SMBPassword: %q", masked.SMBPassword)
		}
		if !masked.HasSMBPassword {
			t.Fatal("Masked() expected HasSMBPassword=true")
		}

		// Updating without SMBPassword preserves stored password.
		keep := store.Masked()
		keep.CSizeGB = 120
		if _, committed, err := store.Update(keep, nil); err != nil {
			t.Fatalf("Update preserving secret: %v", err)
		} else if committed.SMBPassword != "SuperSecret!123" {
			t.Fatalf("expected stored SMBPassword to be preserved, got %q", committed.SMBPassword)
		}

		// Explicit ClearSMBPassword clears secret on disk and in memory.
		clr := store.Masked()
		clr.ClearSMBPassword = true
		if _, committed, err := store.Update(clr, nil); err != nil {
			t.Fatalf("Update clearing secret: %v", err)
		} else if committed.SMBPassword != "" || committed.HasSMBPassword {
			t.Fatalf("expected SMBPassword cleared, got password=%q has=%v", committed.SMBPassword, committed.HasSMBPassword)
		}
	})

	t.Run("unwritable config directory fails closed without mutating state", func(t *testing.T) {
		if isRunningAsRoot() {
			t.Skip("DAC directory permission enforcement is bypassed as root")
		}
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		store, _, err := OpenConfigStore(cfgPath, protocol.DHCPModeStandalone)
		if err != nil {
			t.Fatalf("OpenConfigStore: %v", err)
		}
		initCfg := store.Get()
		initCfg.CSizeGB = 90
		if _, _, err := store.Update(initCfg, nil); err != nil {
			t.Fatalf("seed Update: %v", err)
		}
		origBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read seed config.json: %v", err)
		}

		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatalf("chmod 0555 dir: %v", err)
		}
		defer os.Chmod(dir, 0o755)

		bad := store.Get()
		bad.CSizeGB = 250
		if _, _, err := store.Update(bad, nil); err == nil {
			t.Fatal("expected Update on unwritable config dir to fail")
		}
		if got := store.Get().CSizeGB; got != 90 {
			t.Fatalf("in-memory CSizeGB mutated on failed write: got %d, want 90", got)
		}
		afterBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read config.json after failed write: %v", err)
		}
		if !bytes.Equal(origBytes, afterBytes) {
			t.Fatal("config.json bytes changed after failed write")
		}
	})

	t.Run("corrupt config.json stays intact on disk", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		corrupt := []byte(`{"image_name": "broken",`)
		if err := os.WriteFile(cfgPath, corrupt, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := OpenConfigStore(cfgPath, protocol.DHCPModeStandalone)
		if err == nil {
			t.Fatal("expected OpenConfigStore to reject corrupt config.json")
		}
		after, readErr := os.ReadFile(cfgPath)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !bytes.Equal(corrupt, after) {
			t.Fatalf("corrupt config.json was altered: got %q", string(after))
		}
	})

	t.Run("ProxyDHCP strictly locks AutoApprove off via disk load and HTTP API", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.json")
		raw := `{"image_name":"win11.wim","engine":"wimlib","layout_mode":"split_cd","c_size_gb":100,"auto_approve":true}`
		if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		store, warnings, err := OpenConfigStore(cfgPath, protocol.DHCPModeProxy)
		if err != nil {
			t.Fatalf("OpenConfigStore ProxyDHCP: %v", err)
		}
		if store.Get().AutoApprove {
			t.Fatal("ProxyDHCP must force AutoApprove=false when loading config.json")
		}
		if len(warnings) == 0 {
			t.Fatal("expected warning when ProxyDHCP overrides auto_approve=true")
		}

		scanner := NewScanner(dir)
		q := NewQueueManager(QueueOptions{ConfigStore: store, Scanner: scanner})
		h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
		defer h.Close()
		ts := httptest.NewServer(h)
		defer ts.Close()

		resp, err := http.Post(ts.URL+"/api/config", "application/json", strings.NewReader(
			`{"image_name":"win11.wim","engine":"wimlib","layout_mode":"split_cd","c_size_gb":100,"auto_approve":true}`,
		))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if store.Get().AutoApprove {
			t.Fatal("ProxyDHCP must not enable AutoApprove via POST /api/config")
		}
	})
}

func TestE2ESafeFileTraversalSymlinkAndPermission(t *testing.T) {
	root := t.TempDir()
	imagesDir := filepath.Join(root, "images")
	outsideDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(imagesDir, "nested-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"secret":"top-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	secretOutside := filepath.Join(outsideDir, "outside.wim")
	if err := os.WriteFile(secretOutside, []byte("OUTSIDE_SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretOutside, filepath.Join(imagesDir, "escape.wim")); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(imagesDir, "locked.wim")
	if err := os.WriteFile(unreadable, []byte("LOCKED"), 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(unreadable, 0o644)

	valid := filepath.Join(imagesDir, "ok.wim")
	if err := os.WriteFile(valid, []byte("VALID_WIM_BYTES"), 0o644); err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(root)
	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(protocol.DHCPModeStandalone, protocol.DefaultDeployConfig(), nil),
		Scanner:     scanner,
	})
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	// Sanity: valid file succeeds.
	resp, err := http.Get(ts.URL + "/images/ok.wim")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "VALID_WIM_BYTES" {
		t.Fatalf("GET /images/ok.wim = %d %q, want 200 VALID_WIM_BYTES", resp.StatusCode, string(body))
	}

	blocked := []struct {
		name string
		path string
	}{
		{"dotdot traversal", "/images/../config.json"},
		{"encoded traversal", "/images/%2e%2e/config.json"},
		{"backslash traversal", `/images/..\config.json`},
		{"symlink escape", "/images/escape.wim"},
		{"directory target", "/images/nested-dir"},
		{"plugins traversal", "/plugins/../config.json"},
		{"postinstall traversal", "/postinstall/../config.json"},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			r, err := http.Get(ts.URL + tc.path)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.path, err)
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if r.StatusCode == http.StatusOK {
				t.Fatalf("GET %s unexpectedly returned 200 OK (body=%q)", tc.path, string(b))
			}
			if strings.Contains(string(b), "top-secret") || strings.Contains(string(b), "OUTSIDE_SECRET") {
				t.Fatalf("GET %s leaked protected content: %q", tc.path, string(b))
			}
		})
	}

	t.Run("unreadable file chmod 0000 fails closed", func(t *testing.T) {
		if isRunningAsRoot() {
			t.Skip("DAC file read permission is bypassed as root")
		}
		r, err := http.Get(ts.URL + "/images/locked.wim")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode == http.StatusOK {
			t.Fatalf("GET unreadable file returned 200 OK (body=%q)", string(b))
		}
	})
}

func TestE2EQueueFailureRetentionSlotReleaseAndUTF8Logs(t *testing.T) {
	root := t.TempDir()
	imagesDir := filepath.Join(root, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "lab.wim"), []byte("wim"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := protocol.DefaultDeployConfig()
	cfg.ImageName = "lab.wim"
	cfg.MaxConcurrency = 1
	store := NewConfigStore(protocol.DHCPModeProxy, cfg, nil)
	scanner := NewScanner(root)
	q := NewQueueManager(QueueOptions{
		ConfigStore: store,
		Scanner:     scanner,
		LogStore:    NewPostInstallLogStore(64 * 1024),
	})
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	defer h.Close()
	ts := httptest.NewServer(h)
	defer ts.Close()

	reg1 := q.RegisterClient(protocol.ClientRegistration{
		MAC: "02:aa:bb:cc:dd:01", IP: "10.0.0.1", Firmware: protocol.FirmwareUEFI,
		Disks: []protocol.DiskInfo{{Path: "/dev/sda", SizeBytes: 256e9}},
	})
	reg2 := q.RegisterClient(protocol.ClientRegistration{
		MAC: "02:aa:bb:cc:dd:02", IP: "10.0.0.2", Firmware: protocol.FirmwareUEFI,
		Disks: []protocol.DiskInfo{{Path: "/dev/sda", SizeBytes: 256e9}},
	})

	if err := q.ApproveClient(reg1.ID, protocol.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: "PC-01"}); err != nil {
		t.Fatal(err)
	}
	if err := q.ApproveClient(reg2.ID, protocol.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: "PC-02"}); err != nil {
		t.Fatal(err)
	}

	// Simulate PC-01 failing during imaging.
	if err := q.UpdateProgress(protocol.ProgressUpdate{
		ClientID: reg1.ID, State: protocol.StateFailed, ErrorMessage: "SMB permission denied",
	}); err != nil {
		t.Fatal(err)
	}

	// Polling must retain StateFailed until operator re-approves.
	if got, _ := q.PollClient(reg1.ID, ts.URL); got.State != protocol.StateFailed || got.Task != nil {
		t.Fatalf("PollClient on failed client returned state=%q task=%+v, want failed with nil task", got.State, got.Task)
	}
	if st, ok := q.GetClient(reg1.ID); !ok || st.State != protocol.StateFailed {
		t.Fatalf("failed client did not stay in StateFailed: %+v", st)
	}

	// Transition PC-02 to StatePostInstall -> imaging slot freed immediately.
	if err := q.UpdateProgress(protocol.ProgressUpdate{
		ClientID: reg2.ID, State: protocol.StatePostInstall, ProgressPercent: 99,
	}); err != nil {
		t.Fatal(err)
	}
	// Re-approve PC-01; because PC-02 released the slot, PC-01 gets scheduled right away.
	if err := q.ApproveClient(reg1.ID, protocol.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: "PC-01"}); err != nil {
		t.Fatal(err)
	}
	if resp, err := q.PollClient(reg1.ID, ts.URL); err != nil || resp.Task == nil {
		t.Fatalf("expected PC-01 to receive deploy task after slot release, got resp=%+v err=%v", resp, err)
	}

	// Upload >64 KiB UTF-8 log with UTF-8 BOM and verify truncation stays valid UTF-8.
	huge := append([]byte{0xEF, 0xBB, 0xBF}, []byte(strings.Repeat("LỖI-THẬT-", 9000))...)
	postReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/clients/"+reg2.ID+"/logs", bytes.NewReader(huge))
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK && postResp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST logs status = %d", postResp.StatusCode)
	}

	getResp, err := http.Get(ts.URL + "/api/clients/" + reg2.ID + "/logs")
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET logs status = %d", getResp.StatusCode)
	}
	var logPayload protocol.ClientLogResponse
	if err := json.NewDecoder(getResp.Body).Decode(&logPayload); err != nil {
		t.Fatalf("decode logs: %v", err)
	}
	if !logPayload.Truncated {
		t.Fatal("expected >64 KiB log to be marked truncated")
	}
	if len(logPayload.Log) > 64*1024 {
		t.Fatalf("stored log exceeded 64 KiB: %d bytes", len(logPayload.Log))
	}
	if !utf8.ValidString(logPayload.Log) {
		t.Fatal("truncated log broke UTF-8 rune boundary")
	}
}

func TestE2EMulticastLaunchFailureRollsBackCleanly(t *testing.T) {
	root := t.TempDir()
	imagesDir := filepath.Join(root, "images")
	binDir := filepath.Join(root, "plugins", "multicast")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, "room.wim"), []byte("wim"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Provide a fake udp-sender binary so FindUDPSender succeeds, while runner returns an immediate failure.
	fakeSender := filepath.Join(binDir, "udp-sender")
	if err := os.WriteFile(fakeSender, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(root)
	called := make(chan struct{}, 2)
	failAdapter := NewMulticastProcessAdapter(scanner, func(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
		called <- struct{}{}
		return errors.New("permission denied binding multicast socket")
	}, nil)

	cfg := protocol.DefaultDeployConfig()
	cfg.ImageName = "room.wim"
	cfg.MulticastEnabled = true
	cfg.MulticastPortBase = 9000
	cfg.MulticastMinClients = 1
	cfg.MulticastWaitSec = 10

	q := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(protocol.DHCPModeProxy, cfg, nil),
		Scanner:     scanner,
		Multicast:   failAdapter,
	})
	c := q.RegisterClient(protocol.ClientRegistration{
		MAC: "02:11:22:33:44:55", IP: "10.0.0.10", Firmware: protocol.FirmwareLegacy,
		Disks: []protocol.DiskInfo{{Path: "/dev/sda", SizeBytes: 256e9}},
	})
	if err := q.ApproveClient(c.ID, protocol.ApproveClientRequest{TargetDisk: "/dev/sda", Hostname: "MCAST-01"}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("expected ApproveClient with MulticastMinClients=1 to launch udp-sender")
	}

	// Wait for the async runner failure to roll back activeWave and surface the error.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !q.Snapshot("127.0.0.1", "lo", 8080, false).Multicast.Active {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	snap := q.Snapshot("127.0.0.1", "lo", 8080, false).Multicast
	if snap.Active {
		t.Fatal("expected failed udp-sender wave to roll back Active=false")
	}
	if !strings.Contains(snap.LastError, "permission denied") {
		t.Fatalf("expected Multicast.LastError to record failure reason, got %q", snap.LastError)
	}
}
