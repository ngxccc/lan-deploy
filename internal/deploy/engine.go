package deploy

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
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
	ProbedDisks     []protocol.DiskInfo
}

// DeployEngine abstracts the disk/partition imaging backend (TeraByte imagel, partclone, wimlib).
type DeployEngine interface {
	Name() protocol.EngineType
	BuildCommand(binaryPath string, req RestoreRequest) (CommandSpec, error)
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
	reNVMeDisk  = regexp.MustCompile(`^nvme(\d+)n(\d+)$`)
	reMMCDisk   = regexp.MustCompile(`^mmcblk(\d+)$`)
	reLetterDsk = regexp.MustCompile(`^(sd|hd|vd|xvd)([a-z])$`)
)

type parsedBlockDev struct {
	path      string
	family    string
	majorIdx  int
	minorIdx  int
	removable bool
}

func parseBlockDevice(diskPath string, removable bool) (parsedBlockDev, error) {
	base := filepath.Base(strings.TrimSpace(diskPath))
	if base == "" || base == "." || base == "/" {
		return parsedBlockDev{}, fmt.Errorf("invalid target disk path: %q", diskPath)
	}
	if m := reLetterDsk.FindStringSubmatch(base); len(m) == 3 {
		return parsedBlockDev{
			path:      diskPath,
			family:    m[1],
			majorIdx:  int(m[2][0] - 'a'),
			removable: removable,
		}, nil
	}
	if m := reNVMeDisk.FindStringSubmatch(base); len(m) == 3 {
		ctrl, err1 := strconv.Atoi(m[1])
		ns, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil || ns <= 0 {
			return parsedBlockDev{}, fmt.Errorf("invalid nvme identifier in %q", diskPath)
		}
		return parsedBlockDev{
			path:      diskPath,
			family:    "nvme",
			majorIdx:  ctrl,
			minorIdx:  ns,
			removable: removable,
		}, nil
	}
	if m := reMMCDisk.FindStringSubmatch(base); len(m) == 2 {
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			return parsedBlockDev{}, fmt.Errorf("invalid mmcblk index in %q: %w", diskPath, err)
		}
		return parsedBlockDev{
			path:      diskPath,
			family:    "mmcblk",
			majorIdx:  idx,
			removable: removable,
		}, nil
	}
	return parsedBlockDev{}, fmt.Errorf("cannot map Linux disk %q to TeraByte disk ID", diskPath)
}

// ResolveTeraByteDiskID maps a Linux block device path to a TeraByte Image for Linux (`imagel`)
// disk index token (e.g. l0, l1).
//
// Multi-Bus Guard: When probedDisks contains internal disks across more than one Linux bus family
// (e.g. SATA /dev/sda alongside NVMe /dev/nvme0n1), `imagel`'s cross-bus l0/l1 numbering cannot be
// inferred safely without live discovery, so this function fails closed to prevent wiping the wrong drive.
// On a single bus family, all probed disks in that family (including removable USB sd* devices) are
// ordered deterministically so an internal /dev/sdb behind a USB /dev/sda resolves to l1 rather than l0.
func ResolveTeraByteDiskID(targetDisk string, probedDisks []protocol.DiskInfo) (string, error) {
	target, err := parseBlockDevice(targetDisk, false)
	if err != nil {
		return "", err
	}

	if len(probedDisks) == 0 {
		if target.family == "nvme" && target.minorIdx > 1 {
			return "", fmt.Errorf("ambiguous nvme namespace %q without full probed disk list", targetDisk)
		}
		return fmt.Sprintf("l%d", target.majorIdx), nil
	}

	internalFamilies := map[string]bool{target.family: true}
	var sameFamily []parsedBlockDev
	seenPaths := make(map[string]bool)

	for _, d := range probedDisks {
		if seenPaths[d.Path] {
			continue
		}
		seenPaths[d.Path] = true

		isRem := d.Removable || strings.EqualFold(strings.TrimSpace(d.Transport), "usb")
		parsed, pErr := parseBlockDevice(d.Path, isRem)
		if pErr != nil {
			continue
		}
		if !isRem {
			internalFamilies[parsed.family] = true
		}
		if parsed.family == target.family {
			sameFamily = append(sameFamily, parsed)
		}
	}

	if len(internalFamilies) > 1 {
		fams := make([]string, 0, len(internalFamilies))
		for fam := range internalFamilies {
			fams = append(fams, fam)
		}
		sort.Strings(fams)
		return "", fmt.Errorf("refusing ambiguous TeraByte l<idx> mapping for %s across mixed internal disk buses (%s): disconnect secondary bus or use partclone/wimlib",
			targetDisk, strings.Join(fams, "+"))
	}

	if !seenPaths[targetDisk] {
		sameFamily = append(sameFamily, target)
	}

	sort.Slice(sameFamily, func(i, j int) bool {
		if sameFamily[i].majorIdx != sameFamily[j].majorIdx {
			return sameFamily[i].majorIdx < sameFamily[j].majorIdx
		}
		if sameFamily[i].minorIdx != sameFamily[j].minorIdx {
			return sameFamily[i].minorIdx < sameFamily[j].minorIdx
		}
		return sameFamily[i].path < sameFamily[j].path
	})

	for idx, d := range sameFamily {
		if d.path == targetDisk {
			return fmt.Sprintf("l%d", idx), nil
		}
	}
	return "", fmt.Errorf("target disk %q not resolved within bus family %s", targetDisk, target.family)
}

// parseProgressLine extracts percentage and transfer speed (MB/s) from imaging engine output.
func parseProgressLine(line string) (float64, float64, bool) {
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
// .tbi image directly into either an MBR partition (e.g. --d:l0@0x1) or a GPT partition
// (e.g. --d:l0@0x3), eliminating manual GPT -> MBR -> GPT conversion.
type TeraByteAdapter struct{}

func (a *TeraByteAdapter) Name() protocol.EngineType {
	return protocol.EngineTeraByte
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
	return CommandSpec{Name: bin, Args: args}, nil
}

func (a *TeraByteAdapter) ParseProgress(line string) (float64, float64, bool) {
	return parseProgressLine(line)
}

// PartcloneAdapter restores `.img.zst` or `.partclone` images into a target NTFS partition
// via a shell-free os/exec pipeline (`zstd -dc <img.zst> | partclone.ntfs -r -s - -o <part>`).
type PartcloneAdapter struct{}

func (a *PartcloneAdapter) Name() protocol.EngineType {
	return protocol.EnginePartclone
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

func (a *PartcloneAdapter) ParseProgress(line string) (float64, float64, bool) {
	return parseProgressLine(line)
}

// WimlibAdapter applies a Windows `.wim` image directly onto a target NTFS partition
// using `wimlib-imagex apply <wim> <index> <part>`.
type WimlibAdapter struct{}

func (a *WimlibAdapter) Name() protocol.EngineType {
	return protocol.EngineWimlib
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

func (a *WimlibAdapter) ParseProgress(line string) (float64, float64, bool) {
	return parseProgressLine(line)
}
