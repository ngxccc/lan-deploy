package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"lan-deploy/internal/contract"
)

const (
	PostInstallDirName               = contract.PostInstallDirName
	PostInstallRunOnceValueName      = contract.PostInstallRunOnceValueName
	PostInstallSetupCompleteMarker   = contract.PostInstallSetupCompleteMarker
	PostInstallSetupCompleteOrigName = contract.PostInstallSetupCompleteOrigName
	PostInstallWindowsBaseDir        = contract.PostInstallWindowsBaseDir
	PostInstallWindowsExeName        = contract.PostInstallWindowsExeName
	PostInstallWindowsExePath        = contract.PostInstallWindowsExePath
	PostInstallWindowsNICDriversDir  = contract.PostInstallWindowsNICDriversDir

	DefaultMaxZipFiles           = contract.DefaultMaxZipFiles
	DefaultMaxZipBytes     int64 = contract.DefaultMaxZipBytes
	maxPostInstallScripts        = contract.MaxPostInstallScripts
	maxDriverModelRules          = 64
	maxModelPatternLen           = 128
	MaxPostInstallLogBytes       = contract.MaxPostInstallLogBytes
)

// PostInstallManifest aliases the canonical schema v2 contract written to
// C:\ProgramData\LanDeploy\manifest.json and consumed by `lan-deploy.exe postinstall`.
type PostInstallManifest = contract.PostInstallManifest

// PostInstallStageRequest holds inputs for staging native Windows post-install artifacts onto a mounted NTFS volume.
type PostInstallStageRequest struct {
	ClientID         string
	ServerURL        string
	Config           contract.PostInstallConfig
	NICDriverZipPath string
	RunnerBinaryPath string
	RunnerSHA256     string
}

// PostInstallWindowsDirectCommand returns the canonical Windows invocation for the native Go runner:
// `"C:\ProgramData\LanDeploy\lan-deploy.exe" postinstall -base-dir "C:\ProgramData\LanDeploy"`.
func PostInstallWindowsDirectCommand() string {
	return contract.BuildDirectRunOnceCommand(PostInstallWindowsExePath, PostInstallWindowsBaseDir)
}

// ValidateSafeAssetName checks that name is a single path segment valid on Linux, Windows, and HTTP URLs.
func ValidateSafeAssetName(name string) error {
	return contract.ValidateSafeAssetName(name)
}

