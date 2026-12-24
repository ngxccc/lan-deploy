package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/hostops"
)

func TestGenerateStrongSMBPassword(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 20; i++ {
		pw, err := generateStrongSMBPassword()
		if err != nil {
			t.Fatalf("generateStrongSMBPassword: %v", err)
		}
		if len(pw) != 16 {
			t.Fatalf("password length = %d, want 16", len(pw))
		}
		var hasUpper, hasLower, hasDigit, hasSpecial bool
		for j := 0; j < len(pw); j++ {
			c := pw[j]
			switch {
			case c >= 'A' && c <= 'Z':
				hasUpper = true
			case c >= 'a' && c <= 'z':
				hasLower = true
			case c >= '0' && c <= '9':
				hasDigit = true
			case strings.ContainsRune("@#_-+=", rune(c)):
				hasSpecial = true
			default:
				t.Fatalf("unexpected char %q in password %q", c, pw)
			}
		}
		if !hasUpper || !hasLower || !hasDigit || !hasSpecial {
			t.Fatalf("password %q lacks required complexity classes", pw)
		}
		seen[pw] = struct{}{}
	}
	if len(seen) < 18 {
		t.Fatalf("expected high entropy unique passwords, got %d/20 unique", len(seen))
	}
}

func TestAutoSMBProvisioner_WindowsCreateAndUpdate(t *testing.T) {
	imagesDir := t.TempDir()

	for _, userExists := range []bool{false, true} {
		var cmds []string
		var gotUser, gotPass, gotComment string
		p := &AutoSMBProvisioner{
			goos: "windows",
			randPass: func() (string, error) {
				return "Str0ng@Pass12345", nil
			},
			ensureUser: func(username, password, comment string) (bool, error) {
				gotUser, gotPass, gotComment = username, password, comment
				return !userExists, nil
			},
			runCmd: func(_ context.Context, name string, args ...string) (string, error) {
				line := name + " " + strings.Join(args, " ")
				cmds = append(cmds, line)
				return "The command completed successfully.", nil
			},
		}

		res, err := p.Provision(context.Background(), "192.168.50.1", imagesDir)
		if err != nil {
			t.Fatalf("Provision (userExists=%v) error: %v", userExists, err)
		}
		if res.ShareURL != "//192.168.50.1/images" || res.Username != defaultAutoSMBUsername || res.Password != "Str0ng@Pass12345" {
			t.Fatalf("unexpected AutoSMBResult: %+v", res)
		}
		if gotUser != defaultAutoSMBUsername || gotPass != "Str0ng@Pass12345" || gotComment != defaultAutoSMBComment {
			t.Fatalf("ensureUser received (%q, %q, %q)", gotUser, gotPass, gotComment)
		}

		joined := strings.Join(cmds, "\n")
		// Password must never appear in any spawned process command line.
		if strings.Contains(joined, "Str0ng@Pass12345") || strings.Contains(joined, "net user") {
			t.Fatalf("must use native Win32 user API without leaking password to subprocess cmdline:\n%s", joined)
		}
		// Must never depend on English-localized Windows Firewall group names.
		if strings.Contains(joined, "File and Printer Sharing") {
			t.Fatalf("must not use localized firewall group name:\n%s", joined)
		}
		if !strings.Contains(joined, "icacls "+imagesDir+" /grant lan-deploy-smb:(OI)(CI)RX") {
			t.Fatalf("expected icacls read grant, got:\n%s", joined)
		}
		if !strings.Contains(joined, "net share images="+imagesDir+" /grant:lan-deploy-smb,READ") {
			t.Fatalf("expected net share read grant, got:\n%s", joined)
		}
		if strings.Contains(joined, "LAN-Deploy SMB-In") {
			t.Fatalf("must not reference removed legacy firewall rule name, got:\n%s", joined)
		}
		if !strings.Contains(joined, "netsh advfirewall firewall add rule name="+hostops.CanonicalSMBFirewallRuleName+" dir=in action=allow protocol=TCP localport=445 profile=any") {
			t.Fatalf("expected canonical TCP 445 firewall rule, got:\n%s", joined)
		}
	}
}

func TestAutoSMBProvisioner_UnsupportedOS(t *testing.T) {
	p := &AutoSMBProvisioner{goos: "linux"}
	if _, err := p.Provision(context.Background(), "192.168.50.1", t.TempDir()); !errors.Is(err, errAutoSMBUnsupportedOS) {
		t.Fatalf("expected errAutoSMBUnsupportedOS, got %v", err)
	}
}

