package imager

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// WindowsVolumeCandidate represents a discovered NTFS volume that may contain Windows.
type WindowsVolumeCandidate struct {
	DriveLetter     string
	RootPath        string
	Label           string
	FileSystem      string
	TotalBytes      uint64
	FreeBytes       uint64
	IsWinPE         bool
	HasKernel       bool
	BitLockerLocked bool
	HibernatedDirty bool
	ProductName     string
}

// CaptureOptions configures offline Windows WIM capture via DISM (WinPE/Windows).
type CaptureOptions struct {
	Source        string
	Output        string
	Name          string
	Description   string
	Compression   string
	ConfigFile    string
	ExtraExcludes []string
	Verify        bool
	DryRun        bool
}

// CaptureDeps abstracts volume discovery, file writing, and streaming command execution.
type CaptureDeps interface {
	DiscoverVolumes(ctx context.Context) ([]WindowsVolumeCandidate, error)
	WriteFile(path string, data []byte, perm os.FileMode) error
	RemoveFile(path string) error
	TempDir() string
	RunCommandStreaming(ctx context.Context, stdout, stderr io.Writer, name string, args ...string) error
}

// NormalizeCompression maps user-facing compression names (xpress, lzx, lzms) to DISM flags.
func NormalizeCompression(raw string) (normalized string, dismArg string, err error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "lzx", "max":
		return "lzx", "max", nil
	case "xpress", "fast":
		return "xpress", "fast", nil
	case "lzms", "recovery", "solid", "esd":
		return "lzms", "recovery", nil
	case "none":
		return "none", "none", nil
	default:
		return "", "", fmt.Errorf("unsupported compression %q (expected xpress, lzx, lzms, or none)", raw)
	}
}

// SelectWindowsSource resolves the Windows partition to capture with strict fail-fast rules.
// It auto-selects ONLY when exactly one clean Windows NTFS volume is found.
func SelectWindowsSource(candidates []WindowsVolumeCandidate, explicitSource string) (WindowsVolumeCandidate, error) {
	explicit := normalizeDriveRoot(explicitSource)
	if explicit != "" {
		for _, c := range candidates {
			if normalizeDriveRoot(c.RootPath) == explicit || normalizeDriveRoot(c.DriveLetter) == explicit {
				if err := validateVolumeForCapture(c); err != nil {
					return WindowsVolumeCandidate{}, err
				}
				return c, nil
			}
		}
		return WindowsVolumeCandidate{}, fmt.Errorf("requested source %q not found among discovered NTFS volumes", explicitSource)
	}

	var matches []WindowsVolumeCandidate
	for _, c := range candidates {
		if c.IsWinPE {
			continue
		}
		if c.HasKernel || c.BitLockerLocked {
			matches = append(matches, c)
		}
	}

	if len(matches) == 0 {
		return WindowsVolumeCandidate{}, fmt.Errorf("no Windows installation found (missing Windows\\System32\\ntoskrnl.exe); pass --source <drive> explicitly")
	}

	if len(matches) > 1 {
		var lines []string
		for _, m := range matches {
			status := "clean"
			if m.BitLockerLocked {
				status = "BitLocker locked"
			} else if m.HibernatedDirty {
				status = "hibernated/dirty"
			}
			label := m.Label
			if label == "" {
				label = "(no label)"
			}
			ver := m.ProductName
			if ver == "" {
				ver = "Windows"
			}
			lines = append(lines, fmt.Sprintf("  - %s [%s] %.1f GB (%s, %s)",
				m.RootPath, label, float64(m.TotalBytes)/(1024*1024*1024), ver, status))
		}
		return WindowsVolumeCandidate{}, fmt.Errorf(
			"multiple Windows candidate volumes found; specify --source explicitly:\n%s",
			strings.Join(lines, "\n"),
		)
	}

	chosen := matches[0]
	if err := validateVolumeForCapture(chosen); err != nil {
		return WindowsVolumeCandidate{}, err
	}
	return chosen, nil
}

func validateVolumeForCapture(c WindowsVolumeCandidate) error {
	if c.BitLockerLocked {
		return fmt.Errorf("volume %s is BitLocker-locked; unlock or decrypt it before capturing", c.RootPath)
	}
	if !c.HasKernel {
		return fmt.Errorf("volume %s does not contain Windows\\System32\\ntoskrnl.exe", c.RootPath)
	}
	if c.HibernatedDirty {
		return fmt.Errorf("volume %s has hiberfil.sys (Fast Startup / hibernated NTFS); boot Windows and run 'lan-deploy.exe prep-image' or 'powercfg /h off && shutdown /s /t 0' first", c.RootPath)
	}
	return nil
}

