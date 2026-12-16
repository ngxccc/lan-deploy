package deploy

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"lan-deploy/internal/protocol"
)

// RestoreRequest holds all parameters required by a DeployEngine to restore an image
// into a target disk/partition.
type RestoreRequest struct {
	ImagePath       string
	TargetDisk      string
	TargetPartPath  string
	TargetPartIndex int
	ImagePartID     string
	AllowScaleDown  bool
	Firmware        protocol.FirmwareMode
}

// DeployEngine abstracts the disk/partition imaging backend (TeraByte imagel, partclone, wimlib).
type DeployEngine interface {
	Name() protocol.EngineType
	BuildCommand(binaryPath string, req RestoreRequest) (string, []string, error)
	ParseProgress(line string) (percent float64, speedMBps float64, ok bool)
}

// GetEngine returns the DeployEngine implementation for the requested engine type.
func GetEngine(t protocol.EngineType) (DeployEngine, error) {
	switch t {
	case protocol.EngineTeraByte:
		return &TeraByteAdapter{}, nil
	case protocol.EnginePartclone:
		return &PartcloneAdapter{}, nil
	case protocol.EngineWimlib:
		return &WimlibAdapter{}, nil
	default:
		return nil, fmt.Errorf("unsupported deploy engine: %q", t)
	}
}