// ValidatePostInstallConfig checks that all configured hook, driver packs, tools, and scripts are valid and safe.
func ValidatePostInstallConfig(cfg contract.PostInstallConfig) error {
	if cfg.Hook != "" && cfg.Hook != contract.PostInstallHookRunOnce && cfg.Hook != contract.PostInstallHookSetupComplete {
		return fmt.Errorf("invalid post_install hook %q (expected %q or %q)", cfg.Hook, contract.PostInstallHookRunOnce, contract.PostInstallHookSetupComplete)
	}
	if cfg.NICDriverPack != "" {
		if err := ValidateSafeAssetName(cfg.NICDriverPack); err != nil {
			return fmt.Errorf("invalid nic_driver_pack: %w", err)
		}
		if !strings.EqualFold(filepath.Ext(cfg.NICDriverPack), ".zip") {
			return fmt.Errorf("nic_driver_pack %q must be a .zip archive", cfg.NICDriverPack)
		}
	}
	if cfg.DriverPack != "" {
		if err := ValidateSafeAssetName(cfg.DriverPack); err != nil {
			return fmt.Errorf("invalid driver_pack: %w", err)
		}
	}
	if len(cfg.DriverModelRules) > maxDriverModelRules {
		return fmt.Errorf("too many driver_model_rules (%d > %d)", len(cfg.DriverModelRules), maxDriverModelRules)
	}
	seenModels := make(map[string]struct{}, len(cfg.DriverModelRules))
	for _, rule := range cfg.DriverModelRules {
		if err := validateModelPattern(rule.ModelPattern); err != nil {
			return fmt.Errorf("invalid driver_model_rules model_pattern: %w", err)
		}
		if err := ValidateSafeAssetName(rule.DriverPack); err != nil {
			return fmt.Errorf("invalid driver_model_rules driver_pack for %q: %w", rule.ModelPattern, err)
		}
		key := strings.ToLower(rule.ModelPattern)
		if _, dup := seenModels[key]; dup {
			return fmt.Errorf("duplicate driver_model_rules pattern %q", rule.ModelPattern)
		}
		seenModels[key] = struct{}{}
	}
	if cfg.DriverTool != "" {
		if err := ValidateSafeAssetName(cfg.DriverTool); err != nil {
			return fmt.Errorf("invalid driver_tool: %w", err)
		}
	}
	if len(cfg.Scripts) > maxPostInstallScripts {
		return fmt.Errorf("too many post_install scripts (%d > %d)", len(cfg.Scripts), maxPostInstallScripts)
	}
	seenScripts := make(map[string]struct{}, len(cfg.Scripts))
	for _, s := range cfg.Scripts {
		if err := ValidateSafeAssetName(s); err != nil {
			return fmt.Errorf("invalid post_install script: %w", err)
		}
		if !contract.IsSupportedPostInstallScriptExt(filepath.Ext(s)) {
			return fmt.Errorf("post_install script %q must end with .msi, .ps1, .cmd, or .bat", s)
		}
		key := strings.ToLower(s)
		if _, dup := seenScripts[key]; dup {
			return fmt.Errorf("duplicate post_install script %q", s)
		}
		seenScripts[key] = struct{}{}
	}
	if err := contract.ValidateWingetPackages(cfg.WingetPackages); err != nil {
		return fmt.Errorf("invalid post_install winget_packages: %w", err)
	}
	if err := contract.ValidateOnlineInstallers(cfg.OnlineInstallers); err != nil {
		return fmt.Errorf("invalid post_install online_installers: %w", err)
	}
	if err := contract.ValidateBuiltinTasks(cfg.BuiltinTasks); err != nil {
		return fmt.Errorf("invalid post_install builtin_tasks: %w", err)
	}
	if cfg.Office365 != nil && cfg.Office365.Enabled {
		if err := contract.ValidateOffice365Config(cfg.Office365); err != nil {
			return fmt.Errorf("invalid post_install office365: %w", err)
		}
	}
	return nil
}

func validateModelPattern(pattern string) error {
	if pattern == "" {
		return fmt.Errorf("model pattern is empty")
	}
	if len(pattern) > maxModelPatternLen {
		return fmt.Errorf("model pattern %q exceeds %d bytes", pattern, maxModelPatternLen)
	}
	if strings.TrimSpace(pattern) != pattern {
		return fmt.Errorf("model pattern %q cannot have leading or trailing whitespace", pattern)
	}
	for i := 0; i < len(pattern); i++ {
		if pattern[i] < 0x20 || pattern[i] == 0x7f {
			return fmt.Errorf("model pattern %q contains control character", pattern)
		}
	}
	return nil
}

// ResolveDriverPackForModel picks the most specific matching driver pack for a client's DMI product_name.
// Precedence: exact case-insensitive match -> longest case-insensitive substring match (first rule wins ties) -> default DriverPack.
func ResolveDriverPackForModel(model string, cfg contract.PostInstallConfig) string {
	normModel := strings.ToLower(strings.TrimSpace(model))
	if normModel == "" || len(cfg.DriverModelRules) == 0 {
		return cfg.DriverPack
	}
	for _, rule := range cfg.DriverModelRules {
		pat := strings.ToLower(strings.TrimSpace(rule.ModelPattern))
		if pat != "" && normModel == pat {
			return rule.DriverPack
		}
	}
	bestPack := ""
	bestLen := 0
	for _, rule := range cfg.DriverModelRules {
		pat := strings.ToLower(strings.TrimSpace(rule.ModelPattern))
		if pat == "" {
			continue
		}
		if strings.Contains(normModel, pat) && len(pat) > bestLen {
			bestLen = len(pat)
			bestPack = rule.DriverPack
		}
	}
	if bestPack != "" {
		return bestPack
	}
	return cfg.DriverPack
}

