package deploy

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"lan-deploy/internal/protocol"
)

const (
	PostInstallDirName               = "LanDeploy"
	PostInstallRunOnceValueName      = "LanDeployPostInstall"
	PostInstallSetupCompleteMarker   = "REM LAN-DEPLOY-POSTINSTALL"
	PostInstallSetupCompleteOrigName = "SetupComplete.landeploy.orig.cmd"
	PostInstallWindowsBaseDir        = `C:\ProgramData\LanDeploy`
	PostInstallWindowsCmdPath        = PostInstallWindowsBaseDir + `\postinstall.cmd`
	PostInstallWindowsNICDriversDir  = PostInstallWindowsBaseDir + `\nic-drivers`

	DefaultMaxZipFiles           = 2000
	DefaultMaxZipBytes     int64 = 256 << 20
	maxPostInstallScripts        = 32
	maxDriverModelRules          = 64
	maxModelPatternLen           = 128
	maxAssetNameLen              = 128
	MaxPostInstallLogBytes       = 64 * 1024
)

var windowsReservedDeviceNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// PostInstallManifest is written to C:\ProgramData\LanDeploy\manifest.json and read by postinstall.ps1.
type PostInstallManifest struct {
	SchemaVersion   int      `json:"schema_version"`
	ClientID        string   `json:"client_id"`
	ServerURL       string   `json:"server_url"`
	Hook            string   `json:"hook"`
	NICDriversDir   string   `json:"nic_drivers_dir,omitempty"`
	DriverPack      string   `json:"driver_pack,omitempty"`
	DriverTool      string   `json:"driver_tool,omitempty"`
	Scripts         []string `json:"scripts,omitempty"`
	RebootAfter     bool     `json:"reboot_after"`
	KeepStagedFiles bool     `json:"keep_staged_files"`
}

// PostInstallStageRequest holds inputs for staging Windows post-install artifacts onto a mounted NTFS volume.
type PostInstallStageRequest struct {
	ClientID         string
	ServerURL        string
	Config           protocol.PostInstallConfig
	NICDriverZipPath string
	PatchRunOnceFn   func(softwareHivePath, valueName, command string) error
}

// ValidateSafeAssetName ensures a single-segment filename/folder name is safe across Linux, Windows, HTTP, and batch/PowerShell.
func ValidateSafeAssetName(name string) error {
	if name == "" {
		return fmt.Errorf("asset name is empty")
	}
	if len(name) > maxAssetNameLen {
		return fmt.Errorf("asset name %q exceeds %d bytes", name, maxAssetNameLen)
	}
	if strings.TrimSpace(name) != name {
		return fmt.Errorf("asset name %q cannot have leading or trailing whitespace", name)
	}
	if strings.HasPrefix(name, ".") {
		return fmt.Errorf("asset name %q cannot be a dotfile or traversal segment", name)
	}
	if strings.HasSuffix(name, ".") {
		return fmt.Errorf("asset name %q cannot end with a dot", name)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("asset name %q cannot contain '..'", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("asset name %q contains control character", name)
		}
		isAlpha := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		isAllowedPunct := c == '.' || c == '-' || c == '_' || c == ' ' || c == '(' || c == ')'
		if !isAlpha && !isDigit && !isAllowedPunct {
			return fmt.Errorf("asset name %q contains illegal character %q", name, c)
		}
	}

	base := strings.ToUpper(name)
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	base = strings.TrimRight(base, " ")
	if _, reserved := windowsReservedDeviceNames[base]; reserved {
		return fmt.Errorf("asset name %q uses reserved Windows device name", name)
	}
	return nil
}

