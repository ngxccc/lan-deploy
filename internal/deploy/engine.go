package deploy

import (
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/mcast"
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
	Firmware        contract.FirmwareMode
	ProbedDisks     []contract.DiskInfo
}

// DeployEngine abstracts the disk/partition imaging backend (TeraByte imagel, partclone, wimlib).
type DeployEngine interface {
	Name() contract.EngineType
	BuildCommand(binaryPath string, req RestoreRequest) (CommandSpec, error)
}

// StreamingEngine is implemented by imaging engines that consume an unseekable input stream
// directly without staging the image on tmpfs or D:.
type StreamingEngine interface {
	DeployEngine
	BuildStreamCommand(binaryPath string, req RestoreRequest, stream io.Reader) (CommandSpec, error)
}

// GetEngine returns the DeployEngine implementation for the requested engine type.
func GetEngine(t contract.EngineType) (DeployEngine, error) {
	switch t {
	case contract.EngineTeraByte:
		return &TeraByteAdapter{}, nil
	case contract.EnginePartclone:
		return &PartcloneAdapter{}, nil
	case contract.EngineWimlib:
		return &WimlibAdapter{}, nil
	default:
		return nil, fmt.Errorf("unsupported deploy engine: %q", t)
	}
}

var (
	rePercent       = regexp.MustCompile(`(?i)(?:^|[^0-9.])(\d{1,3}(?:\.\d+)?)\s*%`)
	reSpeedRate     = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(GB|GiB|MB|MiB|KB|KiB)\s*/\s*(sec|s|min|m)\b`)
	reNVMeDisk      = regexp.MustCompile(`^nvme(\d+)n(\d+)$`)
	reMMCDisk       = regexp.MustCompile(`^mmcblk(\d+)$`)
	reLetterDsk     = regexp.MustCompile(`^(sd|hd|vd|xvd)([a-z])$`)
	reTBIExplicitID = regexp.MustCompile(`(?i)^id\s*:\s*0x([0-9a-f]{1,2})\b`)
	reTBILeadingID  = regexp.MustCompile(`(?i)^0x([0-9a-f]{1,2})(?:\s+|$)`)
)

type parsedBlockDev struct {
	path     string
	family   string
	majorIdx int
	minorIdx int
}

func parseBlockDevice(diskPath string) (parsedBlockDev, error) {
	base := path.Base(strings.TrimSpace(diskPath))
	if base == "" || base == "." || base == "/" {
		return parsedBlockDev{}, fmt.Errorf("invalid target disk path: %q", diskPath)
	}
	if m := reLetterDsk.FindStringSubmatch(base); len(m) == 3 {
		return parsedBlockDev{
			path:     diskPath,
			family:   m[1],
			majorIdx: int(m[2][0] - 'a'),
		}, nil
	}
	if m := reNVMeDisk.FindStringSubmatch(base); len(m) == 3 {
		ctrl, err1 := strconv.Atoi(m[1])
		ns, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil || ns <= 0 {
			return parsedBlockDev{}, fmt.Errorf("invalid nvme identifier in %q", diskPath)
		}
		return parsedBlockDev{
			path:     diskPath,
			family:   "nvme",
			majorIdx: ctrl,
			minorIdx: ns,
		}, nil
	}
	if m := reMMCDisk.FindStringSubmatch(base); len(m) == 2 {
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			return parsedBlockDev{}, fmt.Errorf("invalid mmcblk index in %q: %w", diskPath, err)
		}
		return parsedBlockDev{
			path:     diskPath,
			family:   "mmcblk",
			majorIdx: idx,
		}, nil
	}
	return parsedBlockDev{}, fmt.Errorf("cannot map Linux disk %q to TeraByte disk ID", diskPath)
}

// ResolveTeraByteDiskID validates and normalizes a Linux block device path for TeraByte Image
// for Linux (`imagel` 4.13+).
//
// `imagel` natively accepts `/dev/<device>` paths in `--d:/dev/<device>@0x<part>` and matches
// them directly against its discovered block device list, avoiding ambiguous `l0`/`l1` index
// guessing on multi-bus machines (e.g. USB `sd*` alongside internal `nvme*`).
func ResolveTeraByteDiskID(targetDisk string, _ []contract.DiskInfo) (string, error) {
	cleaned := path.Clean(strings.TrimSpace(targetDisk))
	if !strings.HasPrefix(cleaned, "/dev/") {
		return "", fmt.Errorf("target disk %q must be a /dev/ block device path", targetDisk)
	}
	if _, err := parseBlockDevice(cleaned); err != nil {
		return "", err
	}
	return cleaned, nil
}

// ParseProgress extracts percentage (0..100) and transfer rate in MB/s from stdout/stderr
// progress lines emitted by TeraByte imagel, partclone, or wimlib-imagex.
func ParseProgress(line string) (percent float64, speedMBps float64, ok bool) {
	pct, ok := parsePercent(line)
	if !ok {
		return 0, 0, false
	}
	return pct, parseSpeedMBps(line), true
}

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

// TeraByteAdapter drives TeraByte Image for Linux (`imagel`) to restore a single-partition
// .tbi image directly into either an MBR partition (e.g. --d:/dev/sda@0x1) or a GPT partition
// (e.g. --d:/dev/nvme0n1@0x3), eliminating manual GPT -> MBR -> GPT conversion.
//
// Flags are verified against IFL 4.13: -r starts restore, --con enables plain console stdout
// (emitting `%3u%%` progress without ncurses TUI and failing fast on unexpected prompts),
// --uy answers every prompt, -o skips overwrite confirmation, --rb:0 stops IFL from rebooting
// before the agent patches BCD, -x expands the restored NTFS to fill larger target partitions,
// and --cd compacts NTFS data when AllowScaleDown is enabled for smaller target partitions.
// --rft is deliberately absent: it restores the first track and would overwrite the
// partition table the agent has just created.
type TeraByteAdapter struct{}

func (a *TeraByteAdapter) Name() contract.EngineType {
	return contract.EngineTeraByte
}

func (a *TeraByteAdapter) BuildCommand(binaryPath string, req RestoreRequest) (CommandSpec, error) {
	if strings.TrimSpace(req.ImagePath) == "" {
		return CommandSpec{}, fmt.Errorf("terabyte: image path is required")
	}
	if strings.TrimSpace(req.TargetDisk) == "" {
		return CommandSpec{}, fmt.Errorf("terabyte: target disk is required")
	}
	if req.TargetPartIndex <= 0 {
		return CommandSpec{}, fmt.Errorf("terabyte: target partition index must be >= 1, got %d", req.TargetPartIndex)
	}

	tbDisk, err := ResolveTeraByteDiskID(req.TargetDisk, req.ProbedDisks)
	if err != nil {
		return CommandSpec{}, fmt.Errorf("terabyte: %w", err)
	}

	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		bin = "imagel"
	}

	partID := strings.TrimSpace(req.ImagePartID)
	destArg := fmt.Sprintf("--d:%s@0x%x", tbDisk, req.TargetPartIndex)
	if strings.EqualFold(partID, "all") {
		destArg = fmt.Sprintf("--d:%s", tbDisk)
		partID = ""
	}

	args := []string{
		"-r",
		"--con",
		"--uy",
		"-o",
		"--rb:0",
		fmt.Sprintf("--f:%s", req.ImagePath),
		destArg,
	}
	if partID != "" {
		args = append(args, fmt.Sprintf("--sp:%s", partID))
	}
	args = append(args, "-x")
	if req.AllowScaleDown {
		args = append(args, "--cd")
	}
	return CommandSpec{Name: bin, Args: args}, nil
}

// ParseTeraByteImagePartitions extracts partition entries from `imagel --L --ALL --F:<tbi>` output.
// It matches hex IDs (0x01 / 0x1 / etc.) along with any descriptive line text so callers can present
// a picker when an archive contains more than one partition.
func ParseTeraByteImagePartitions(output string) []contract.TBIImagePartition {
	seen := make(map[string]bool)
	var parts []contract.TBIImagePartition
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		// Ignore evaluation/banner/error lines.
		if strings.Contains(lower, "evaluation") ||
			strings.Contains(lower, "license") ||
			strings.Contains(lower, "press enter") ||
			strings.Contains(lower, "error code") ||
			strings.Contains(lower, "invalid parameter") ||
			strings.Contains(lower, "terabyteinc.com") {
			continue
		}
		m := reTBIExplicitID.FindStringSubmatch(line)
		if len(m) < 2 {
			m = reTBILeadingID.FindStringSubmatch(line)
		}
		if len(m) < 2 {
			continue
		}
		idNum := strings.TrimLeft(strings.ToLower(m[1]), "0")
		if idNum == "" {
			idNum = "0"
		}
		if idNum == "0" {
			continue
		}
		normID := "0x" + idNum
		if seen[normID] {
			continue
		}
		seen[normID] = true
		parts = append(parts, contract.TBIImagePartition{
			ID:      normID,
			Label:   line,
			RawLine: line,
		})
	}
	return parts
}

// PartcloneAdapter restores `.img.zst` or `.partclone` images into a target NTFS partition
// via a shell-free os/exec pipeline (`zstd -dc <img.zst> | partclone.ntfs -r -s - -o <part>`).
type PartcloneAdapter struct{}

func (a *PartcloneAdapter) Name() contract.EngineType {
	return contract.EnginePartclone
}

func (a *PartcloneAdapter) BuildCommand(binaryPath string, req RestoreRequest) (CommandSpec, error) {
	if strings.TrimSpace(req.ImagePath) == "" {
		return CommandSpec{}, fmt.Errorf("partclone: image path is required")
	}
	if strings.TrimSpace(req.TargetPartPath) == "" {
		return CommandSpec{}, fmt.Errorf("partclone: target partition path is required")
	}

	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		bin = "partclone.ntfs"
	}

	lower := strings.ToLower(req.ImagePath)
	if strings.HasSuffix(lower, ".zst") || strings.HasSuffix(lower, ".zstd") {
		return CommandSpec{
			Name: bin,
			Args: []string{"-r", "-s", "-", "-o", req.TargetPartPath},
			PipeFrom: &CommandSpec{
				Name: "zstd",
				Args: []string{"-dc", req.ImagePath},
			},
		}, nil
	}

	return CommandSpec{
		Name: bin,
		Args: []string{"-r", "-s", req.ImagePath, "-o", req.TargetPartPath},
	}, nil
}

// BuildStreamCommand constructs a shell-free os/exec pipeline that reads an HTTP/in-memory
// image stream directly into `[zstd -dc |] partclone.ntfs -r -s - -o <part>` with zero disk staging.
func (a *PartcloneAdapter) BuildStreamCommand(binaryPath string, req RestoreRequest, stream io.Reader) (CommandSpec, error) {
	if stream == nil {
		return CommandSpec{}, fmt.Errorf("partclone stream: input reader is required")
	}
	if strings.TrimSpace(req.TargetPartPath) == "" {
		return CommandSpec{}, fmt.Errorf("partclone stream: target partition path is required")
	}

	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		bin = "partclone.ntfs"
	}

	lower := strings.ToLower(strings.TrimSpace(req.ImagePath))
	if strings.HasSuffix(lower, ".zst") || strings.HasSuffix(lower, ".zstd") {
		return CommandSpec{
			Name: bin,
			Args: []string{"-r", "-s", "-", "-o", req.TargetPartPath},
			PipeFrom: &CommandSpec{
				Name:        "zstd",
				Args:        []string{"-dc"},
				StdinReader: stream,
			},
		}, nil
	}

	return CommandSpec{
		Name:        bin,
		Args:        []string{"-r", "-s", "-", "-o", req.TargetPartPath},
		StdinReader: stream,
	}, nil
}

// WimlibAdapter applies a Windows `.wim` or `.esd` image directly onto a target NTFS partition
// using `wimlib-imagex apply <wim> <index> <part>`.
type WimlibAdapter struct{}

func (a *WimlibAdapter) Name() contract.EngineType {
	return contract.EngineWimlib
}

func (a *WimlibAdapter) BuildCommand(binaryPath string, req RestoreRequest) (CommandSpec, error) {
	if strings.TrimSpace(req.ImagePath) == "" {
		return CommandSpec{}, fmt.Errorf("wimlib: image path is required")
	}
	if strings.TrimSpace(req.TargetPartPath) == "" {
		return CommandSpec{}, fmt.Errorf("wimlib: target partition path is required")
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

	return CommandSpec{
		Name: bin,
		Args: []string{"apply", req.ImagePath, imageIndex, req.TargetPartPath},
	}, nil
}

// ValidateMulticastBitrate validates an optional native multicast rate cap (e.g. "80m", "800m", "100000k").
func ValidateMulticastBitrate(rate string) error {
	return mcast.ValidateBitrate(rate)
}