// ResolvePathCaseInsensitive resolves segments under root on case-sensitive mounts (e.g. Linux ntfs-3g).
// It returns the resolved path, whether the final path exists on disk, and any validation/read error.
func ResolvePathCaseInsensitive(root string, segments ...string) (string, bool, error) {
	if strings.TrimSpace(root) == "" {
		return "", false, fmt.Errorf("resolve path: root is required")
	}
	curr := filepath.Clean(root)
	info, err := os.Stat(curr)
	if err != nil {
		return "", false, fmt.Errorf("resolve path: root %q not accessible: %w", root, err)
	}
	if !info.IsDir() {
		return "", false, fmt.Errorf("resolve path: root %q is not a directory", root)
	}

	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, `/\`) {
			return "", false, fmt.Errorf("resolve path: invalid segment %q", seg)
		}
	}

	for i, seg := range segments {
		entries, err := os.ReadDir(curr)
		if err != nil {
			return "", false, fmt.Errorf("resolve path: read dir %q: %w", curr, err)
		}
		matched := ""
		for _, e := range entries {
			if e.Name() == seg {
				matched = e.Name()
				break
			}
		}
		if matched == "" {
			for _, e := range entries {
				if strings.EqualFold(e.Name(), seg) {
					matched = e.Name()
					break
				}
			}
		}
		if matched == "" {
			rem := make([]string, 0, len(segments)-i+1)
			rem = append(rem, curr)
			rem = append(rem, segments[i:]...)
			return filepath.Join(rem...), false, nil
		}
		curr = filepath.Join(curr, matched)
		if i < len(segments)-1 {
			st, err := os.Stat(curr)
			if err != nil || !st.IsDir() {
				rem := make([]string, 0, len(segments)-i)
				rem = append(rem, curr)
				rem = append(rem, segments[i+1:]...)
				return filepath.Join(rem...), false, nil
			}
		}
	}
	return curr, true, nil
}

// ExtractZipSafely extracts zipPath into destDir using default Zip-Slip and size bounds.
func ExtractZipSafely(zipPath, destDir string) (int, int64, error) {
	return contract.ExtractZipSafely(zipPath, destDir, DefaultMaxZipFiles, DefaultMaxZipBytes)
}

func extractZipSafelyWithLimits(zipPath, destDir string, maxFiles int, maxBytes int64) (int, int64, error) {
	return contract.ExtractZipSafely(zipPath, destDir, maxFiles, maxBytes)
}

// BuildPostInstallManifest builds the schema v2 UTF-8 JSON manifest written to C:\ProgramData\LanDeploy\manifest.json.
func BuildPostInstallManifest(req PostInstallStageRequest) ([]byte, error) {
	if err := ValidatePostInstallConfig(req.Config); err != nil {
		return nil, err
	}
	serverURL := strings.TrimRight(strings.TrimSpace(req.ServerURL), "/")
	parsed, err := url.Parse(serverURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("invalid post_install server_url %q", req.ServerURL)
	}
	clientID := strings.TrimSpace(req.ClientID)
	if clientID == "" {
		return nil, fmt.Errorf("post_install client_id is required")
	}
	hook := req.Config.Hook
	if hook == "" {
		hook = contract.PostInstallHookRunOnce
	}
	manifest := PostInstallManifest{
		SchemaVersion:    contract.ManifestSchemaVersion,
		ClientID:         clientID,
		ServerURL:        serverURL,
		Hook:             hook,
		RunnerSHA256:     strings.ToLower(strings.TrimSpace(req.RunnerSHA256)),
		DriverPack:       req.Config.DriverPack,
		OnlineDrivers:    req.Config.OnlineDrivers,
		DriverTool:       req.Config.DriverTool,
		Scripts:          append([]string(nil), req.Config.Scripts...),
		WingetPackages:   append([]string(nil), req.Config.WingetPackages...),
		OnlineInstallers: append([]contract.OnlineInstaller(nil), req.Config.OnlineInstallers...),
		BuiltinTasks:     append([]string(nil), req.Config.BuiltinTasks...),
		InstallWinAgent:  req.Config.InstallWinAgent,
		RebootAfter:      req.Config.RebootAfter,
		KeepStagedFiles:  req.Config.KeepStagedFiles,
	}
	if req.Config.InstallWinAgent {
		manifest.WinAgentToken = strings.TrimSpace(req.Config.WinAgentToken)
	}
	if req.Config.NICDriverPack != "" || req.NICDriverZipPath != "" {
		manifest.NICDriversDir = PostInstallWindowsNICDriversDir
	}
	if req.Config.Office365 != nil && req.Config.Office365.Enabled {
		manifest.Office365 = contract.NormalizeOffice365Config(req.Config.Office365)
	}
	return contract.MarshalManifest(manifest)
}

// GenerateRunOnceRegFile produces a Windows Registry Editor 5.00 .reg snippet for an offline SOFTWARE hive.
// valueName must not start with '!' so Windows deletes the RunOnce entry before running it (preventing boot loops).
func GenerateRunOnceRegFile(valueName, command string) string {
	val := encodeRegHex1SZ(command)
	var sb strings.Builder
	sb.WriteString("Windows Registry Editor Version 5.00\r\n\r\n")
	sb.WriteString("[Microsoft\\Windows\\CurrentVersion\\RunOnce]\r\n")
	fmt.Fprintf(&sb, "\"%s\"=%s\r\n", valueName, val)
	return sb.String()
}

// PatchOfflineRunOnce merges a RunOnce REG_SZ entry into an offline Windows SOFTWARE hive using hivexregedit.
func PatchOfflineRunOnce(ctx context.Context, runner CommandRunner, softwareHivePath, valueName, command string) error {
	if strings.TrimSpace(valueName) == "" || strings.HasPrefix(valueName, "!") || strings.ContainsAny(valueName, "\"\\\r\n") {
		return fmt.Errorf("patch offline runonce: invalid value name %q", valueName)
	}
	if strings.TrimSpace(command) == "" || strings.ContainsAny(command, "\r\n") {
		return fmt.Errorf("patch offline runonce: invalid command")
	}
	return mergeOfflineRegHive(ctx, runner, "patch offline runonce", "SOFTWARE", softwareHivePath, "lan-deploy-runonce-*.reg", GenerateRunOnceRegFile(valueName, command))
}

// InstallSetupCompleteHook installs an idempotent Windows\Setup\Scripts\SetupComplete.cmd hook
// invoking `lan-deploy.exe postinstall` directly while isolating any pre-existing OEM SetupComplete.cmd.
func InstallSetupCompleteHook(winMount string) error {
	return InstallSetupCompleteHookWithCommand(winMount, PostInstallWindowsDirectCommand())
}

// InstallSetupCompleteHookWithCommand installs the idempotent SetupComplete.cmd hook executing command.
func InstallSetupCompleteHookWithCommand(winMount, command string) error {
	command = strings.TrimSpace(command)
	if command == "" || strings.ContainsAny(command, "\r\n") {
		return fmt.Errorf("install setupcomplete hook: invalid command %q", command)
	}
	scriptsDir, _, err := ResolvePathCaseInsensitive(winMount, "Windows", "Setup", "Scripts")
	if err != nil {
		return fmt.Errorf("install setupcomplete hook: %w", err)
	}
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		return fmt.Errorf("install setupcomplete hook: create Scripts dir: %w", err)
	}

	setupPath, exists, err := ResolvePathCaseInsensitive(scriptsDir, "SetupComplete.cmd")
	if err != nil {
		return fmt.Errorf("install setupcomplete hook: resolve SetupComplete.cmd: %w", err)
	}
	origPath, origExists, err := ResolvePathCaseInsensitive(scriptsDir, PostInstallSetupCompleteOrigName)
	if err != nil {
		return fmt.Errorf("install setupcomplete hook: resolve orig backup: %w", err)
	}

	hasOrig := origExists
	if exists {
		raw, err := os.ReadFile(setupPath)
		if err != nil {
			return fmt.Errorf("install setupcomplete hook: read existing SetupComplete.cmd: %w", err)
		}
		if strings.Contains(string(raw), PostInstallSetupCompleteMarker) {
			return nil
		}
		if !origExists {
			if err := os.Rename(setupPath, origPath); err != nil {
				return fmt.Errorf("install setupcomplete hook: backup existing SetupComplete.cmd: %w", err)
			}
			hasOrig = true
		}
	}

	lines := []string{
		`@echo off`,
		PostInstallSetupCompleteMarker,
	}
	if hasOrig {
		lines = append(lines,
			`if exist "%~dp0`+PostInstallSetupCompleteOrigName+`" (`,
			`  cmd /c "%~dp0`+PostInstallSetupCompleteOrigName+`"`,
			`)`,
		)
	}
	lines = append(lines,
		command,
		``,
	)

	targetPath := filepath.Join(scriptsDir, "SetupComplete.cmd")
	if exists && setupPath != targetPath {
		targetPath = setupPath
	}
	if err := os.WriteFile(targetPath, []byte(strings.Join(lines, "\r\n")), 0o644); err != nil {
		return fmt.Errorf("install setupcomplete hook: write SetupComplete.cmd: %w", err)
	}
	return nil
}

// stageAndVerifyWindowsRunner validates the PE header and SHA-256 of srcPath once and
// materializes it at dstPath. When srcPath is already in the destination directory
// (e.g. a temp download on ntfs-3g), it verifies in-place and atomically renames instead
// of performing a second full read/write copy.
func stageAndVerifyWindowsRunner(srcPath, dstPath, expectedSHA256 string) (string, error) {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return "", fmt.Errorf("windows post-install runner binary path is required")
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return "", fmt.Errorf("open windows runner binary %q: %w", srcPath, err)
	}

	hdr := make([]byte, 512)
	n, err := io.ReadFull(src, hdr)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		_ = src.Close()
		return "", fmt.Errorf("read windows runner header %q: %w", srcPath, err)
	}
	if n < 2 || !contract.IsValidPEHeader(hdr[:n]) {
		_ = src.Close()
		return "", fmt.Errorf("windows runner %q is not a valid PE executable", srcPath)
	}

	wantSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))
	sameDir := filepath.Clean(filepath.Dir(srcPath)) == filepath.Clean(filepath.Dir(dstPath))
	if sameDir {
		hasher := sha256.New()
		_, _ = hasher.Write(hdr[:n])
		if _, err := io.Copy(hasher, src); err != nil {
			_ = src.Close()
			return "", fmt.Errorf("hash windows runner %q: %w", srcPath, err)
		}
		_ = src.Close()

		actualSHA := hex.EncodeToString(hasher.Sum(nil))
		if wantSHA != "" && actualSHA != wantSHA {
			return "", fmt.Errorf("windows runner SHA-256 mismatch: got %s, want %s", actualSHA, wantSHA)
		}
		if filepath.Clean(srcPath) != filepath.Clean(dstPath) {
			_ = os.Chmod(srcPath, 0o755)
			if err := os.Rename(srcPath, dstPath); err != nil {
				return "", fmt.Errorf("rename staged runner %q -> %q: %w", srcPath, dstPath, err)
			}
		}
		return actualSHA, nil
	}
	defer func() { _ = src.Close() }()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", fmt.Errorf("create staged runner %q: %w", dstPath, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(dstPath)
		}
	}()

	hasher := sha256.New()
	mw := io.MultiWriter(dst, hasher)
	if _, err := mw.Write(hdr[:n]); err != nil {
		_ = dst.Close()
		return "", fmt.Errorf("write staged runner header: %w", err)
	}
	if _, err := io.Copy(mw, src); err != nil {
		_ = dst.Close()
		return "", fmt.Errorf("copy staged runner: %w", err)
	}
	if err := dst.Close(); err != nil {
		return "", fmt.Errorf("close staged runner: %w", err)
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if wantSHA != "" && actualSHA != wantSHA {
		return "", fmt.Errorf("windows runner SHA-256 mismatch: got %s, want %s", actualSHA, wantSHA)
	}

	cleanup = false
	return actualSHA, nil
}

// StagePostInstallOnWindows copies the native `lan-deploy.exe` runner, writes schema v2 manifest.json,
// extracts optional offline NIC drivers, and installs the configured direct first-boot Windows hook
// (RunOnce or SetupComplete.cmd) onto the mounted Windows partition.
func StagePostInstallOnWindows(ctx context.Context, runner CommandRunner, winMount string, req PostInstallStageRequest) error {
	if !req.Config.Enabled || !req.Config.HasItems() {
		return nil
	}
	if err := ValidatePostInstallConfig(req.Config); err != nil {
		return err
	}

	programDataDir, _, err := ResolvePathCaseInsensitive(winMount, "ProgramData")
	if err != nil {
		return fmt.Errorf("stage post-install: resolve ProgramData: %w", err)
	}
	stageDir := filepath.Join(programDataDir, PostInstallDirName)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return fmt.Errorf("stage post-install: create %q: %w", stageDir, err)
	}

	stagedExe := filepath.Join(stageDir, PostInstallWindowsExeName)
	actualSHA, err := stageAndVerifyWindowsRunner(req.RunnerBinaryPath, stagedExe, req.RunnerSHA256)
	if err != nil {
		return fmt.Errorf("stage post-install: %w", err)
	}
	req.RunnerSHA256 = actualSHA

	manifestBytes, err := BuildPostInstallManifest(req)
	if err != nil {
		return err
	}

	if req.NICDriverZipPath != "" {
		nicDir := filepath.Join(stageDir, "nic-drivers")
		if err := os.RemoveAll(nicDir); err != nil {
			return fmt.Errorf("stage post-install: clean nic-drivers dir: %w", err)
		}
		if _, _, err := ExtractZipSafely(req.NICDriverZipPath, nicDir); err != nil {
			return fmt.Errorf("stage post-install: extract offline NIC drivers: %w", err)
		}
	}

	if err := os.WriteFile(filepath.Join(stageDir, "manifest.json"), manifestBytes, 0o644); err != nil {
		return fmt.Errorf("stage post-install: write manifest.json: %w", err)
	}

	if req.Config.SkipOOBE {
		if err := InstallUnattendXML(winMount, req.Config.OOBEUsername); err != nil {
			return fmt.Errorf("stage post-install: %w", err)
		}
	}

	hook := req.Config.Hook
	if hook == "" {
		hook = contract.PostInstallHookRunOnce
	}
	switch hook {
	case contract.PostInstallHookSetupComplete:
		return InstallSetupCompleteHook(winMount)
	case contract.PostInstallHookRunOnce:
		softwarePath, found, err := ResolvePathCaseInsensitive(winMount, "Windows", "System32", "config", "SOFTWARE")
		if err != nil {
			return fmt.Errorf("stage post-install: resolve SOFTWARE hive: %w", err)
		}
		if !found {
			return fmt.Errorf("stage post-install: SOFTWARE hive not found at %s", softwarePath)
		}
		return PatchOfflineRunOnce(ctx, runner, softwarePath, PostInstallRunOnceValueName, PostInstallWindowsDirectCommand())
	default:
		return fmt.Errorf("stage post-install: unsupported hook %q", hook)
	}
}