func TestHTTPAutoSMBShareEndpoint(t *testing.T) {
	workDir := t.TempDir()
	imagesDir := filepath.Join(workDir, "data", "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatalf("MkdirAll images: %v", err)
	}
	scanner := NewScanner(workDir)

	store := NewConfigStore(contract.DHCPModeStandalone, contract.DefaultDeployConfig(), nil)
	queue := NewQueueManager(QueueOptions{
		ConfigStore: store,
		Scanner:     scanner,
	})
	handler := NewHTTPHandler(queue, scanner, HTTPOptions{
		ServerIP: "192.168.50.1",
		HTTPPort: 8080,
	})
	defer handler.Close()

	handler.smbProvisioner = &AutoSMBProvisioner{
		goos:     "windows",
		randPass: func() (string, error) { return "Auto#Pass9876543", nil },
		ensureUser: func(_, _, _ string) (bool, error) {
			return true, nil
		},
		runCmd: func(_ context.Context, _ string, _ ...string) (string, error) {
			return "OK", nil
		},
	}

	req := newAdminTestRequest(http.MethodPost, "/api/smb/auto-share", bytes.NewReader(nil))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/smb/auto-share status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		ShareURL string `json:"share_url"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.ShareURL != "//192.168.50.1/images" || resp.Username != defaultAutoSMBUsername {
		t.Fatalf("unexpected response: %+v", resp)
	}

	saved := queue.Config()
	if saved.SMBShareURL != "//192.168.50.1/images" || saved.SMBUsername != defaultAutoSMBUsername || saved.SMBPassword != "Auto#Pass9876543" {
		t.Fatalf("expected persisted SMB config, got URL=%q User=%q PassLen=%d", saved.SMBShareURL, saved.SMBUsername, len(saved.SMBPassword))
	}
}

func TestHandleSMBAutoShareCapturesRefreshesSnapshotCache(t *testing.T) {
	workDir := t.TempDir()
	capturesDir := filepath.Join(workDir, "data", "captures")
	scanner := NewScanner(workDir)

	cfg := contract.DefaultDeployConfig()
	cfg.SMBUsername = defaultAutoSMBUsername
	cfg.SMBPassword = "Existing#Pass123"
	store := NewConfigStore(contract.DHCPModeProxy, cfg, nil)

	shared := false
	det := &SMBDetector{
		goos: "windows",
		listSharesErrFn: func() ([]LocalSMBShare, error) {
			if !shared {
				return nil, nil
			}
			return []LocalSMBShare{{Name: "captures", Path: capturesDir}}, nil
		},
	}
	queue := NewQueueManager(QueueOptions{
		ConfigStore: store,
		Scanner:     scanner,
		SMBDetector: det,
	})
	handler := NewHTTPHandler(queue, scanner, HTTPOptions{
		ServerIP: "192.168.20.121",
		HTTPPort: 8080,
	})
	defer handler.Close()

	handler.smbProvisioner = &AutoSMBProvisioner{
		goos: "windows",
		ensureUser: func(_, _, _ string) (bool, error) {
			return true, nil
		},
		runCmd: func(_ context.Context, name string, args ...string) (string, error) {
			if name == "net" && len(args) >= 2 && args[0] == "share" && strings.HasPrefix(args[1], "captures=") {
				shared = true
			}
			return "OK", nil
		},
	}

	// Warm up /api/snapshot cache before creating the captures share.
	recBefore := httptest.NewRecorder()
	handler.ServeHTTP(recBefore, newAdminTestRequest(http.MethodGet, "/api/snapshot", nil))
	if recBefore.Code != http.StatusOK {
		t.Fatalf("GET /api/snapshot before status=%d", recBefore.Code)
	}
	var snapBefore contract.ServerSnapshot
	if err := json.Unmarshal(recBefore.Body.Bytes(), &snapBefore); err != nil {
		t.Fatalf("decode snapshot before: %v", err)
	}
	if snapBefore.SMBDetection.CapturesDetectedURL != "" {
		t.Fatalf("expected empty captures_detected_url before share, got %q", snapBefore.SMBDetection.CapturesDetectedURL)
	}

	// Provision captures share while SMB credentials already exist (no UpdateConfig call).
	recShare := httptest.NewRecorder()
	handler.ServeHTTP(recShare, newAdminTestRequest(http.MethodPost, "/api/smb/auto-share-captures", nil))
	if recShare.Code != http.StatusOK {
		t.Fatalf("POST /api/smb/auto-share-captures status=%d body=%s", recShare.Code, recShare.Body.String())
	}

	// Subsequent /api/snapshot must immediately reflect the newly created captures share.
	recAfter := httptest.NewRecorder()
	handler.ServeHTTP(recAfter, newAdminTestRequest(http.MethodGet, "/api/snapshot", nil))
	if recAfter.Code != http.StatusOK {
		t.Fatalf("GET /api/snapshot after status=%d", recAfter.Code)
	}
	var snapAfter contract.ServerSnapshot
	if err := json.Unmarshal(recAfter.Body.Bytes(), &snapAfter); err != nil {
		t.Fatalf("decode snapshot after: %v", err)
	}
	if snapAfter.Rev <= snapBefore.Rev {
		t.Fatalf("expected snapshot rev to advance after auto-share-captures: before=%d after=%d", snapBefore.Rev, snapAfter.Rev)
	}
	if snapAfter.SMBDetection.CapturesDetectedURL != "//192.168.20.121/captures" {
		t.Fatalf("expected captures_detected_url //192.168.20.121/captures, got %q", snapAfter.SMBDetection.CapturesDetectedURL)
	}
}