func normalizeDriveRoot(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "/", `\`)
	if len(s) == 1 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) {
		return strings.ToUpper(s) + `:\`
	}
	if len(s) == 2 && s[1] == ':' {
		return strings.ToUpper(s) + `\`
	}
	if len(s) >= 3 && s[1] == ':' && s[2] == '\\' {
		return strings.ToUpper(s[:2]) + `\`
	}
	return strings.TrimRight(s, `\`)
}

// DefaultWimScriptINI returns a DISM-compatible wimscript.ini exclusion list.
func DefaultWimScriptINI(extraExcludes []string) string {
	excludes := []string{
		`\pagefile.sys`,
		`\hiberfil.sys`,
		`\swapfile.sys`,
		`\$ntfs.log`,
		`\$Recycle.Bin\*`,
		`\System Volume Information\*`,
		`\Windows\CSC\*`,
		`\Windows\Temp\*`,
		`\Windows\Prefetch\*`,
		`\Windows\SoftwareDistribution\Download\*`,
		`\Windows\Logs\WindowsUpdate`,
		`\ProgramData\USOShared\Logs`,
		`\ProgramData\LanDeploy\*`,
		`\Recovery\*`,
	}
	for _, ex := range extraExcludes {
		ex = strings.TrimSpace(ex)
		if ex != "" {
			excludes = append(excludes, ex)
		}
	}

	var b strings.Builder
	b.WriteString("[ExclusionList]\r\n")
	for _, ex := range excludes {
		b.WriteString(ex)
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n[CompressionExclusionList]\r\n")
	for _, ext := range []string{"*.mp3", "*.zip", "*.cab", "*.wim", "*.esd"} {
		b.WriteString(ext)
		b.WriteString("\r\n")
	}
	return b.String()
}

// RunCaptureWIM discovers/validates the Windows source volume, writes a wimscript.ini
// exclusion file if needed, and executes `dism.exe /Capture-Image`.
func RunCaptureWIM(ctx context.Context, opts CaptureOptions, deps CaptureDeps, stdout, stderr io.Writer) (WindowsVolumeCandidate, error) {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	outPath := strings.TrimSpace(opts.Output)
	if outPath == "" {
		return WindowsVolumeCandidate{}, fmt.Errorf("--output <path.wim> is required")
	}

	normComp, dismComp, err := NormalizeCompression(opts.Compression)
	if err != nil {
		return WindowsVolumeCandidate{}, err
	}

	candidates, err := deps.DiscoverVolumes(ctx)
	if err != nil {
		return WindowsVolumeCandidate{}, fmt.Errorf("discover Windows volumes: %w", err)
	}
	chosen, err := SelectWindowsSource(candidates, opts.Source)
	if err != nil {
		return WindowsVolumeCandidate{}, err
	}

	imgName := strings.TrimSpace(opts.Name)
	if imgName == "" {
		if chosen.ProductName != "" {
			imgName = chosen.ProductName
		} else {
			imgName = "Windows"
		}
	}

	configPath := strings.TrimSpace(opts.ConfigFile)
	tempConfig := false
	if configPath == "" {
		configPath = filepath.Join(deps.TempDir(), "lan-deploy-wimscript.ini")
		tempConfig = true
		if !opts.DryRun {
			if err := deps.WriteFile(configPath, []byte(DefaultWimScriptINI(opts.ExtraExcludes)), 0o644); err != nil {
				return chosen, fmt.Errorf("write temporary wimscript.ini: %w", err)
			}
			defer func() { _ = deps.RemoveFile(configPath) }()
		}
	}

	args := []string{
		"/Capture-Image",
		"/ImageFile:" + outPath,
		"/CaptureDir:" + chosen.RootPath,
		"/Name:" + imgName,
		"/Compress:" + dismComp,
		"/ConfigFile:" + configPath,
	}
	if strings.TrimSpace(opts.Description) != "" {
		args = append(args, "/Description:"+strings.TrimSpace(opts.Description))
	}
	if opts.Verify {
		args = append(args, "/CheckIntegrity", "/Verify")
	}

	_, _ = fmt.Fprintf(stdout, "[capture-wim] Source: %s (compression=%s, config=%s)\n", chosen.RootPath, normComp, configPath)
	_, _ = fmt.Fprintf(stdout, "[capture-wim] Output: %s\n", outPath)

	if opts.DryRun {
		_, _ = fmt.Fprintf(stdout, "[capture-wim] [dry-run] dism.exe %s\n", strings.Join(args, " "))
		if tempConfig {
			_, _ = fmt.Fprintf(stdout, "[capture-wim] [dry-run] generated wimscript.ini:\n%s", DefaultWimScriptINI(opts.ExtraExcludes))
		}
		return chosen, nil
	}

	if err := deps.RunCommandStreaming(ctx, stdout, stderr, "dism.exe", args...); err != nil {
		return chosen, fmt.Errorf("dism capture failed: %w", err)
	}
	_, _ = fmt.Fprintf(stdout, "[capture-wim] Capture completed successfully: %s\n", outPath)
	return chosen, nil
}
