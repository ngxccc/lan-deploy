package deploy

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"lan-deploy/internal/protocol"
)

type testZipEntry struct {
	name    string
	content string
	mode    os.FileMode
}

func createTestZip(t *testing.T, zipPath string, entries []testZipEntry) {
	t.Helper()
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create entry %q: %v", e.name, err)
		}
		if _, err := w.Write([]byte(e.content)); err != nil {
			t.Fatalf("write entry %q: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
}

func TestValidateSafeAssetNameAndConfig(t *testing.T) {
	validNames := []string{
		"all-drivers.zip",
		"Dell_OptiPlex (Win10)",
		"SDIO_R752.zip",
		"01-install-apps.ps1",
		"setup.cmd",
		"tweaks.bat",
	}
	for _, name := range validNames {
		if err := ValidateSafeAssetName(name); err != nil {
			t.Errorf("ValidateSafeAssetName(%q) unexpected error: %v", name, err)
		}
	}

	invalidNames := []string{
		"",
		" ",
		" leading.zip",
		"trailing.zip ",
		".hidden",
		".",
		"..",
		"../evil.zip",
		"a/b.zip",
		`a\b.zip`,
		"a..b.zip",
		"evil.zip.",
		"cmd&calc.ps1",
		"a|b.ps1",
		"a;b.ps1",
		"a$b.ps1",
		"a`b.ps1",
		`a"b.ps1`,
		"a'b.ps1",
		"a%TEMP%.ps1",
		"a!bang.ps1",
		"a:b.zip",
		"ctrl\x01name.zip",
		"CON",
		"nul.zip",
		"COM1.ps1",
		"LPT9.cmd",
		"CON .zip",
		"nul .cmd",
	}
	for _, name := range invalidNames {
		if err := ValidateSafeAssetName(name); err == nil {
			t.Errorf("ValidateSafeAssetName(%q) expected error, got nil", name)
		}
	}

	if err := ValidatePostInstallConfig(protocol.PostInstallConfig{Enabled: false}); err != nil {
		t.Fatalf("disabled config should be valid: %v", err)
	}

	if err := ValidatePostInstallConfig(protocol.PostInstallConfig{
		Enabled: true,
		Hook:    protocol.PostInstallHookRunOnce,
	}); err == nil {
		t.Errorf("enabled config with no packs/tools/scripts should fail")
	}

	if err := ValidatePostInstallConfig(protocol.PostInstallConfig{
		Enabled:       true,
		Hook:          protocol.PostInstallHookRunOnce,
		NICDriverPack: "nic-folder",
	}); err == nil {
		t.Errorf("non-zip nic_driver_pack should fail")
	}

	if err := ValidatePostInstallConfig(protocol.PostInstallConfig{
		Enabled: true,
		Hook:    "invalid_hook",
		Scripts: []string{"ok.ps1"},
	}); err == nil {
		t.Errorf("invalid hook should fail")
	}

	if err := ValidatePostInstallConfig(protocol.PostInstallConfig{
		Enabled: true,
		Scripts: []string{"evil.exe"},
	}); err == nil {
		t.Errorf("non-script extension .exe should fail")
	}

	if err := ValidatePostInstallConfig(protocol.PostInstallConfig{
		Enabled: true,
		Scripts: []string{"01.ps1", "01.PS1"},
	}); err == nil {
		t.Errorf("duplicate scripts (case-insensitive) should fail")
	}

	if err := ValidatePostInstallConfig(protocol.PostInstallConfig{
		Enabled:       true,
		Hook:          protocol.PostInstallHookSetupComplete,
		NICDriverPack: "nic-lan.zip",
		DriverPack:    "AllDrivers (Win10)",
		DriverTool:    "SDIO",
		Scripts:       []string{"01-office.ps1", "02-tweaks.cmd"},
	}); err != nil {
		t.Fatalf("valid full config failed: %v", err)
	}
}

func TestResolvePathCaseInsensitive(t *testing.T) {
	root := t.TempDir()
	hiveDir := filepath.Join(root, "WINDOWS", "system32", "CONFIG")
	if err := os.MkdirAll(hiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hiveFile := filepath.Join(hiveDir, "software")
	if err := os.WriteFile(hiveFile, []byte("regf"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, exists, err := ResolvePathCaseInsensitive(root, "Windows", "System32", "config", "SOFTWARE")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !exists {
		t.Fatalf("expected exists=true, got false (path=%s)", got)
	}
	if got != hiveFile {
		t.Fatalf("expected %q, got %q", hiveFile, got)
	}

	missing, exists, err := ResolvePathCaseInsensitive(root, "Windows", "Setup", "Scripts")
	if err != nil {
		t.Fatalf("unexpected error for partial match: %v", err)
	}
	if exists {
		t.Fatalf("expected exists=false for missing Setup/Scripts")
	}
	wantPrefix := filepath.Join(root, "WINDOWS", "Setup", "Scripts")
	if missing != wantPrefix {
		t.Fatalf("expected %q, got %q", wantPrefix, missing)
	}

	if _, _, err := ResolvePathCaseInsensitive(root, "Windows", "..", "etc"); err == nil {
		t.Errorf("expected error for traversal segment")
	}
	if _, _, err := ResolvePathCaseInsensitive(root, "Windows", "System32", "config", "SOFTWARE", "..", "evil"); err == nil {
		t.Errorf("expected error for traversal segment after regular file")
	}
}

func TestExtractZipSafely(t *testing.T) {
	t.Run("extracts valid archive and skips symlinks", func(t *testing.T) {
		tmp := t.TempDir()
		zp := filepath.Join(tmp, "ok.zip")
		createTestZip(t, zp, []testZipEntry{
			{name: "net/e1000.inf", content: "[Version]\r\n"},
			{name: "net/e1000.sys", content: "binary-bytes"},
			{name: "net/link.inf", content: "/etc/passwd", mode: os.ModeSymlink | 0o777},
		})

		dest := filepath.Join(tmp, "out")
		files, nbytes, err := ExtractZipSafely(zp, dest)
		if err != nil {
			t.Fatalf("ExtractZipSafely failed: %v", err)
		}
		if files != 2 {
			t.Fatalf("expected 2 extracted files (symlink skipped), got %d", files)
		}
		if nbytes != int64(len("[Version]\r\n")+len("binary-bytes")) {
			t.Fatalf("unexpected byte count: %d", nbytes)
		}
		if _, err := os.Lstat(filepath.Join(dest, "net", "link.inf")); !os.IsNotExist(err) {
			t.Fatalf("symlink entry should not be extracted")
		}
	})

	for _, badName := range []string{"../escape.inf", "sub/../../escape.inf", "/etc/evil.inf", `sub\..\..\evil.inf`, "C:evil.inf"} {
		t.Run("rejects zip slip "+badName, func(t *testing.T) {
			tmp := t.TempDir()
			zp := filepath.Join(tmp, "bad.zip")
			createTestZip(t, zp, []testZipEntry{
				{name: badName, content: "pwned"},
			})
			if _, _, err := ExtractZipSafely(zp, filepath.Join(tmp, "out")); err == nil {
				t.Fatalf("expected Zip-Slip error for entry %q", badName)
			}
		})
	}

	t.Run("enforces file count limit", func(t *testing.T) {
		tmp := t.TempDir()
		zp := filepath.Join(tmp, "many.zip")
		createTestZip(t, zp, []testZipEntry{
			{name: "a.inf", content: "1"},
			{name: "b.inf", content: "2"},
			{name: "c.inf", content: "3"},
		})
		if _, _, err := extractZipSafelyWithLimits(zp, filepath.Join(tmp, "out"), 2, 1024); err == nil {
			t.Fatalf("expected file count limit error")
		}
	})

	t.Run("enforces byte size limit", func(t *testing.T) {
		tmp := t.TempDir()
		zp := filepath.Join(tmp, "big.zip")
		createTestZip(t, zp, []testZipEntry{
			{name: "big.bin", content: strings.Repeat("A", 128)},
		})
		if _, _, err := extractZipSafelyWithLimits(zp, filepath.Join(tmp, "out"), 10, 64); err == nil {
			t.Fatalf("expected byte size limit error")
		}
	})
}

func TestBuildPostInstallManifestAndRenderers(t *testing.T) {
	req := PostInstallStageRequest{
		ClientID:  "client-01",
		ServerURL: "http://192.168.1.10:8080/",
		Config: protocol.PostInstallConfig{
			Enabled:         true,
			Hook:            protocol.PostInstallHookRunOnce,
			NICDriverPack:   "nic.zip",
			DriverPack:      "all-drivers.zip",
			DriverTool:      "SDIO_R752",
			Scripts:         []string{"01-apps.ps1", "02-tweaks.cmd"},
			RebootAfter:     true,
			KeepStagedFiles: false,
		},
	}
	raw, err := BuildPostInstallManifest(req)
	if err != nil {
		t.Fatalf("BuildPostInstallManifest failed: %v", err)
	}
	var m PostInstallManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if m.ServerURL != "http://192.168.1.10:8080" {
		t.Fatalf("expected trimmed server_url, got %q", m.ServerURL)
	}
	if m.NICDriversDir != PostInstallWindowsNICDriversDir {
		t.Fatalf("expected nic_drivers_dir %q, got %q", PostInstallWindowsNICDriversDir, m.NICDriversDir)
	}
	if len(m.Scripts) != 2 || m.Scripts[0] != "01-apps.ps1" {
		t.Fatalf("unexpected scripts: %+v", m.Scripts)
	}

	ps1 := RenderPostInstallPS1()
	assertCRLFOnly(t, "postinstall.ps1", ps1)
	for i := 0; i < len(ps1); i++ {
		if ps1[i] > 0x7f {
			t.Fatalf("postinstall.ps1 must be pure ASCII for PowerShell 5.1 safety (found byte 0x%x at %d)", ps1[i], i)
		}
	}
	for _, mustContain := range []string{
		"ConvertFrom-Json",
		"-UseBasicParsing",
		"[System.Text.Encoding]::UTF8.GetBytes",
		"pnputil.exe",
		"$rc -eq 0",
		"$rc -eq 259",
		"$rc -eq 3010",
		"Expand-ZipSafe",
		"Test-SafeRelPath",
		"SDIO_x64*.exe",
		"-autoinstall",
		"postinstall.log",
		"/api/postinstall/files",
		"& $cmdExe /d /c call $localScript 2>&1",
		"Unsafe script name rejected",
		"pnputil failed for offline NIC driver pack",
	} {
		if !strings.Contains(ps1, mustContain) {
			t.Errorf("postinstall.ps1 missing expected token %q", mustContain)
		}
	}
	if strings.Contains(ps1, "'postinstall.cmd'") {
		t.Errorf("postinstall.ps1 must not delete postinstall.cmd while cmd.exe is running")
	}

	cmd := RenderPostInstallCmd()
	assertCRLFOnly(t, "postinstall.cmd", cmd)
	if !strings.Contains(cmd, "exit /b %RC%") {
		t.Errorf("postinstall.cmd should exit with exit /b")
	}
}

func TestGenerateRunOnceRegFile(t *testing.T) {
	reg := GenerateRunOnceRegFile(PostInstallRunOnceValueName, PostInstallWindowsCmdPath)
	assertCRLFOnly(t, "runonce.reg", reg)
	if !strings.HasPrefix(reg, "Windows Registry Editor Version 5.00\r\n\r\n") {
		t.Fatalf("missing Registry Editor 5.00 header")
	}
	if !strings.Contains(reg, "[Microsoft\\Windows\\CurrentVersion\\RunOnce]\r\n") {
		t.Fatalf("missing RunOnce key path")
	}
	prefix := `"LanDeployPostInstall"=hex(1):`
	idx := strings.Index(reg, prefix)
	if idx < 0 {
		t.Fatalf("missing LanDeployPostInstall hex(1) entry (must not have ! prefix): %s", reg)
	}
	hexLine := strings.TrimSpace(reg[idx+len(prefix):])
	hexClean := strings.ReplaceAll(hexLine, ",", "")
	rawBytes, err := hex.DecodeString(hexClean)
	if err != nil {
		t.Fatalf("decode hex(1): %v", err)
	}
	if len(rawBytes) < 2 || rawBytes[len(rawBytes)-1] != 0 || rawBytes[len(rawBytes)-2] != 0 {
		t.Fatalf("expected UTF-16LE trailing NUL bytes")
	}
	u16 := make([]uint16, (len(rawBytes)-2)/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(rawBytes[i*2 : i*2+2])
	}
	decoded := string(utf16.Decode(u16))
	if decoded != PostInstallWindowsCmdPath {
		t.Fatalf("expected decoded command %q, got %q", PostInstallWindowsCmdPath, decoded)
	}
}

func TestInstallSetupCompleteHookIdempotentAndPreservesOrig(t *testing.T) {
	winMount := t.TempDir()
	scriptsDir := filepath.Join(winMount, "WINDOWS", "Setup", "Scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origContent := "@echo off\r\necho OEM script\r\nexit 0\r\n"
	existingPath := filepath.Join(scriptsDir, "setupcomplete.cmd")
	if err := os.WriteFile(existingPath, []byte(origContent), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := InstallSetupCompleteHook(winMount); err != nil {
		t.Fatalf("first InstallSetupCompleteHook failed: %v", err)
	}

	backupPath := filepath.Join(scriptsDir, PostInstallSetupCompleteOrigName)
	backupBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("expected backup file %s: %v", backupPath, err)
	}
	if string(backupBytes) != origContent {
		t.Fatalf("backup content mismatch: %q", string(backupBytes))
	}

	wrapperBytes, err := os.ReadFile(existingPath)
	if err != nil {
		t.Fatalf("read wrapper: %v", err)
	}
	wrapper := string(wrapperBytes)
	assertCRLFOnly(t, "SetupComplete.cmd", wrapper)
	if !strings.Contains(wrapper, PostInstallSetupCompleteMarker) {
		t.Fatalf("wrapper missing idempotency marker")
	}
	if !strings.Contains(wrapper, `cmd /c "%~dp0`+PostInstallSetupCompleteOrigName+`"`) {
		t.Fatalf("wrapper must isolate original script with cmd /c: %s", wrapper)
	}
	if !strings.Contains(wrapper, `call "`+PostInstallWindowsCmdPath+`"`) {
		t.Fatalf("wrapper missing call to postinstall.cmd")
	}

	if err := InstallSetupCompleteHook(winMount); err != nil {
		t.Fatalf("second InstallSetupCompleteHook failed: %v", err)
	}
	backupAfter, err := os.ReadFile(backupPath)
	if err != nil || !bytes.Equal(backupAfter, backupBytes) {
		t.Fatalf("second invocation altered backup file")
	}
}

func TestStagePostInstallOnWindows(t *testing.T) {
	winMount := t.TempDir()
	hiveDir := filepath.Join(winMount, "WINDOWS", "System32", "config")
	if err := os.MkdirAll(hiveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	softwareHive := filepath.Join(hiveDir, "SOFTWARE")
	if err := os.WriteFile(softwareHive, []byte("regf"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(winMount, "programdata"), 0o755); err != nil {
		t.Fatal(err)
	}

	nicZip := filepath.Join(t.TempDir(), "nic.zip")
	createTestZip(t, nicZip, []testZipEntry{
		{name: "realtek/rt640x64.inf", content: "[Version]\r\n"},
	})

	var patchedHive, patchedVal, patchedCmd string
	req := PostInstallStageRequest{
		ClientID:         "c-123",
		ServerURL:        "http://192.168.1.50:8080",
		NICDriverZipPath: nicZip,
		Config: protocol.PostInstallConfig{
			Enabled:       true,
			Hook:          protocol.PostInstallHookRunOnce,
			NICDriverPack: "nic.zip",
			DriverPack:    "gpu-and-audio.zip",
			Scripts:       []string{"01-setup.ps1"},
		},
		PatchRunOnceFn: func(hive, val, cmd string) error {
			patchedHive, patchedVal, patchedCmd = hive, val, cmd
			return nil
		},
	}

	if err := StagePostInstallOnWindows(winMount, req); err != nil {
		t.Fatalf("StagePostInstallOnWindows failed: %v", err)
	}

	if patchedHive != softwareHive || patchedVal != PostInstallRunOnceValueName || patchedCmd != PostInstallWindowsCmdPath {
		t.Fatalf("unexpected RunOnce patch args: hive=%q val=%q cmd=%q", patchedHive, patchedVal, patchedCmd)
	}

	stageDir := filepath.Join(winMount, "programdata", PostInstallDirName)
	for _, rel := range []string{"manifest.json", "postinstall.ps1", "postinstall.cmd", filepath.Join("nic-drivers", "realtek", "rt640x64.inf")} {
		if _, err := os.Stat(filepath.Join(stageDir, rel)); err != nil {
			t.Errorf("expected staged file %q: %v", rel, err)
		}
	}
}

func assertCRLFOnly(t *testing.T, label, content string) {
	t.Helper()
	if !strings.Contains(content, "\r\n") {
		t.Errorf("%s expected CRLF line endings", label)
	}
	stripped := strings.ReplaceAll(content, "\r\n", "")
	if strings.ContainsRune(stripped, '\n') {
		t.Errorf("%s contains lone LF line ending", label)
	}
}