var (
	rePercent   = regexp.MustCompile(`(?i)(?:^|[^0-9.])(\d{1,3}(?:\.\d+)?)\s*%`)
	reSpeedRate = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(GB|GiB|MB|MiB|KB|KiB)\s*/\s*(sec|s|min|m)\b`)
	reNVMeDisk  = regexp.MustCompile(`^nvme(\d+)n\d+$`)
	reMMCDisk   = regexp.MustCompile(`^mmcblk(\d+)$`)
	reLetterDsk = regexp.MustCompile(`^(?:sd|hd|vd|xvd)([a-z])$`)
	reSafeShell = regexp.MustCompile(`^[A-Za-z0-9._/\-]+$`)
)

// LinuxDiskToTeraByteID maps a Linux block device path (e.g. /dev/sda, /dev/sdb, /dev/nvme0n1)
// to a TeraByte Image for Linux (imagel) disk index token (e.g. l0, l1).
func LinuxDiskToTeraByteID(diskPath string) (string, error) {
	base := filepath.Base(strings.TrimSpace(diskPath))
	if base == "" || base == "." || base == "/" {
		return "", fmt.Errorf("invalid target disk path: %q", diskPath)
	}

	if m := reLetterDsk.FindStringSubmatch(base); len(m) == 2 {
		idx := int(m[1][0] - 'a')
		return fmt.Sprintf("l%d", idx), nil
	}
	if m := reNVMeDisk.FindStringSubmatch(base); len(m) == 2 {
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			return "", fmt.Errorf("invalid nvme index in %q: %w", diskPath, err)
		}
		return fmt.Sprintf("l%d", idx), nil
	}
	if m := reMMCDisk.FindStringSubmatch(base); len(m) == 2 {
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			return "", fmt.Errorf("invalid mmcblk index in %q: %w", diskPath, err)
		}
		return fmt.Sprintf("l%d", idx), nil
	}

	return "", fmt.Errorf("cannot map Linux disk %q to TeraByte disk ID", diskPath)
}

// parseSpeedMBps extracts a transfer rate from a progress line and normalizes it to MB/s.
func parseSpeedMBps(line string) float64 {
	m := reSpeedRate.FindStringSubmatch(line)
	if len(m) != 4 {
		return 0
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val < 0 {
		return 0
	}
	unit := strings.ToLower(m[2])
	per := strings.ToLower(m[3])

	var mb float64
	switch unit {
	case "gb", "gib":
		mb = val * 1024.0
	case "mb", "mib":
		mb = val
	case "kb", "kib":
		mb = val / 1024.0
	default:
		return 0
	}

	switch per {
	case "s", "sec":
		return mb
	case "m", "min":
		return mb / 60.0
	default:
		return 0
	}
}

func parsePercent(line string) (float64, bool) {
	m := rePercent.FindStringSubmatch(line)
	if len(m) != 2 {
		return 0, false
	}
	pct, err := strconv.ParseFloat(m[1], 64)
	if err != nil || pct < 0 || pct > 100 {
		return 0, false
	}
	return pct, true
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellToken(s string) string {
	if reSafeShell.MatchString(s) {
		return s
	}
	return shellQuote(s)
}

// TeraByteAdapter drives TeraByte Image for Linux (`imagel`) to restore a single-partition
// .tbi image directly into either an MBR partition (e.g. --d:l0@0x1) or a GPT partition
// (e.g. --d:l0@0x3), eliminating manual GPT -> MBR -> GPT conversion.
type TeraByteAdapter struct{}

func (a *TeraByteAdapter) Name() protocol.EngineType {
	return protocol.EngineTeraByte
}

func (a *TeraByteAdapter) BuildCommand(binaryPath string, req RestoreRequest) (string, []string, error) {
	if strings.TrimSpace(req.ImagePath) == "" {
		return "", nil, fmt.Errorf("terabyte: image path is required")
	}
	if strings.TrimSpace(req.TargetDisk) == "" {
		return "", nil, fmt.Errorf("terabyte: target disk is required")
	}
	if req.TargetPartIndex <= 0 {
		return "", nil, fmt.Errorf("terabyte: target partition index must be >= 1, got %d", req.TargetPartIndex)
	}

	tbDisk, err := LinuxDiskToTeraByteID(req.TargetDisk)
	if err != nil {
		return "", nil, fmt.Errorf("terabyte: %w", err)
	}

	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		bin = "imagel"
	}

	partID := strings.TrimSpace(req.ImagePartID)
	if partID == "" {
		partID = "0x1"
	}

	args := []string{
		"-r",
		"-uy",
		fmt.Sprintf("--f:%s", req.ImagePath),
		fmt.Sprintf("--d:%s@0x%x", tbDisk, req.TargetPartIndex),
		fmt.Sprintf("--sp:%s", partID),
	}
	if req.AllowScaleDown {
		args = append(args, "--rft")
	}
	return bin, args, nil
}

func (a *TeraByteAdapter) ParseProgress(line string) (float64, float64, bool) {
	pct, ok := parsePercent(line)
	if !ok {
		return 0, 0, false
	}
	return pct, parseSpeedMBps(line), true
}

// PartcloneAdapter restores `.img.zst` or `.partclone` images into a target NTFS partition
// via `zstd -dc | partclone.ntfs -r -s - -o <part>` (or directly for uncompressed images).
type PartcloneAdapter struct{}

func (a *PartcloneAdapter) Name() protocol.EngineType {
	return protocol.EnginePartclone
}

func (a *PartcloneAdapter) BuildCommand(binaryPath string, req RestoreRequest) (string, []string, error) {
	if strings.TrimSpace(req.ImagePath) == "" {
		return "", nil, fmt.Errorf("partclone: image path is required")
	}
	if strings.TrimSpace(req.TargetPartPath) == "" {
		return "", nil, fmt.Errorf("partclone: target partition path is required")
	}

	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		bin = "partclone.ntfs"
	}

	lower := strings.ToLower(req.ImagePath)
	if strings.HasSuffix(lower, ".zst") || strings.HasSuffix(lower, ".zstd") {
		pipeline := fmt.Sprintf("zstd -dc %s | %s -r -s - -o %s",
			shellQuote(req.ImagePath),
			shellToken(bin),
			shellQuote(req.TargetPartPath),
		)
		return "sh", []string{"-c", pipeline}, nil
	}

	args := []string{"-r", "-s", req.ImagePath, "-o", req.TargetPartPath}
	return bin, args, nil
}

func (a *PartcloneAdapter) ParseProgress(line string) (float64, float64, bool) {
	pct, ok := parsePercent(line)
	if !ok {
		return 0, 0, false
	}
	return pct, parseSpeedMBps(line), true
}

// WimlibAdapter applies a Windows `.wim` image directly onto a target NTFS partition
// using `wimlib-imagex apply <wim> <index> <part>`.
type WimlibAdapter struct{}

func (a *WimlibAdapter) Name() protocol.EngineType {
	return protocol.EngineWimlib
}

func (a *WimlibAdapter) BuildCommand(binaryPath string, req RestoreRequest) (string, []string, error) {
	if strings.TrimSpace(req.ImagePath) == "" {
		return "", nil, fmt.Errorf("wimlib: image path is required")
	}
	if strings.TrimSpace(req.TargetPartPath) == "" {
		return "", nil, fmt.Errorf("wimlib: target partition path is required")
	}

	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		bin = "wimlib-imagex"
	}

	imageIndex := "1"
	if id := strings.TrimSpace(req.ImagePartID); id != "" {
		if n, err := strconv.Atoi(id); err == nil && n > 0 {
			imageIndex = strconv.Itoa(n)
		}
	}

	args := []string{"apply", req.ImagePath, imageIndex, req.TargetPartPath}
	return bin, args, nil
}

func (a *WimlibAdapter) ParseProgress(line string) (float64, float64, bool) {
	pct, ok := parsePercent(line)
	if !ok {
		return 0, 0, false
	}
	return pct, parseSpeedMBps(line), true
}
