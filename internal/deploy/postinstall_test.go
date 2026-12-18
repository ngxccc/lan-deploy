package deploy

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"lan-deploy/internal/contract"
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

func writeValidTestPEFile(t *testing.T, path string, payload []byte) string {
	t.Helper()
	pe := make([]byte, 0x44+len(payload))
	pe[0] = 'M'
	pe[1] = 'Z'
	binary.LittleEndian.PutUint32(pe[0x3C:0x40], 0x40)
	copy(pe[0x40:0x44], []byte{'P', 'E', 0, 0})
	copy(pe[0x44:], payload)
	if err := os.WriteFile(path, pe, 0o644); err != nil {
		t.Fatalf("write test PE %q: %v", path, err)
	}
	sum := sha256.Sum256(pe)
	return hex.EncodeToString(sum[:])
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
	}); err != nil {
		t.Errorf("enabled config with no packs/tools/scripts should be allowed (auto-disabled on normalize): %v", err)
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

func TestBuildPostInstallManifestSchemaV2(t *testing.T) {
	req := PostInstallStageRequest{
		ClientID:     "client-01",
		ServerURL:    "http://192.168.1.10:8080/",
		RunnerSHA256: "ABCDEF0123456789",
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
	m, err := contract.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.SchemaVersion != contract.ManifestSchemaVersion {
		t.Fatalf("schema_version=%d, want %d", m.SchemaVersion, contract.ManifestSchemaVersion)
	}
	if m.RunnerSHA256 != "abcdef0123456789" {
		t.Fatalf("runner_sha256=%q, want lowercase", m.RunnerSHA256)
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
}

func TestGenerateRunOnceRegFileDirectNativeCommand(t *testing.T) {
	wantCmd := PostInstallWindowsDirectCommand()
	reg := GenerateRunOnceRegFile(PostInstallRunOnceValueName, wantCmd)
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
	if decoded != wantCmd {
		t.Fatalf("expected decoded command %q, got %q", wantCmd, decoded)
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
	if !strings.Contains(wrapper, PostInstallWindowsDirectCommand()) {
		t.Fatalf("wrapper missing direct native runner invocation %q:\n%s", PostInstallWindowsDirectCommand(), wrapper)
	}

	if err := InstallSetupCompleteHook(winMount); err != nil {
		t.Fatalf("second InstallSetupCompleteHook failed: %v", err)
	}
	backupAfter, err := os.ReadFile(backupPath)
	if err != nil || !bytes.Equal(backupAfter, backupBytes) {
		t.Fatalf("second invocation altered backup file")
	}
}

func TestStagePostInstallOnWindowsNativeRunner(t *testing.T) {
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
	runnerExe := filepath.Join(t.TempDir(), "lan-deploy.exe")
	runnerSHA := writeValidTestPEFile(t, runnerExe, []byte("native-win-runner"))

	var patchedHive, regPayload string
	runner := &stubCommandRunner{
		runFunc: func(_ context.Context, spec CommandSpec) ([]byte, error) {
			if spec.Name != "hivexregedit" || len(spec.Args) != 3 || spec.Args[0] != "--merge" {
				return nil, fmt.Errorf("unexpected command: %s", spec.String())
			}
			patchedHive = spec.Args[1]
			raw, err := os.ReadFile(spec.Args[2])
			if err != nil {
				return nil, err
			}
			regPayload = string(raw)
			return nil, nil
		},
	}
	req := PostInstallStageRequest{
		ClientID:         "c-123",
		ServerURL:        "http://192.168.1.50:8080",
		NICDriverZipPath: nicZip,
		RunnerBinaryPath: runnerExe,
		RunnerSHA256:     runnerSHA,
		Config: protocol.PostInstallConfig{
			Enabled:       true,
			Hook:          protocol.PostInstallHookRunOnce,
			NICDriverPack: "nic.zip",
			DriverPack:    "gpu-and-audio.zip",
			Scripts:       []string{"01-setup.ps1"},
		},
	}

	if err := StagePostInstallOnWindows(context.Background(), runner, winMount, req); err != nil {
		t.Fatalf("StagePostInstallOnWindows failed: %v", err)
	}

	wantReg := GenerateRunOnceRegFile(PostInstallRunOnceValueName, PostInstallWindowsDirectCommand())
	if patchedHive != softwareHive || regPayload != wantReg {
		t.Fatalf("unexpected RunOnce merge: hive=%q wantHive=%q regMatch=%v", patchedHive, softwareHive, regPayload == wantReg)
	}

	stageDir := filepath.Join(winMount, "programdata", PostInstallDirName)
	for _, rel := range []string{"manifest.json", PostInstallWindowsExeName, filepath.Join("nic-drivers", "realtek", "rt640x64.inf")} {
		if _, err := os.Stat(filepath.Join(stageDir, rel)); err != nil {
			t.Errorf("expected staged file %q: %v", rel, err)
		}
	}
	// Verify legacy PS1/CMD wrapper files are NOT staged.
	for _, legacy := range []string{"postinstall.ps1", "postinstall.cmd"} {
		if _, err := os.Stat(filepath.Join(stageDir, legacy)); !os.IsNotExist(err) {
			t.Errorf("legacy file %q must not be staged", legacy)
		}
	}
	rawManifest, err := os.ReadFile(filepath.Join(stageDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m PostInstallManifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.SchemaVersion != contract.ManifestSchemaVersion || m.RunnerSHA256 != runnerSHA {
		t.Fatalf("manifest mismatch: %+v", m)
	}

	// Rejects missing or non-PE runner binary.
	badExe := filepath.Join(t.TempDir(), "bad.exe")
	if err := os.WriteFile(badExe, []byte("not-a-pe-executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	badReq := req
	badReq.RunnerBinaryPath = badExe
	badReq.RunnerSHA256 = ""
	if err := StagePostInstallOnWindows(context.Background(), runner, winMount, badReq); err == nil {
		t.Fatalf("expected non-PE runner binary to be rejected")
	}

	// Rejects SHA-256 mismatch.
	mismatchReq := req
	mismatchReq.RunnerSHA256 = strings.Repeat("0", 64)
	if err := StagePostInstallOnWindows(context.Background(), runner, winMount, mismatchReq); err == nil {
		t.Fatalf("expected SHA-256 mismatch to be rejected")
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

func TestDriverModelRulesValidationAndResolution(t *testing.T) {
	t.Run("validates rules including enabled with rules-only", func(t *testing.T) {
		cfg := protocol.PostInstallConfig{
			Enabled: true,
			DriverModelRules: []protocol.ModelDriverRule{
				{ModelPattern: "HP Compaq 6000 Pro", DriverPack: "hp-6000.zip"},
				{ModelPattern: "OptiPlex 7010", DriverPack: "dell-7010"},
			},
		}
		if err := ValidatePostInstallConfig(cfg); err != nil {
			t.Fatalf("expected rules-only enabled config to be valid, got: %v", err)
		}
	})

	t.Run("rejects invalid patterns, unsafe packs, duplicates, and overflow", func(t *testing.T) {
		badCases := []protocol.PostInstallConfig{
			{DriverModelRules: []protocol.ModelDriverRule{{ModelPattern: "", DriverPack: "hp.zip"}}},
			{DriverModelRules: []protocol.ModelDriverRule{{ModelPattern: " Dell ", DriverPack: "dell.zip"}}},
			{DriverModelRules: []protocol.ModelDriverRule{{ModelPattern: "Dell\nBad", DriverPack: "dell.zip"}}},
			{DriverModelRules: []protocol.ModelDriverRule{{ModelPattern: strings.Repeat("A", maxModelPatternLen+1), DriverPack: "dell.zip"}}},
			{DriverModelRules: []protocol.ModelDriverRule{{ModelPattern: "Dell", DriverPack: "../evil.zip"}}},
			{DriverModelRules: []protocol.ModelDriverRule{
				{ModelPattern: "OptiPlex 7010", DriverPack: "a.zip"},
				{ModelPattern: "optiplex 7010", DriverPack: "b.zip"},
			}},
		}
		for i, tc := range badCases {
			if err := ValidatePostInstallConfig(tc); err == nil {
				t.Errorf("case %d: expected validation error", i)
			}
		}
		tooMany := make([]protocol.ModelDriverRule, maxDriverModelRules+1)
		for i := range tooMany {
			tooMany[i] = protocol.ModelDriverRule{
				ModelPattern: "Model-" + string(rune('A'+(i%26))) + string(rune('0'+(i/26))),
				DriverPack:   "pack.zip",
			}
		}
		if err := ValidatePostInstallConfig(protocol.PostInstallConfig{DriverModelRules: tooMany}); err == nil {
			t.Errorf("expected error when exceeding maxDriverModelRules")
		}
	})

	t.Run("resolves exact CI, longest substring CI, deterministic tie-break, and fallback", func(t *testing.T) {
		cfg := protocol.PostInstallConfig{
			DriverPack: "universal.zip",
			DriverModelRules: []protocol.ModelDriverRule{
				{ModelPattern: "OptiPlex", DriverPack: "dell-generic.zip"},
				{ModelPattern: "7050 SFF", DriverPack: "dell-sff.zip"},
				{ModelPattern: "OptiPlex 7050 SFF", DriverPack: "dell-7050-sff.zip"},
				{ModelPattern: "HP Compaq 6000 Pro", DriverPack: "hp-6000.zip"},
				{ModelPattern: "HP Compaq 6000", DriverPack: "hp-base.zip"},
			},
		}
		if got := ResolveDriverPackForModel("  optiplex 7050 sff  ", cfg); got != "dell-7050-sff.zip" {
			t.Errorf("exact CI match: got %q", got)
		}
		if got := ResolveDriverPackForModel("HP Compaq 6000 Pro AiO", cfg); got != "hp-6000.zip" {
			t.Errorf("longest substring match: got %q", got)
		}
		// Tie-break: "OptiPlex" (len 8) vs "7050 SFF" (len 8) on "OptiPlex 7050 SFF Tower" -> first rule wins
		tieCfg := protocol.PostInstallConfig{
			DriverPack: "universal.zip",
			DriverModelRules: []protocol.ModelDriverRule{
				{ModelPattern: "OptiPlex", DriverPack: "first-wins.zip"},
				{ModelPattern: "7050 SFF", DriverPack: "second-loses.zip"},
			},
		}
		if got := ResolveDriverPackForModel("OptiPlex 7050 SFF Tower", tieCfg); got != "first-wins.zip" {
			t.Errorf("tie-break first-rule-wins: got %q", got)
		}
		if got := ResolveDriverPackForModel("Lenovo ThinkCentre M720", cfg); got != "universal.zip" {
			t.Errorf("fallback to default: got %q", got)
		}
		if got := ResolveDriverPackForModel("   ", cfg); got != "universal.zip" {
			t.Errorf("empty model fallback: got %q", got)
		}
	})
}

func TestHivexRealMerge(t *testing.T) {
	tmpl := strings.TrimSpace(os.Getenv("LAN_DEPLOY_HIVEX_TEMPLATE"))
	if tmpl == "" {
		if os.Getenv("CI") == "true" {
			t.Skip("LAN_DEPLOY_HIVEX_TEMPLATE not set in this job")
		}
		t.Skip("LAN_DEPLOY_HIVEX_TEMPLATE not set")
	}
	for _, bin := range []string{"hivexsh", "hivexregedit", "hivexget"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("required tool %s missing in PATH: %v", bin, err)
		}
	}
	if !filepath.IsAbs(tmpl) {
		if _, err := os.Stat(tmpl); os.IsNotExist(err) {
			alt := filepath.Join("..", "..", tmpl)
			if _, err2 := os.Stat(alt); err2 == nil {
				tmpl = alt
			}
		}
	}
	origBytes, err := os.ReadFile(tmpl)
	if err != nil {
		t.Fatalf("read REGF template %q: %v", tmpl, err)
	}

	// Copy template into temp dir so we never mutate bootassets in place.
	hivePath := filepath.Join(t.TempDir(), "test.hive")
	if err := os.WriteFile(hivePath, origBytes, 0o644); err != nil {
		t.Fatalf("write temp hive: %v", err)
	}

	// Pre-create parent key chains matching real Windows SYSTEM & SOFTWARE hives
	// because Win::Hivex::Regedit::_merge_node only creates one missing leaf level.
	prepScript := strings.Join([]string{
		"add ControlSet001",
		"cd ControlSet001",
		"add Control",
		"cd Control",
		"add ComputerName",
		`cd \`,
		"cd ControlSet001",
		"add Services",
		"cd Services",
		"add Tcpip",
		`cd \`,
		"add Microsoft",
		"cd Microsoft",
		"add Windows",
		"cd Windows",
		"add CurrentVersion",
		"commit",
		"",
	}, "\n")
	prepCmd := exec.Command("hivexsh", "-w", hivePath)
	prepCmd.Stdin = strings.NewReader(prepScript)
	if out, err := prepCmd.CombinedOutput(); err != nil {
		t.Fatalf("hivexsh prep failed: %v (%s)", err, string(out))
	}

	wantRunOnceCmd := PostInstallWindowsDirectCommand()
	// Run both PatchOfflineHostname and PatchOfflineRunOnce twice to verify idempotency.
	for attempt := 1; attempt <= 2; attempt++ {
		if err := PatchOfflineHostname(context.Background(), nil, hivePath, "LAB-PC-09"); err != nil {
			t.Fatalf("PatchOfflineHostname attempt %d failed: %v", attempt, err)
		}
		if err := PatchOfflineRunOnce(context.Background(), nil, hivePath, PostInstallRunOnceValueName, wantRunOnceCmd); err != nil {
			t.Fatalf("PatchOfflineRunOnce attempt %d failed: %v", attempt, err)
		}
	}

	checks := []struct {
		keyPath string
		valName string
		want    string
	}{
		{`ControlSet001\Control\ComputerName\ComputerName`, "ComputerName", "LAB-PC-09"},
		{`ControlSet001\Control\ComputerName\ActiveComputerName`, "ComputerName", "LAB-PC-09"},
		{`ControlSet001\Services\Tcpip\Parameters`, "Hostname", "LAB-PC-09"},
		{`ControlSet001\Services\Tcpip\Parameters`, "NV Hostname", "LAB-PC-09"},
		{`Microsoft\Windows\CurrentVersion\RunOnce`, PostInstallRunOnceValueName, wantRunOnceCmd},
	}
	for _, chk := range checks {
		out, err := exec.Command("hivexget", hivePath, chk.keyPath, chk.valName).CombinedOutput()
		if err != nil {
			t.Fatalf("hivexget %s %s failed: %v (%s)", chk.keyPath, chk.valName, err, string(out))
		}
		got := strings.TrimSpace(string(out))
		if got != chk.want {
			t.Errorf("hivexget %s %s: got %q, want %q", chk.keyPath, chk.valName, got, chk.want)
		}
	}

	patched, err := os.ReadFile(hivePath)
	if err != nil {
		t.Fatalf("read patched hive: %v", err)
	}
	if err := VerifyREGFChecksum(patched); err != nil {
		t.Errorf("VerifyREGFChecksum failed after hivexregedit --merge: %v", err)
	}
}

func TestStagePostInstallNoOpWhenEnabledButEmpty(t *testing.T) {
	winMount := t.TempDir()
	err := StagePostInstallOnWindows(context.Background(), nil, winMount, PostInstallStageRequest{
		ClientID:  "client-empty",
		ServerURL: "http://192.168.1.10:8080",
		Config: protocol.PostInstallConfig{
			Enabled: true,
			Hook:    protocol.PostInstallHookRunOnce,
		},
	})
	if err != nil {
		t.Fatalf("expected nil no-op for enabled-but-empty PostInstallConfig, got: %v", err)
	}
	stageDir := filepath.Join(winMount, "ProgramData", PostInstallDirName)
	if _, statErr := os.Stat(stageDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected no staged directory %s to be created for empty PostInstallConfig", stageDir)
	}
}

func TestValidateAndBuildManifestWithMSIAndBuiltinTasks(t *testing.T) {
	cfg := protocol.PostInstallConfig{
		Enabled:      true,
		Hook:         protocol.PostInstallHookRunOnce,
		Scripts:      []string{"01-chrome.msi", "02-tweak.cmd"},
		BuiltinTasks: []string{contract.BuiltinTaskDisableFastStartup, contract.BuiltinTaskEnableRDP},
	}
	if !cfg.HasItems() {
		t.Fatal("expected HasItems=true for MSI + builtin tasks")
	}
	onlyBuiltin := protocol.PostInstallConfig{
		Enabled:      true,
		BuiltinTasks: []string{contract.BuiltinTaskCleanupTemp},
	}
	if !onlyBuiltin.HasItems() || !onlyBuiltin.Normalize().Enabled {
		t.Fatal("expected HasItems=true and Enabled preserved when only BuiltinTasks is set")
	}
	if err := ValidatePostInstallConfig(cfg); err != nil {
		t.Fatalf("ValidatePostInstallConfig failed: %v", err)
	}

	raw, err := BuildPostInstallManifest(PostInstallStageRequest{
		ClientID:  "pc-01",
		ServerURL: "http://10.0.0.1:8080",
		Config:    cfg,
	})
	if err != nil {
		t.Fatalf("BuildPostInstallManifest failed: %v", err)
	}
	m, err := contract.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}
	if len(m.Scripts) != 2 || m.Scripts[0] != "01-chrome.msi" {
		t.Fatalf("unexpected manifest scripts: %+v", m.Scripts)
	}
	if len(m.BuiltinTasks) != 2 || m.BuiltinTasks[0] != contract.BuiltinTaskDisableFastStartup {
		t.Fatalf("unexpected manifest builtin_tasks: %+v", m.BuiltinTasks)
	}

	badCfg := cfg
	badCfg.BuiltinTasks = []string{"evil_task"}
	if err := ValidatePostInstallConfig(badCfg); err == nil {
		t.Fatal("expected ValidatePostInstallConfig to reject unknown builtin task")
	}
}
