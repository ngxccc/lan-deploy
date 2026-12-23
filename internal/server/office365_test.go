package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestOffice365ManagerScanStatusAndInstallCmd(t *testing.T) {
	postDir := t.TempDir()
	mgr := NewOffice365Manager(postDir)

	// Empty cache -> Ready=false.
	st := mgr.Status("192.168.1.10", 8080, "")
	if st.Ready || st.HasSetupExe || st.HasOfficeData {
		t.Fatalf("expected empty cache to be not ready, got %+v", st)
	}
	if st.HTTPInstallCmdURL != "http://192.168.1.10:8080/office365/install.cmd?mode=http" {
		t.Fatalf("unexpected HTTPInstallCmdURL: %q", st.HTTPInstallCmdURL)
	}
	if st.SMBInstallCmdURL != "" {
		t.Fatalf("expected empty SMBInstallCmdURL when postinstall SMB not shared, got %q", st.SMBInstallCmdURL)
	}

	// Populate setup.exe + Office/Data/v64.cab -> Ready=true.
	officeDir := filepath.Join(postDir, "office365")
	_ = os.MkdirAll(filepath.Join(officeDir, "Office", "Data"), 0o755)
	_ = os.WriteFile(filepath.Join(officeDir, "setup.exe"), []byte("MZ-odt"), 0o755)
	_ = os.WriteFile(filepath.Join(officeDir, "Office", "Data", "v64.cab"), []byte("1234567890"), 0o644)

	st = mgr.Status("192.168.1.10", 8080, "//192.168.1.10/postinstall")
	if !st.Ready || !st.HasSetupExe || !st.HasOfficeData || st.FileCount != 2 || st.TotalBytes != 16 {
		t.Fatalf("unexpected ready status: %+v", st)
	}
	if st.SMBInstallCmdURL != "http://192.168.1.10:8080/office365/install.cmd?mode=smb" {
		t.Fatalf("unexpected SMBInstallCmdURL: %q", st.SMBInstallCmdURL)
	}

	// Render HTTP .cmd
	cfg := contract.DefaultOffice365Config()
	httpCmd, err := RenderOffice365InstallCmd("http", "http://192.168.1.10:8080", "", "", "", &cfg)
	if err != nil {
		t.Fatalf("RenderOffice365InstallCmd(http): %v", err)
	}
	for _, want := range []string{
		"LanDeploy-LAN-ICMPv4-In",
		"LanDeploy-LAN-SMB-In",
		"/api/postinstall/files?kind=office365",
		"/api/office365/config.xml",
		"setup.exe",
	} {
		if !strings.Contains(httpCmd, want) {
			t.Errorf("HTTP .cmd missing %q", want)
		}
	}

	// Render SMB .cmd
	smbCmd, err := RenderOffice365InstallCmd("smb", "http://192.168.1.10:8080", "//192.168.1.10/postinstall", "lan-deploy-smb", "Pass@123", &cfg)
	if err != nil {
		t.Fatalf("RenderOffice365InstallCmd(smb): %v", err)
	}
	for _, want := range []string{
		`\\192.168.1.10\postinstall`,
		`\\192.168.1.10\postinstall\office365`,
		`net use "%SMB_SHARE%" "Pass@123" /user:"lan-deploy-smb" /persistent:no`,
		`net use "%SMB_SHARE%" /delete /y`,
	} {
		if !strings.Contains(smbCmd, want) {
			t.Errorf("SMB .cmd missing %q", want)
		}
	}
}

func TestRenderOffice365InstallCmdAutoFallback(t *testing.T) {
	cfg := contract.DefaultOffice365Config()

	autoWithSMB, err := RenderOffice365InstallCmd("auto", "http://192.168.1.10:8080", "//192.168.1.10/postinstall", "lan-deploy-smb", "Pass@123", &cfg)
	if err != nil {
		t.Fatalf("RenderOffice365InstallCmd(auto+smb): %v", err)
	}
	for _, want := range []string{
		`\\192.168.1.10\postinstall\office365`,
		"goto FALLBACK_HTTP",
		":FALLBACK_HTTP",
		"/api/postinstall/files?kind=office365",
	} {
		if !strings.Contains(autoWithSMB, want) {
			t.Errorf("auto+SMB .cmd missing %q", want)
		}
	}

	autoHTTPOnly, err := RenderOffice365InstallCmd("", "http://192.168.1.10:8080", "", "", "", &cfg)
	if err != nil {
		t.Fatalf("RenderOffice365InstallCmd(auto without smb): %v", err)
	}
	if strings.Contains(autoHTTPOnly, "goto FALLBACK_HTTP") {
		t.Errorf("auto without SMB should go directly to HTTP without SMB block")
	}
	if !strings.Contains(autoHTTPOnly, "/api/postinstall/files?kind=office365") {
		t.Errorf("auto without SMB missing HTTP download flow")
	}
}

func TestOffice365ManagerTTLCache(t *testing.T) {
	postDir := t.TempDir()
	officeDir := filepath.Join(postDir, "office365")
	_ = os.MkdirAll(filepath.Join(officeDir, "Office", "Data"), 0o755)
	_ = os.WriteFile(filepath.Join(officeDir, "setup.exe"), []byte("MZ-odt"), 0o755)
	cabPath := filepath.Join(officeDir, "Office", "Data", "v64.cab")
	_ = os.WriteFile(cabPath, []byte("1234567890"), 0o644)

	mgr := NewOffice365Manager(postDir)
	now := mgr.currentTime()
	mgr.now = func() time.Time { return now }

	st1 := mgr.Status("192.168.1.10", 8080, "")
	if !st1.Ready || st1.TotalBytes != 16 {
		t.Fatalf("expected initial ready status TotalBytes=16, got %+v", st1)
	}

	// Modify nested file content (parent dir mtime unchanged) within 30s TTL -> must serve cached result.
	if err := os.WriteFile(cabPath, []byte("1234567890-EXTRA"), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Second)
	st2 := mgr.Status("192.168.1.10", 8080, "")
	if st2.TotalBytes != 16 {
		t.Fatalf("expected cached TotalBytes=16 within 30s TTL, got %d", st2.TotalBytes)
	}

	// Advance past 30s TTL -> must re-scan and observe new size.
	now = now.Add(20 * time.Second)
	st3 := mgr.Status("192.168.1.10", 8080, "")
	if st3.TotalBytes != 22 {
		t.Fatalf("expected refreshed TotalBytes=22 after 30s TTL, got %d", st3.TotalBytes)
	}
}