// ValidatePostInstallConfig checks that all configured hook, driver packs, tools, and scripts are valid and safe.
func ValidatePostInstallConfig(cfg protocol.PostInstallConfig) error {
	if cfg.Hook != "" && cfg.Hook != protocol.PostInstallHookRunOnce && cfg.Hook != protocol.PostInstallHookSetupComplete {
		return fmt.Errorf("invalid post_install hook %q (expected %q or %q)", cfg.Hook, protocol.PostInstallHookRunOnce, protocol.PostInstallHookSetupComplete)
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
		ext := strings.ToLower(filepath.Ext(s))
		if ext != ".ps1" && ext != ".cmd" && ext != ".bat" {
			return fmt.Errorf("post_install script %q must end with .ps1, .cmd, or .bat", s)
		}
		key := strings.ToLower(s)
		if _, dup := seenScripts[key]; dup {
			return fmt.Errorf("duplicate post_install script %q", s)
		}
		seenScripts[key] = struct{}{}
	}
	if cfg.Enabled && cfg.NICDriverPack == "" && cfg.DriverPack == "" && len(cfg.DriverModelRules) == 0 && cfg.DriverTool == "" && len(cfg.Scripts) == 0 {
		return fmt.Errorf("post_install enabled requires at least one of nic_driver_pack, driver_pack, driver_model_rules, driver_tool, or scripts")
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
func ResolveDriverPackForModel(model string, cfg protocol.PostInstallConfig) string {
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
	return extractZipSafelyWithLimits(zipPath, destDir, DefaultMaxZipFiles, DefaultMaxZipBytes)
}

func extractZipSafelyWithLimits(zipPath, destDir string, maxFiles int, maxBytes int64) (int, int64, error) {
	if strings.TrimSpace(zipPath) == "" || strings.TrimSpace(destDir) == "" {
		return 0, 0, fmt.Errorf("extract zip: zipPath and destDir are required")
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return 0, 0, fmt.Errorf("extract zip: create destDir: %w", err)
	}
	destAbs, err := filepath.Abs(destDir)
	if err != nil {
		return 0, 0, fmt.Errorf("extract zip: abs destDir: %w", err)
	}
	destReal, err := filepath.EvalSymlinks(destAbs)
	if err != nil {
		return 0, 0, fmt.Errorf("extract zip: eval destDir symlinks: %w", err)
	}
	destPrefix := destReal + string(os.PathSeparator)

	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, 0, fmt.Errorf("extract zip: open archive: %w", err)
	}
	defer r.Close()

	fileCount := 0
	var totalBytes int64

	for _, f := range r.File {
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		rel, err := sanitizeArchiveEntryPath(f.Name)
		if err != nil {
			return fileCount, totalBytes, fmt.Errorf("extract zip: unsafe entry %q: %w", f.Name, err)
		}
		if rel == "" {
			continue
		}
		targetPath := filepath.Clean(filepath.Join(destReal, rel))
		if targetPath != destReal && !strings.HasPrefix(targetPath, destPrefix) {
			return fileCount, totalBytes, fmt.Errorf("extract zip: entry %q escapes destination", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return fileCount, totalBytes, fmt.Errorf("extract zip: mkdir %q: %w", rel, err)
			}
			continue
		}

		fileCount++
		if fileCount > maxFiles {
			return fileCount, totalBytes, fmt.Errorf("extract zip: file count exceeds limit of %d", maxFiles)
		}

		parentDir := filepath.Dir(targetPath)
		if err := os.MkdirAll(parentDir, 0o755); err != nil {
			return fileCount, totalBytes, fmt.Errorf("extract zip: mkdir parent %q: %w", rel, err)
		}
		parentReal, err := filepath.EvalSymlinks(parentDir)
		if err != nil {
			return fileCount, totalBytes, fmt.Errorf("extract zip: eval parent %q: %w", rel, err)
		}
		if parentReal != destReal && !strings.HasPrefix(parentReal, destPrefix) {
			return fileCount, totalBytes, fmt.Errorf("extract zip: parent for %q escapes destination", f.Name)
		}

		n, err := extractSingleZipFile(f, targetPath, maxBytes-totalBytes)
		totalBytes += n
		if err != nil {
			return fileCount, totalBytes, err
		}
	}

	return fileCount, totalBytes, nil
}

func sanitizeArchiveEntryPath(raw string) (string, error) {
	norm := strings.ReplaceAll(raw, `\`, "/")
	if strings.HasPrefix(norm, "/") {
		return "", fmt.Errorf("absolute path not allowed")
	}
	parts := strings.Split(norm, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("path traversal '..' not allowed")
		}
		if strings.ContainsRune(p, ':') || strings.ContainsRune(p, 0) {
			return "", fmt.Errorf("illegal character in path segment %q", p)
		}
		cleanParts = append(cleanParts, p)
	}
	return filepath.Join(cleanParts...), nil
}

func extractSingleZipFile(f *zip.File, targetPath string, remainingBytes int64) (int64, error) {
	if remainingBytes < 0 {
		return 0, fmt.Errorf("extract zip: total size exceeds byte limit")
	}
	rc, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("extract zip: open entry %q: %w", f.Name, err)
	}
	defer rc.Close()

	out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("extract zip: create %q: %w", f.Name, err)
	}
	defer out.Close()

	limited := io.LimitReader(rc, remainingBytes+1)
	n, err := io.Copy(out, limited)
	if err != nil {
		return n, fmt.Errorf("extract zip: write %q: %w", f.Name, err)
	}
	if n > remainingBytes {
		_ = out.Close()
		_ = os.Remove(targetPath)
		return n, fmt.Errorf("extract zip: total extracted size exceeds limit")
	}
	if err := out.Close(); err != nil {
		return n, fmt.Errorf("extract zip: close %q: %w", f.Name, err)
	}
	return n, nil
}

// BuildPostInstallManifest builds the UTF-8 JSON manifest written to C:\ProgramData\LanDeploy\manifest.json.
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
		hook = protocol.PostInstallHookRunOnce
	}
	manifest := PostInstallManifest{
		SchemaVersion:   1,
		ClientID:        clientID,
		ServerURL:       serverURL,
		Hook:            string(hook),
		DriverPack:      req.Config.DriverPack,
		DriverTool:      req.Config.DriverTool,
		Scripts:         append([]string(nil), req.Config.Scripts...),
		RebootAfter:     req.Config.RebootAfter,
		KeepStagedFiles: req.Config.KeepStagedFiles,
	}
	if req.Config.NICDriverPack != "" || req.NICDriverZipPath != "" {
		manifest.NICDriversDir = PostInstallWindowsNICDriversDir
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal post_install manifest: %w", err)
	}
	return append(data, '\r', '\n'), nil
}

// RenderPostInstallCmd returns the CRLF Windows batch launcher for C:\ProgramData\LanDeploy\postinstall.cmd.
// Passing "%~dp0." avoids the trailing-backslash quote-escape bug in CommandLineToArgvW.
func RenderPostInstallCmd() string {
	lines := []string{
		`@echo off`,
		`setlocal`,
		`"%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "%~dp0postinstall.ps1" -BaseDir "%~dp0."`,
		`set "RC=%ERRORLEVEL%"`,
		`endlocal & exit /b %RC%`,
		``,
	}
	return strings.Join(lines, "\r\n")
}

// RenderPostInstallPS1 returns the PowerShell 5.1-compatible, ASCII-clean, CRLF Windows post-install runner.
func RenderPostInstallPS1() string {
	lines := []string{
		`param([string]$BaseDir = 'C:\ProgramData\LanDeploy')`,
		`$ErrorActionPreference = 'Stop'`,
		`$BaseDir = [System.IO.Path]::GetFullPath($BaseDir)`,
		`$LogFile = Join-Path $BaseDir 'postinstall.log'`,
		`$ManifestPath = Join-Path $BaseDir 'manifest.json'`,
		`$script:RebootNeeded = $false`,
		`$script:Errors = New-Object System.Collections.Generic.List[string]`,
		``,
		`function Write-Log {`,
		`    param([string]$Message)`,
		`    $ts = (Get-Date).ToString('yyyy-MM-dd HH:mm:ss')`,
		`    $line = "[$ts] $Message"`,
		`    try {`,
		`        Add-Content -LiteralPath $LogFile -Value $line -Encoding UTF8`,
		`    } catch {}`,
		`}`,
		``,
		`function Send-Progress {`,
		`    param(`,
		`        [object]$Manifest,`,
		`        [string]$State,`,
		`        [double]$Percent,`,
		`        [string]$Step,`,
		`        [string]$ErrMsg = ''`,
		`    )`,
		`    if ($null -eq $Manifest -or [string]::IsNullOrWhiteSpace($Manifest.server_url) -or [string]::IsNullOrWhiteSpace($Manifest.client_id)) {`,
		`        return`,
		`    }`,
		`    $payload = @{`,
		`        client_id        = [string]$Manifest.client_id`,
		`        state            = $State`,
		`        progress_percent = $Percent`,
		`        speed_mbps       = 0`,
		`        current_step     = $Step`,
		`        error_message    = $ErrMsg`,
		`    }`,
		`    try {`,
		`        $json = $payload | ConvertTo-Json -Compress`,
		`        $bodyBytes = [System.Text.Encoding]::UTF8.GetBytes($json)`,
		`        $uri = "$($Manifest.server_url.TrimEnd('/'))/api/clients/$([System.Uri]::EscapeDataString([string]$Manifest.client_id))/progress"`,
		`        Invoke-RestMethod -UseBasicParsing -Method Post -Uri $uri -ContentType 'application/json; charset=utf-8' -Body $bodyBytes -TimeoutSec 15 | Out-Null`,
		`    } catch {`,
		`        Write-Log "Progress report failed ($State / $Step): $($_.Exception.Message)"`,
		`    }`,
		`}`,
		``,
		`function Send-PostInstallLog {`,
		`    param([object]$Manifest)`,
		`    if ($null -eq $Manifest -or [string]::IsNullOrWhiteSpace($Manifest.server_url) -or [string]::IsNullOrWhiteSpace($Manifest.client_id)) {`,
		`        return`,
		`    }`,
		`    if (-not (Test-Path -LiteralPath $LogFile)) {`,
		`        return`,
		`    }`,
		`    try {`,
		`        $rawBytes = [System.IO.File]::ReadAllBytes($LogFile)`,
		`        if ($null -eq $rawBytes -or $rawBytes.Length -eq 0) {`,
		`            return`,
		`        }`,
		`        $maxBytes = 200000`,
		`        if ($rawBytes.Length -gt $maxBytes) {`,
		`            $start = $rawBytes.Length - $maxBytes`,
		`            while ($start -lt $rawBytes.Length -and (($rawBytes[$start] -band 0xC0) -eq 0x80)) {`,
		`                $start++`,
		`            }`,
		`            $len = $rawBytes.Length - $start`,
		`            $slice = New-Object byte[] $len`,
		`            [System.Array]::Copy($rawBytes, $start, $slice, 0, $len)`,
		`            $rawBytes = $slice`,
		`        }`,
		`        $uri = "$($Manifest.server_url.TrimEnd('/'))/api/clients/$([System.Uri]::EscapeDataString([string]$Manifest.client_id))/logs"`,
		`        Invoke-RestMethod -UseBasicParsing -Method Post -Uri $uri -ContentType 'text/plain; charset=utf-8' -Body $rawBytes -TimeoutSec 15 | Out-Null`,
		`    } catch {`,
		`        Write-Log "Log upload failed: $($_.Exception.Message)"`,
		`    }`,
		`}`,
		``,
		`function Test-IsAdministrator {`,
		`    $id = [Security.Principal.WindowsIdentity]::GetCurrent()`,
		`    $principal = New-Object Security.Principal.WindowsPrincipal($id)`,
		`    return $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)`,
		`}`,
		``,
		`function Test-SafeRelPath {`,
		`    param([string]$RelPath, [string]$RootDir)`,
		`    if ([string]::IsNullOrWhiteSpace($RelPath)) { return $false }`,
		`    $norm = $RelPath.Replace('\', '/')`,
		`    if ($norm.StartsWith('/') -or $norm.Contains(':')) { return $false }`,
		`    foreach ($seg in ($norm -split '/')) {`,
		`        if ($seg -eq '..') { return $false }`,
		`    }`,
		`    $rootFull = [System.IO.Path]::GetFullPath($RootDir)`,
		`    if (-not $rootFull.EndsWith('\')) { $rootFull += '\' }`,
		`    $targetFull = [System.IO.Path]::GetFullPath((Join-Path $rootFull ($norm.Replace('/', '\'))))`,
		`    return $targetFull.StartsWith($rootFull, [System.StringComparison]::OrdinalIgnoreCase)`,
		`}`,
		``,
		`function Expand-ZipSafe {`,
		`    param([string]$ZipPath, [string]$DestDir)`,
		`    Add-Type -AssemblyName System.IO.Compression.FileSystem`,
		`    if (-not (Test-Path -LiteralPath $DestDir)) {`,
		`        New-Item -ItemType Directory -Path $DestDir -Force | Out-Null`,
		`    }`,
		`    $destFull = [System.IO.Path]::GetFullPath($DestDir)`,
		`    if (-not $destFull.EndsWith('\')) { $destFull += '\' }`,
		`    $archive = [System.IO.Compression.ZipFile]::OpenRead($ZipPath)`,
		`    try {`,
		`        foreach ($entry in $archive.Entries) {`,
		`            $entryName = $entry.FullName.Replace('\', '/')`,
		`            if ($entryName.EndsWith('/')) { continue }`,
		`            if (-not (Test-SafeRelPath -RelPath $entryName -RootDir $DestDir)) {`,
		`                throw "Unsafe zip entry rejected: $entryName"`,
		`            }`,
		`            $targetPath = [System.IO.Path]::GetFullPath((Join-Path $destFull ($entryName.Replace('/', '\'))))`,
		`            $parent = Split-Path -Path $targetPath -Parent`,
		`            if (-not (Test-Path -LiteralPath $parent)) {`,
		`                New-Item -ItemType Directory -Path $parent -Force | Out-Null`,
		`            }`,
		`            [System.IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $targetPath, $true)`,
		`        }`,
		`    } finally {`,
		`        $archive.Dispose()`,
		`    }`,
		`}`,
		``,
		`function Invoke-PnpUtilDir {`,
		`    param([string]$DriverDir, [string]$Label)`,
		`    if (-not (Test-Path -LiteralPath $DriverDir)) {`,
		`        Write-Log "Driver directory not found for ${Label}: $DriverDir"`,
		`        return $true`,
		`    }`,
		`    $infs = Get-ChildItem -LiteralPath $DriverDir -Filter '*.inf' -Recurse -File -ErrorAction SilentlyContinue`,
		`    if ($null -eq $infs -or $infs.Count -eq 0) {`,
		`        Write-Log "No .inf files found in $DriverDir for $Label"`,
		`        return $true`,
		`    }`,
		`    Write-Log "Running pnputil for $Label ($($infs.Count) .inf files)"`,
		`    $pnp = Join-Path $env:SystemRoot 'System32\pnputil.exe'`,
		`    $pattern = Join-Path $DriverDir '*.inf'`,
		`    $prevErrPref = $ErrorActionPreference`,
		`    $ErrorActionPreference = 'Continue'`,
		`    try {`,
		`        $out = & $pnp /add-driver $pattern /subdirs /install 2>&1`,
		`        $rc = $LASTEXITCODE`,
		`    } finally {`,
		`        $ErrorActionPreference = $prevErrPref`,
		`    }`,
		`    if ($out) {`,
		`        foreach ($line in $out) { Write-Log "pnputil: $line" }`,
		`    }`,
		`    if ($rc -eq 0) {`,
		`        Write-Log "pnputil ($Label) succeeded (exit 0)"`,
		`        return $true`,
		`    }`,
		`    if ($rc -eq 259) {`,
		`        Write-Log "pnputil ($Label) completed with no additional drivers needed (exit 259)"`,
		`        return $true`,
		`    }`,
		`    if ($rc -eq 3010) {`,
		`        Write-Log "pnputil ($Label) succeeded and requested reboot (exit 3010)"`,
		`        $script:RebootNeeded = $true`,
		`        return $true`,
		`    }`,
		`    Write-Log "pnputil ($Label) exited with code $rc"`,
		`    return $false`,
		`}`,
		``,
		`function Wait-ServerReachable {`,
		`    param([string]$ServerUrl, [int]$MaxAttempts = 30, [int]$DelaySec = 3)`,
		`    $probe = "$($ServerUrl.TrimEnd('/'))/api/snapshot"`,
		`    for ($i = 1; $i -le $MaxAttempts; $i++) {`,
		`        try {`,
		`            $resp = Invoke-WebRequest -UseBasicParsing -Uri $probe -TimeoutSec 5`,
		`            if ($resp.StatusCode -ge 200 -and $resp.StatusCode -lt 500) {`,
		`                Write-Log "LAN server reachable on attempt $i ($probe)"`,
		`                return $true`,
		`            }`,
		`        } catch {`,
		`            Write-Log "Waiting for LAN server ($i/$MaxAttempts): $($_.Exception.Message)"`,
		`        }`,
		`        Start-Sleep -Seconds $DelaySec`,
		`    }`,
		`    return $false`,
		`}`,
		``,
		`function Fetch-PostInstallAsset {`,
		`    param([string]$ServerUrl, [string]$Kind, [string]$Name, [string]$DestDir)`,
		`    if (Test-Path -LiteralPath $DestDir) {`,
		`        Remove-Item -LiteralPath $DestDir -Recurse -Force -ErrorAction SilentlyContinue`,
		`    }`,
		`    New-Item -ItemType Directory -Path $DestDir -Force | Out-Null`,
		`    $base = $ServerUrl.TrimEnd('/')`,
		`    $encName = [System.Uri]::EscapeDataString($Name)`,
		`    if ($Name -match '\.zip$') {`,
		`        $tmpZip = Join-Path $BaseDir ("download-$Kind.zip")`,
		`        $url = "$base/postinstall/$Kind/$encName"`,
		`        Write-Log "Downloading archive $url"`,
		`        Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $tmpZip -TimeoutSec 600`,
		`        try {`,
		`            Expand-ZipSafe -ZipPath $tmpZip -DestDir $DestDir`,
		`        } finally {`,
		`            Remove-Item -LiteralPath $tmpZip -Force -ErrorAction SilentlyContinue`,
		`        }`,
		`        return`,
		`    }`,
		`    $listUrl = "$base/api/postinstall/files?kind=$([System.Uri]::EscapeDataString($Kind))&name=$encName"`,
		`    Write-Log "Listing folder pack $listUrl"`,
		`    $listing = Invoke-RestMethod -UseBasicParsing -Uri $listUrl -TimeoutSec 30`,
		`    if ($null -eq $listing -or $null -eq $listing.files) {`,
		`        throw "Empty file list returned for $Kind/$Name"`,
		`    }`,
		`    foreach ($rel in $listing.files) {`,
		`        if (-not (Test-SafeRelPath -RelPath $rel -RootDir $DestDir)) {`,
		`            throw "Unsafe relative file path from server: $rel"`,
		`        }`,
		`        $encSegs = ($rel.Replace('\', '/') -split '/') | ForEach-Object { [System.Uri]::EscapeDataString($_) }`,
		`        $fileUrl = "$base/postinstall/$Kind/$encName/" + ($encSegs -join '/')`,
		`        $localPath = Join-Path $DestDir ($rel.Replace('/', '\'))`,
		`        $parent = Split-Path -Path $localPath -Parent`,
		`        if (-not (Test-Path -LiteralPath $parent)) {`,
		`            New-Item -ItemType Directory -Path $parent -Force | Out-Null`,
		`        }`,
		`        Invoke-WebRequest -UseBasicParsing -Uri $fileUrl -OutFile $localPath -TimeoutSec 300`,
		`    }`,
		`}`,
		``,
		`if (-not (Test-Path -LiteralPath $BaseDir)) {`,
		`    New-Item -ItemType Directory -Path $BaseDir -Force | Out-Null`,
		`}`,
		`Write-Log '=== LAN Deploy Windows Post-Install started ==='`,
		``,
		`if (-not (Test-Path -LiteralPath $ManifestPath)) {`,
		`    Write-Log "Manifest not found at $ManifestPath"`,
		`    exit 1`,
		`}`,
		`$manifest = Get-Content -LiteralPath $ManifestPath -Raw -Encoding UTF8 | ConvertFrom-Json`,
		``,
		`if (-not (Test-IsAdministrator)) {`,
		`    $msg = 'Post-install runner requires Administrator privileges'`,
		`    Write-Log $msg`,
		`    Send-PostInstallLog -Manifest $manifest`,
		`    Send-Progress -Manifest $manifest -State 'failed' -Percent 99 -Step 'Windows Post-Install: privilege check failed' -ErrMsg $msg`,
		`    exit 1`,
		`}`,
		``,
		`$offlineNicFailed = $false`,
		`if (-not [string]::IsNullOrWhiteSpace($manifest.nic_drivers_dir)) {`,
		`    Write-Log "Installing offline NIC drivers from $($manifest.nic_drivers_dir)"`,
		`    if (-not (Invoke-PnpUtilDir -DriverDir $manifest.nic_drivers_dir -Label 'offline-nic')) {`,
		`        $offlineNicFailed = $true`,
		`        Write-Log 'Offline NIC driver install reported non-standard exit code; continuing to network check'`,
		`    }`,
		`}`,
		``,
		`$needsServer = (-not [string]::IsNullOrWhiteSpace($manifest.driver_pack)) -or (-not [string]::IsNullOrWhiteSpace($manifest.driver_tool)) -or ($null -ne $manifest.scripts -and $manifest.scripts.Count -gt 0)`,
		`$reachable = Wait-ServerReachable -ServerUrl $manifest.server_url -MaxAttempts 30 -DelaySec 3`,
		`if ($reachable) {`,
		`    Send-Progress -Manifest $manifest -State 'post_install' -Percent 99 -Step 'Windows Post-Install: connected to server'`,
		`} elseif ($needsServer) {`,
		`    $script:Errors.Add('LAN server unreachable from Windows')`,
		`}`,
		`if ($offlineNicFailed -and (-not $needsServer -or -not $reachable)) {`,
		`    $script:Errors.Add('pnputil failed for offline NIC driver pack')`,
		`}`,
		``,
		`if ($reachable -and -not [string]::IsNullOrWhiteSpace($manifest.driver_pack)) {`,
		`    $driverDir = Join-Path $BaseDir 'drivers'`,
		`    try {`,
		`        Send-Progress -Manifest $manifest -State 'post_install' -Percent 99 -Step "Windows Post-Install: downloading driver pack $($manifest.driver_pack)"`,
		`        Fetch-PostInstallAsset -ServerUrl $manifest.server_url -Kind 'drivers' -Name $manifest.driver_pack -DestDir $driverDir`,
		`        Send-Progress -Manifest $manifest -State 'post_install' -Percent 99 -Step "Windows Post-Install: installing drivers $($manifest.driver_pack)"`,
		`        if (-not (Invoke-PnpUtilDir -DriverDir $driverDir -Label $manifest.driver_pack)) {`,
		`            $script:Errors.Add("pnputil failed for driver pack $($manifest.driver_pack)")`,
		`        }`,
		`    } catch {`,
		`        Write-Log "Driver pack error: $($_.Exception.Message)"`,
		`        $script:Errors.Add("driver pack $($manifest.driver_pack): $($_.Exception.Message)")`,
		`    }`,
		`}`,
		``,
		`if ($reachable -and -not [string]::IsNullOrWhiteSpace($manifest.driver_tool)) {`,
		`    $toolDir = Join-Path $BaseDir 'tools'`,
		`    try {`,
		`        Send-Progress -Manifest $manifest -State 'post_install' -Percent 99 -Step "Windows Post-Install: downloading tool $($manifest.driver_tool)"`,
		`        Fetch-PostInstallAsset -ServerUrl $manifest.server_url -Kind 'tools' -Name $manifest.driver_tool -DestDir $toolDir`,
		`        $sdio = Get-ChildItem -LiteralPath $toolDir -Filter 'SDIO_x64*.exe' -Recurse -File -ErrorAction SilentlyContinue | Select-Object -First 1`,
		`        if ($null -eq $sdio) {`,
		`            $sdio = Get-ChildItem -LiteralPath $toolDir -Filter 'SDIO*.exe' -Recurse -File -ErrorAction SilentlyContinue | Select-Object -First 1`,
		`        }`,
		`        if ($null -eq $sdio) {`,
		`            throw "No SDIO executable found in $($manifest.driver_tool)"`,
		`        }`,
		`        Send-Progress -Manifest $manifest -State 'post_install' -Percent 99 -Step "Windows Post-Install: running $($sdio.Name)"`,
		`        Write-Log "Launching SDIO: $($sdio.FullName)"`,
		`        $proc = Start-Process -FilePath $sdio.FullName -ArgumentList '-autoinstall','-autoclose','-nologfile','-license' -WorkingDirectory $sdio.DirectoryName -Wait -PassThru`,
		`        Write-Log "SDIO exited with code $($proc.ExitCode)"`,
		`        if ($proc.ExitCode -eq 3010) {`,
		`            $script:RebootNeeded = $true`,
		`        } elseif ($proc.ExitCode -ne 0) {`,
		`            $script:Errors.Add("driver tool $($sdio.Name) exited with code $($proc.ExitCode)")`,
		`        }`,
		`    } catch {`,
		`        Write-Log "Driver tool error: $($_.Exception.Message)"`,
		`        $script:Errors.Add("driver tool $($manifest.driver_tool): $($_.Exception.Message)")`,
		`    }`,
		`}`,
		``,
		`if ($reachable -and $null -ne $manifest.scripts -and $manifest.scripts.Count -gt 0) {`,
		`    $scriptsDir = Join-Path $BaseDir 'scripts'`,
		`    New-Item -ItemType Directory -Path $scriptsDir -Force | Out-Null`,
		`    foreach ($scriptName in $manifest.scripts) {`,
		`        try {`,
		`            if (-not (Test-SafeRelPath -RelPath $scriptName -RootDir $scriptsDir)) {`,
		`                throw "Unsafe script name rejected: $scriptName"`,
		`            }`,
		`            Send-Progress -Manifest $manifest -State 'post_install' -Percent 99 -Step "Windows Post-Install: running $scriptName"`,
		`            $scriptUrl = "$($manifest.server_url.TrimEnd('/'))/postinstall/scripts/$([System.Uri]::EscapeDataString($scriptName))"`,
		`            $localScript = Join-Path $scriptsDir $scriptName`,
		`            Write-Log "Downloading script $scriptUrl"`,
		`            Invoke-WebRequest -UseBasicParsing -Uri $scriptUrl -OutFile $localScript -TimeoutSec 120`,
		`            $ext = [System.IO.Path]::GetExtension($scriptName).ToLowerInvariant()`,
		`            $prevErrPref = $ErrorActionPreference`,
		`            $ErrorActionPreference = 'Continue'`,
		`            try {`,
		`                if ($ext -eq '.ps1') {`,
		`                    $psExe = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'`,
		`                    $out = & $psExe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $localScript 2>&1`,
		`                    $rc = $LASTEXITCODE`,
		`                } else {`,
		`                    $cmdExe = Join-Path $env:SystemRoot 'System32\cmd.exe'`,
		`                    $out = & $cmdExe /d /c call $localScript 2>&1`,
		`                    $rc = $LASTEXITCODE`,
		`                }`,
		`            } finally {`,
		`                $ErrorActionPreference = $prevErrPref`,
		`            }`,
		`            if ($out) {`,
		`                foreach ($line in $out) { Write-Log "${scriptName}: $line" }`,
		`            }`,
		`            Write-Log "Script $scriptName exited with code $rc"`,
		`            if ($rc -eq 3010) {`,
		`                $script:RebootNeeded = $true`,
		`            } elseif ($rc -ne 0) {`,
		`                $script:Errors.Add("script $scriptName exited with code $rc")`,
		`            }`,
		`        } catch {`,
		`            Write-Log "Script $scriptName error: $($_.Exception.Message)"`,
		`            $script:Errors.Add("script ${scriptName}: $($_.Exception.Message)")`,
		`        }`,
		`    }`,
		`}`,
		``,
		`if ($script:Errors.Count -eq 0) {`,
		`    if (-not $manifest.keep_staged_files) {`,
		`        Write-Log 'Cleaning up staged post-install payloads (preserving postinstall.log)'`,
		`        foreach ($item in @('nic-drivers', 'drivers', 'tools', 'scripts', 'manifest.json', 'postinstall.ps1')) {`,
		`            $p = Join-Path $BaseDir $item`,
		`            if (Test-Path -LiteralPath $p) {`,
		`                try { Remove-Item -LiteralPath $p -Recurse -Force -ErrorAction SilentlyContinue } catch {}`,
		`            }`,
		`        }`,
		`    }`,
		`    $doneMsg = 'Windows Post-Install completed'`,
		`    if ($script:RebootNeeded -and -not $manifest.reboot_after) {`,
		`        $doneMsg = 'Windows Post-Install completed (reboot recommended)'`,
		`    }`,
		`    Write-Log $doneMsg`,
		`    Send-PostInstallLog -Manifest $manifest`,
		`    Send-Progress -Manifest $manifest -State 'completed' -Percent 100 -Step $doneMsg`,
		`    if ($manifest.reboot_after) {`,
		`        Write-Log 'Scheduling Windows reboot in 15 seconds'`,
		`        & (Join-Path $env:SystemRoot 'System32\shutdown.exe') /r /t 15 /c 'LAN Deploy Post-Install complete' | Out-Null`,
		`    }`,
		`    exit 0`,
		`}`,
		``,
		`$errSummary = ($script:Errors -join '; ')`,
		`Write-Log "Post-install finished with errors: $errSummary"`,
		`Send-PostInstallLog -Manifest $manifest`,
		`Send-Progress -Manifest $manifest -State 'failed' -Percent 99 -Step 'Windows Post-Install failed' -ErrMsg $errSummary`,
		`exit 1`,
		``,
	}
	return strings.Join(lines, "\r\n")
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
func PatchOfflineRunOnce(softwareHivePath, valueName, command string) error {
	if strings.TrimSpace(valueName) == "" || strings.HasPrefix(valueName, "!") || strings.ContainsAny(valueName, "\"\\\r\n") {
		return fmt.Errorf("patch offline runonce: invalid value name %q", valueName)
	}
	if strings.TrimSpace(command) == "" || strings.ContainsAny(command, "\r\n") {
		return fmt.Errorf("patch offline runonce: invalid command")
	}
	return mergeOfflineRegHive("patch offline runonce", "SOFTWARE", softwareHivePath, "lan-deploy-runonce-*.reg", GenerateRunOnceRegFile(valueName, command))
}

// InstallSetupCompleteHook installs an idempotent Windows\Setup\Scripts\SetupComplete.cmd hook,
// preserving any pre-existing SetupComplete.cmd in SetupComplete.landeploy.orig.cmd and calling it in a child cmd /c process.
func InstallSetupCompleteHook(winMount string) error {
	return InstallSetupCompleteHookWithTarget(winMount, PostInstallWindowsCmdPath)
}

// InstallSetupCompleteHookWithTarget installs the idempotent SetupComplete.cmd hook pointing to cmdPath.
func InstallSetupCompleteHookWithTarget(winMount, cmdPath string) error {
	if strings.TrimSpace(cmdPath) == "" || strings.ContainsAny(cmdPath, "\"\r\n") {
		return fmt.Errorf("install setupcomplete hook: invalid command path %q", cmdPath)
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
		`call "`+cmdPath+`"`,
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

// StagePostInstallOnWindows writes manifest.json, postinstall.ps1, postinstall.cmd, optional offline NIC drivers,
// and installs the configured first-boot Windows hook (RunOnce or SetupComplete.cmd) onto the mounted Windows partition.
func StagePostInstallOnWindows(winMount string, req PostInstallStageRequest) error {
	if !req.Config.Enabled {
		return nil
	}
	manifestBytes, err := BuildPostInstallManifest(req)
	if err != nil {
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
	if err := os.WriteFile(filepath.Join(stageDir, "postinstall.ps1"), []byte(RenderPostInstallPS1()), 0o644); err != nil {
		return fmt.Errorf("stage post-install: write postinstall.ps1: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "postinstall.cmd"), []byte(RenderPostInstallCmd()), 0o644); err != nil {
		return fmt.Errorf("stage post-install: write postinstall.cmd: %w", err)
	}

	hook := req.Config.Hook
	if hook == "" {
		hook = protocol.PostInstallHookRunOnce
	}
	switch hook {
	case protocol.PostInstallHookSetupComplete:
		return InstallSetupCompleteHook(winMount)
	case protocol.PostInstallHookRunOnce:
		softwarePath, found, err := ResolvePathCaseInsensitive(winMount, "Windows", "System32", "config", "SOFTWARE")
		if err != nil {
			return fmt.Errorf("stage post-install: resolve SOFTWARE hive: %w", err)
		}
		if !found {
			return fmt.Errorf("stage post-install: SOFTWARE hive not found at %s", softwarePath)
		}
		patchFn := req.PatchRunOnceFn
		if patchFn == nil {
			patchFn = PatchOfflineRunOnce
		}
		return patchFn(softwarePath, PostInstallRunOnceValueName, PostInstallWindowsCmdPath)
	default:
		return fmt.Errorf("stage post-install: unsupported hook %q", hook)
	}
}
