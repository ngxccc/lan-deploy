package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
	"lan-deploy/internal/imager"
)

// ParseModeFromCmdline extracts lan_mode=<deploy|capture> from /proc/cmdline.
// Defaults to contract.AgentModeDeploy when absent or unrecognized.
func ParseModeFromCmdline(cmdline string) contract.AgentMode {
	for _, tok := range strings.Fields(cmdline) {
		if strings.HasPrefix(tok, "lan_mode=") {
			val := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(tok, "lan_mode=")))
			if val == string(contract.AgentModeCapture) {
				return contract.AgentModeCapture
			}
		}
	}
	return contract.AgentModeDeploy
}

// LinuxPartitionCandidate describes a block partition discovered by lsblk on the Linux PXE agent.
type LinuxPartitionCandidate struct {
	Path       string
	FSType     string
	Size       string
	Label      string
	HasKernel  bool
	BitLocker  bool
	Hibernated bool
}

// ParseLSBLKPairs parses `lsblk -P -o NAME,PATH,FSTYPE,SIZE,LABEL` output into partition candidates.
func ParseLSBLKPairs(output string) []LinuxPartitionCandidate {
	var out []LinuxPartitionCandidate
	for _, line := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		kv := parseKeyValueQuotedLine(line)
		p := strings.TrimSpace(kv["PATH"])
		if p == "" {
			continue
		}
		fs := strings.TrimSpace(kv["FSTYPE"])
		cand := LinuxPartitionCandidate{
			Path:      p,
			FSType:    fs,
			Size:      strings.TrimSpace(kv["SIZE"]),
			Label:     strings.TrimSpace(kv["LABEL"]),
			BitLocker: strings.EqualFold(fs, "BitLocker"),
		}
		out = append(out, cand)
	}
	return out
}

func parseKeyValueQuotedLine(line string) map[string]string {
	res := make(map[string]string)
	i := 0
	n := len(line)
	for i < n {
		for i < n && line[i] == ' ' {
			i++
		}
		if i >= n {
			break
		}
		eq := strings.IndexByte(line[i:], '=')
		if eq <= 0 {
			break
		}
		key := line[i : i+eq]
		i += eq + 1
		if i >= n {
			break
		}
		if line[i] == '"' {
			i++
			start := i
			for i < n && line[i] != '"' {
				i++
			}
			res[key] = line[start:i]
			if i < n {
				i++
			}
		} else {
			start := i
			for i < n && line[i] != ' ' {
				i++
			}
			res[key] = line[start:i]
		}
	}
	return res
}

// SelectLinuxWindowsPartition enforces strict fail-fast rules when choosing a Linux block partition to capture.
func SelectLinuxWindowsPartition(candidates []LinuxPartitionCandidate, explicitPart string) (LinuxPartitionCandidate, error) {
	explicit := strings.TrimSpace(explicitPart)
	if explicit != "" {
		for _, c := range candidates {
			if c.Path == explicit {
				if err := validateLinuxPartition(c); err != nil {
					return LinuxPartitionCandidate{}, err
				}
				return c, nil
			}
		}
		return LinuxPartitionCandidate{}, fmt.Errorf("requested source partition %q not found", explicit)
	}

	var matches []LinuxPartitionCandidate
	for _, c := range candidates {
		if c.HasKernel || c.BitLocker {
			matches = append(matches, c)
		}
	}

	if len(matches) == 0 {
		return LinuxPartitionCandidate{}, fmt.Errorf("no Windows NTFS partition found (missing Windows/System32/ntoskrnl.exe); specify source_partition explicitly")
	}
	if len(matches) > 1 {
		var lines []string
		for _, m := range matches {
			status := "clean"
			if m.BitLocker {
				status = "BitLocker locked"
			} else if m.Hibernated {
				status = "hibernated/dirty"
			}
			lines = append(lines, fmt.Sprintf("  - %s [%s] %s (%s)", m.Path, m.Label, m.Size, status))
		}
		return LinuxPartitionCandidate{}, fmt.Errorf("multiple Windows partitions detected; specify source_partition explicitly:\n%s", strings.Join(lines, "\n"))
	}

	chosen := matches[0]
	if err := validateLinuxPartition(chosen); err != nil {
		return LinuxPartitionCandidate{}, err
	}
	return chosen, nil
}

func validateLinuxPartition(c LinuxPartitionCandidate) error {
	if c.BitLocker {
		return fmt.Errorf("partition %s is BitLocker-encrypted; decrypt Windows before capturing", c.Path)
	}
	if !c.HasKernel {
		return fmt.Errorf("partition %s does not contain Windows/System32/ntoskrnl.exe", c.Path)
	}
	if c.Hibernated {
		return fmt.Errorf("partition %s has hiberfil.sys (Fast Startup / hibernated NTFS); boot Windows and run 'lan-deploy.exe prep-image' or 'powercfg /h off && shutdown /s /t 0' first", c.Path)
	}
	return nil
}

func hasPathCaseInsensitive(root string, segments ...string) bool {
	_, exists, err := deploy.ResolvePathCaseInsensitive(root, segments...)
	return err == nil && exists
}

func toContractCapturePartitions(cands []LinuxPartitionCandidate) []contract.CapturePartition {
	if len(cands) == 0 {
		return nil
	}
	out := make([]contract.CapturePartition, 0, len(cands))
	for _, c := range cands {
		if !c.HasKernel && !c.BitLocker && !strings.EqualFold(c.FSType, "ntfs") {
			continue
		}
		out = append(out, contract.CapturePartition{
			Path:       c.Path,
			FSType:     c.FSType,
			Size:       c.Size,
			Label:      c.Label,
			HasKernel:  c.HasKernel,
			BitLocker:  c.BitLocker,
			Hibernated: c.Hibernated,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (r *AgentRunner) probeCapturePartitions(ctx context.Context, explicitPart string) ([]LinuxPartitionCandidate, error) {
	explicit := strings.TrimSpace(explicitPart)
	if r.dryRun {
		part := explicit
		if part == "" {
			part = "/dev/sda3"
		}
		return []LinuxPartitionCandidate{{
			Path:      part,
			FSType:    "ntfs",
			Size:      "100G",
			Label:     "Windows",
			HasKernel: true,
		}}, nil
	}

	var rawCands []LinuxPartitionCandidate
	out, lsblkErr := r.host.Run(ctx, deploy.CommandSpec{Name: "lsblk", Args: []string{"-P", "-o", "NAME,PATH,FSTYPE,SIZE,LABEL"}})
	if lsblkErr != nil {
		r.log("[CAPTURE] lsblk failed: %v", lsblkErr)
	} else {
		rawCands = ParseLSBLKPairs(string(out))
	}

	needBlkid := len(rawCands) == 0
	for _, c := range rawCands {
		if strings.TrimSpace(c.FSType) == "" {
			needBlkid = true
			break
		}
	}
	if needBlkid {
		blkidOut, blkidErr := r.host.Run(ctx, deploy.CommandSpec{Name: "blkid", Args: []string{"-o", "export"}})
		if blkidErr != nil {
			r.log("[CAPTURE] blkid fallback failed: %v", blkidErr)
		} else {
			meta := deploy.ParseBlkidExport(string(blkidOut))
			seen := make(map[string]bool, len(rawCands))
			for i := range rawCands {
				seen[rawCands[i].Path] = true
				if info, ok := meta[rawCands[i].Path]; ok {
					if strings.TrimSpace(rawCands[i].FSType) == "" && info.FSType != "" {
						rawCands[i].FSType = info.FSType
					}
					if strings.TrimSpace(rawCands[i].Label) == "" && info.Label != "" {
						rawCands[i].Label = info.Label
					}
					if strings.EqualFold(rawCands[i].FSType, "BitLocker") {
						rawCands[i].BitLocker = true
					}
				}
			}
			for dev, info := range meta {
				if seen[dev] {
					continue
				}
				rawCands = append(rawCands, LinuxPartitionCandidate{
					Path:      dev,
					FSType:    info.FSType,
					Label:     info.Label,
					BitLocker: strings.EqualFold(info.FSType, "BitLocker"),
				})
			}
		}
	}

	if len(rawCands) == 0 && lsblkErr != nil {
		return nil, fmt.Errorf("discover partitions via lsblk: %w", lsblkErr)
	}

	r.log("[CAPTURE] Discovered %d block device(s)/partition(s)", len(rawCands))
	for _, c := range rawCands {
		r.log("[CAPTURE]   %s fstype=%q size=%s label=%q", c.Path, c.FSType, c.Size, c.Label)
	}

	probeMount := filepath.Join(r.workDir, "capture_probe_mnt")
	if err := os.MkdirAll(probeMount, 0o755); err != nil {
		return nil, fmt.Errorf("create probe mount dir %s: %w", probeMount, err)
	}

	var inspected []LinuxPartitionCandidate
	for _, c := range rawCands {
		if explicit != "" && c.Path != explicit {
			continue
		}
		if c.BitLocker {
			inspected = append(inspected, c)
			continue
		}
		isExplicit := explicit != "" && c.Path == explicit
		if !isExplicit && !strings.EqualFold(c.FSType, "ntfs") {
			continue
		}

		mOut, mErr := r.host.Run(ctx, deploy.CommandSpec{Name: "ntfs-3g", Args: []string{"-o", "ro", c.Path, probeMount}})
		if mErr != nil {
			detail := strings.TrimSpace(string(mOut))
			r.log("[CAPTURE] Probe-mount %s (ro) failed: %v (%s)", c.Path, mErr, detail)
			combined := strings.ToLower(mErr.Error() + " " + detail)
			if strings.Contains(combined, "hibernat") || strings.Contains(combined, "unsafe state") {
				c.HasKernel = true
				c.Hibernated = true
				inspected = append(inspected, c)
				continue
			}
			if isExplicit {
				return nil, fmt.Errorf("mount NTFS %s read-only failed: %w (%s)", c.Path, mErr, detail)
			}
			continue
		}
		c.HasKernel = hasPathCaseInsensitive(probeMount, "Windows", "System32", "ntoskrnl.exe")
		c.Hibernated = hasPathCaseInsensitive(probeMount, "hiberfil.sys")
		_, _ = deploy.RunCommand(context.Background(), deploy.CommandSpec{Name: "umount", Args: []string{probeMount}})
		r.log("[CAPTURE] Probed %s: hasKernel=%v hibernated=%v", c.Path, c.HasKernel, c.Hibernated)
		inspected = append(inspected, c)
	}
	return inspected, nil
}

func (r *AgentRunner) discoverWindowsPartition(ctx context.Context, explicitPart string) (LinuxPartitionCandidate, error) {
	if len(r.cachedCaptureParts) > 0 {
		if cand, err := SelectLinuxWindowsPartition(r.cachedCaptureParts, explicitPart); err == nil {
			return cand, nil
		}
	}
	inspected, err := r.probeCapturePartitions(ctx, explicitPart)
	if err != nil {
		return LinuxPartitionCandidate{}, err
	}
	return SelectLinuxWindowsPartition(inspected, explicitPart)
}

// SplitPartitionDevice splits a Linux block partition path (e.g. /dev/sda3 or /dev/nvme0n1p3)
// into its parent disk path and 1-based partition number.
func SplitPartitionDevice(partPath string) (string, int, error) {
	p := strings.TrimSpace(partPath)
	if p == "" {
		return "", 0, fmt.Errorf("empty partition path")
	}
	i := len(p)
	for i > 0 && p[i-1] >= '0' && p[i-1] <= '9' {
		i--
	}
	if i == len(p) {
		return "", 0, fmt.Errorf("partition path %q has no trailing partition number", partPath)
	}
	idx, err := strconv.Atoi(p[i:])
	if err != nil || idx <= 0 {
		return "", 0, fmt.Errorf("invalid partition index in %q", partPath)
	}
	disk := p[:i]
	if strings.HasSuffix(disk, "p") && len(disk) >= 2 && disk[len(disk)-2] >= '0' && disk[len(disk)-2] <= '9' {
		disk = strings.TrimSuffix(disk, "p")
	}
	if disk == "" || disk == "/dev/" {
		return "", 0, fmt.Errorf("invalid disk prefix in %q", partPath)
	}
	return disk, idx, nil
}

// BuildTeraByteCaptureCommand builds the TeraByte Image for Linux (`imagel`) backup command
// capturing a single NTFS partition (e.g. /dev/sda3 -> --d:/dev/sda@0x3) or an entire disk
// (e.g. /dev/sda -> --d:/dev/sda) into a .tbi file without splitting or rebooting.
func BuildTeraByteCaptureCommand(binaryPath, sourcePartPath, outputFile string, disks []contract.DiskInfo) (deploy.CommandSpec, error) {
	if strings.TrimSpace(outputFile) == "" {
		return deploy.CommandSpec{}, fmt.Errorf("terabyte capture: output file is required")
	}
	src := strings.TrimSpace(sourcePartPath)
	isWholeDisk := false
	for _, d := range disks {
		if d.Path != "" && d.Path == src {
			isWholeDisk = true
			break
		}
	}
	var targetArg string
	if isWholeDisk {
		tbDisk, err := deploy.ResolveTeraByteDiskID(src, disks)
		if err != nil {
			return deploy.CommandSpec{}, fmt.Errorf("terabyte capture: %w", err)
		}
		targetArg = fmt.Sprintf("--d:%s", tbDisk)
	} else {
		diskPath, partIdx, err := SplitPartitionDevice(src)
		if err != nil {
			// Also accept bare whole-disk paths like /dev/sda even when disks metadata is minimal.
			if tbDisk, diskErr := deploy.ResolveTeraByteDiskID(src, disks); diskErr == nil {
				targetArg = fmt.Sprintf("--d:%s", tbDisk)
			} else {
				return deploy.CommandSpec{}, fmt.Errorf("terabyte capture: %w", err)
			}
		} else {
			tbDisk, err := deploy.ResolveTeraByteDiskID(diskPath, disks)
			if err != nil {
				return deploy.CommandSpec{}, fmt.Errorf("terabyte capture: %w", err)
			}
			targetArg = fmt.Sprintf("--d:%s@0x%x", tbDisk, partIdx)
		}
	}
	bin := strings.TrimSpace(binaryPath)
	if bin == "" {
		bin = "imagel"
	}
	return deploy.CommandSpec{
		Name: bin,
		Args: []string{
			"-b",
			"--con",
			"--uy",
			"--rb:0",
			targetArg,
			fmt.Sprintf("--f:%s", outputFile),
			"--comp:1",
			"--max:64GiB",
		},
	}, nil
}

const (
	veryLowRAMThresholdBytes uint64 = 2 * 1024 * 1024 * 1024
	midRAMThresholdBytes     uint64 = 4 * 1024 * 1024 * 1024
)

// captureWorkerThreads returns the wimlib compression worker thread cap for a given host RAM
// size and codec (0 means auto/all CPUs). Memory-heavy LZMS solid or <= 2 GiB hosts are capped
// to 1 thread; 4 GiB hosts get 2 threads for LZX and full concurrency for lightweight XPRESS.
func captureWorkerThreads(ramBytes uint64, compression string) int {
	if ramBytes == 0 || ramBytes > midRAMThresholdBytes {
		return 0
	}
	if ramBytes <= veryLowRAMThresholdBytes {
		return 1
	}
	switch strings.ToLower(strings.TrimSpace(compression)) {
	case "lzms", "max":
		return 1
	case "lzx", "std":
		return 2
	default:
		return 0
	}
}

// zstdCaptureWorkerThreads returns the zstd worker thread cap for a given host RAM size and
// compression preset (0 means auto/all CPUs). Unlike wimlib LZMS --solid, zstd -9 uses much less
// memory per thread (~15-25 MiB), so 4 GiB hosts can safely run 2 threads.
func zstdCaptureWorkerThreads(ramBytes uint64, compression string) int {
	if ramBytes == 0 || ramBytes > midRAMThresholdBytes {
		return 0
	}
	if ramBytes <= veryLowRAMThresholdBytes {
		return 1
	}
	switch strings.ToLower(strings.TrimSpace(compression)) {
	case "max", "lzms", "lzx", "std":
		return 2
	default:
		return 0
	}
}

func buildZstdCaptureArgs(compression string, ramBytes uint64) []string {
	zstdLevel := "-1"
	switch strings.ToLower(strings.TrimSpace(compression)) {
	case "lzx", "std":
		zstdLevel = "-3"
	case "max", "lzms":
		zstdLevel = "-9"
	}
	threadsFlag := "-T0"
	if capThreads := zstdCaptureWorkerThreads(ramBytes, compression); capThreads > 0 {
		threadsFlag = fmt.Sprintf("-T%d", capThreads)
	}
	return []string{threadsFlag, zstdLevel}
}

var partcloneTransientDirs = []string{
	"Windows/SoftwareDistribution/Download",
	"Windows/Temp",
	"Windows/Prefetch",
	"Windows/Logs/WindowsUpdate",
	"ProgramData/USOShared/Logs",
	"$Recycle.Bin",
}

// cleanPartcloneSwapFiles mounts an NTFS partition read-write (without remove_hiberfile, since
// hiberfil.sys is already rejected by validateLinuxPartition) and removes root-level transient
// pagefile.sys and swapfile.sys plus the contents of safe OS cache/log directories (preserving
// the parent directories themselves) before block-level partclone capture. If mounting RW fails,
// it logs a warning and returns nil so capture still proceeds; if umount fails, it returns an
// error to prevent cloning a mounted RW filesystem.
func (r *AgentRunner) cleanPartcloneSwapFiles(ctx context.Context, partPath string) error {
	mntDir, err := os.MkdirTemp(r.workDir, "swapclean-*")
	if err != nil {
		r.log("[CAPTURE] WARN: skip swapfile cleanup for %s: mkdir temp mount failed: %v", partPath, err)
		return nil
	}
	defer func() { _ = os.RemoveAll(mntDir) }()

	if out, err := r.host.Run(ctx, deploy.CommandSpec{Name: "ntfs-3g", Args: []string{"-o", "rw", partPath, mntDir}}); err != nil {
		r.log("[CAPTURE] WARN: skip swapfile cleanup for %s (rw mount failed): %v (%s)", partPath, err, strings.TrimSpace(string(out)))
		return nil
	}

	var removed []string
	for _, name := range []string{"pagefile.sys", "swapfile.sys"} {
		resolved, exists, resErr := deploy.ResolvePathCaseInsensitive(mntDir, name)
		if resErr != nil || !exists {
			continue
		}
		if rmErr := os.Remove(resolved); rmErr != nil {
			r.log("[CAPTURE] WARN: failed to remove %s on %s: %v", name, partPath, rmErr)
			continue
		}
		removed = append(removed, name)
	}

	var clearedDirs []string
	for _, relDir := range partcloneTransientDirs {
		resolved, exists, resErr := deploy.ResolvePathCaseInsensitive(mntDir, strings.Split(relDir, "/")...)
		if resErr != nil || !exists {
			continue
		}
		entries, readErr := os.ReadDir(resolved)
		if readErr != nil {
			r.log("[CAPTURE] WARN: failed to read %s on %s: %v", relDir, partPath, readErr)
			continue
		}
		count := 0
		for _, entry := range entries {
			if rmErr := os.RemoveAll(filepath.Join(resolved, entry.Name())); rmErr != nil {
				r.log("[CAPTURE] WARN: failed to remove %s/%s on %s: %v", relDir, entry.Name(), partPath, rmErr)
				continue
			}
			count++
		}
		if count > 0 {
			clearedDirs = append(clearedDirs, fmt.Sprintf("%s (%d)", relDir, count))
		}
	}

	if out, err := r.host.Run(ctx, deploy.CommandSpec{Name: "umount", Args: []string{mntDir}}); err != nil {
		return fmt.Errorf("unmount %s after swapfile cleanup failed (refusing to run partclone on mounted RW NTFS): %w (%s)", partPath, err, strings.TrimSpace(string(out)))
	}
	if len(removed) > 0 {
		r.log("[CAPTURE] Removed transient swap file(s) from %s before partclone: %s", partPath, strings.Join(removed, ", "))
	}
	if len(clearedDirs) > 0 {
		r.log("[CAPTURE] Cleared transient cache/log dir(s) from %s before partclone: %s", partPath, strings.Join(clearedDirs, ", "))
	}
	return nil
}

// BuildPartcloneCaptureCommand builds the block-level NTFS capture command via partclone.ntfs.
// Outputs ending in .img.zst are streamed through zstd without creating an intermediate file.
func BuildPartcloneCaptureCommand(sourcePartPath, outputFile, compression string, ramBytes uint64) (deploy.CommandSpec, error) {
	src := strings.TrimSpace(sourcePartPath)
	out := strings.TrimSpace(outputFile)
	if src == "" {
		return deploy.CommandSpec{}, fmt.Errorf("partclone capture: source partition is required")
	}
	if out == "" {
		return deploy.CommandSpec{}, fmt.Errorf("partclone capture: output file is required")
	}
	if strings.HasSuffix(strings.ToLower(out), ".img.zst") {
		args := append(buildZstdCaptureArgs(compression, ramBytes), "-f", "-o", out)
		return deploy.CommandSpec{
			Name: "zstd",
			Args: args,
			PipeFrom: &deploy.CommandSpec{
				Name: "partclone.ntfs",
				Args: []string{"-c", "-s", src, "-o", "-"},
			},
		}, nil
	}
	return deploy.CommandSpec{
		Name: "partclone.ntfs",
		Args: []string{"-c", "-s", src, "-o", out},
	}, nil
}

// BuildPartcloneStreamCaptureCommand builds a partclone.ntfs (optionally piped through zstd)
// capture command that writes directly to stdoutWriter for zero-staging HTTP streaming upload.
func BuildPartcloneStreamCaptureCommand(sourcePartPath, outputName, compression string, ramBytes uint64, stdoutWriter io.Writer) (deploy.CommandSpec, error) {
	src := strings.TrimSpace(sourcePartPath)
	out := strings.TrimSpace(outputName)
	if src == "" {
		return deploy.CommandSpec{}, fmt.Errorf("partclone stream capture: source partition is required")
	}
	if out == "" {
		return deploy.CommandSpec{}, fmt.Errorf("partclone stream capture: output name is required")
	}
	if stdoutWriter == nil {
		return deploy.CommandSpec{}, fmt.Errorf("partclone stream capture: stdout writer is required")
	}
	if strings.HasSuffix(strings.ToLower(out), ".img.zst") {
		args := append(buildZstdCaptureArgs(compression, ramBytes), "-c")
		return deploy.CommandSpec{
			Name:         "zstd",
			Args:         args,
			StdoutWriter: stdoutWriter,
			PipeFrom: &deploy.CommandSpec{
				Name: "partclone.ntfs",
				Args: []string{"-c", "-s", src, "-o", "-"},
			},
		}, nil
	}
	return deploy.CommandSpec{
		Name:         "partclone.ntfs",
		Args:         []string{"-c", "-s", src, "-o", "-"},
		StdoutWriter: stdoutWriter,
	}, nil
}

// BuildWimlibCaptureArgs builds wimlib-imagex capture arguments, defaulting to fast XPRESS
// compression without redundant full-archive --check hashing and sizing worker threads by RAM/codec.
func BuildWimlibCaptureArgs(sourcePartPath, outputFile, imageName, cfgPath, compression string, ramBytes uint64) []string {
	imgName := strings.TrimSpace(imageName)
	if imgName == "" {
		imgName = "Windows"
	}
	compFlag := "--compress=XPRESS"
	extraArgs := []string{}
	switch strings.ToLower(strings.TrimSpace(compression)) {
	case "lzx":
		compFlag = "--compress=LZX"
	case "lzms":
		compFlag = "--compress=LZMS"
		extraArgs = append(extraArgs, "--solid")
	case "none":
		compFlag = "--compress=NONE"
	}
	args := []string{
		"capture",
		sourcePartPath,
		outputFile,
		imgName,
		compFlag,
		"--config=" + cfgPath,
	}
	if capThreads := captureWorkerThreads(ramBytes, compression); capThreads > 0 {
		args = append(args, fmt.Sprintf("--threads=%d", capThreads))
	}
	args = append(args, extraArgs...)
	return args
}

// ExecuteCapture mounts the writable captures/ SMB share and captures the discovered Windows NTFS
// partition into a standard DISM-compatible .wim/.esd file via wimlib-imagex, or a .tbi file via
// TeraByte imagel when task.Engine == terabyte.
func (r *AgentRunner) ExecuteCapture(
	ctx context.Context,
	clientID string,
	reg contract.ClientRegistration,
	task *contract.CaptureTask,
) error {
	if task == nil {
		return fmt.Errorf("nil capture task")
	}
	ctx, cancelTask := context.WithCancel(ctx)
	defer cancelTask()
	stopHeartbeat := r.startDeployHeartbeat(ctx, clientID, cancelTask)
	defer stopHeartbeat()

	report := func(pct float64, step string) {
		_ = r.ReportProgress(ctx, contract.ProgressUpdate{
			ClientID:        clientID,
			State:           contract.StateDeploying,
			ProgressPercent: pct,
			SpeedMBps:       0,
			CurrentStep:     step,
		})
	}

	report(5, "Đang quét phân vùng Windows NTFS...")
	var part LinuxPartitionCandidate
	wholeDiskCapture := false
	reqSrc := strings.TrimSpace(task.SourcePartition)
	if task.Engine == contract.EngineTeraByte && reqSrc != "" {
		if strings.EqualFold(reqSrc, "all") {
			if len(reg.Disks) == 0 {
				return fmt.Errorf("no disk detected for whole-disk TeraByte capture")
			}
			part = LinuxPartitionCandidate{Path: reg.Disks[0].Path, Label: "Whole Disk"}
			wholeDiskCapture = true
		} else {
			for _, d := range reg.Disks {
				if d.Path == reqSrc {
					part = LinuxPartitionCandidate{Path: d.Path, Label: "Whole Disk"}
					wholeDiskCapture = true
					break
				}
			}
		}
	}
	if !wholeDiskCapture {
		var err error
		part, err = r.discoverWindowsPartition(ctx, task.SourcePartition)
		if err != nil {
			return err
		}
		r.log("[CAPTURE] Selected Windows partition: %s (%s)", part.Path, part.Label)
	} else {
		r.log("[CAPTURE] Selected whole disk for TeraByte capture: %s", part.Path)
	}

	// Zero-staging HTTP streaming capture for partclone | zstd when the server advertises StreamUploadURL.
	// Standard .wim captures remain on SMB by default because wimlib --pipable WIMs are not directly
	// usable by Windows DISM.exe without conversion.
	if task.Engine == contract.EnginePartclone && strings.TrimSpace(task.StreamUploadURL) != "" {
		return r.executePartcloneHTTPStream(ctx, clientID, reg, task, part, report)
	}

	report(15, fmt.Sprintf("Đang kết nối SMB captures/ (%s)...", task.CaptureSMBURL))
	smbMount := filepath.Join(r.workDir, "captures_mnt")
	unmountSMB, err := r.host.MountSMBRW(ctx, task.CaptureSMBURL, task.CaptureSMBUser, task.CaptureSMBPass, smbMount)
	if err != nil {
		return fmt.Errorf("mount writable captures SMB share %s: %w", task.CaptureSMBURL, err)
	}
	defer unmountSMB()

	if !r.dryRun {
		restoreDirty := tuneCaptureDirtyWriteback(reg.RAMBytes)
		defer restoreDirty()
	}
	threadCap := captureWorkerThreads(reg.RAMBytes, task.Compression)
	if task.Engine == contract.EnginePartclone {
		threadCap = zstdCaptureWorkerThreads(reg.RAMBytes, task.Compression)
	}
	if threadCap > 0 {
		r.log("[CAPTURE] RAM-aware thread cap (%d MiB, %s): limiting compression to %d thread(s)", reg.RAMBytes/(1024*1024), strings.ToUpper(task.Compression), threadCap)
	}
	stopTelemetry := r.startCaptureTelemetry(ctx, part.Path, reg)
	defer stopTelemetry()

	outFile := filepath.Join(smbMount, task.OutputName)
	if task.Engine == contract.EngineTeraByte {
		binaryPath := "imagel"
		if !r.dryRun {
			if strings.TrimSpace(task.PluginURL) == "" {
				return fmt.Errorf("terabyte capture requires plugin_url (/plugins/imagel64 or /plugins/imagel32)")
			}
			report(20, "Đang tải plugin TeraByte (imagel)...")
			binName := filepath.Base(task.PluginURL)
			if binName == "" || binName == "." || binName == "/" {
				binName = "imagel"
			}
			binaryPath = filepath.Join(r.workDir, "bin", binName)
			if err := r.transport.DownloadFile(ctx, r.resolveURL(task.PluginURL), binaryPath, 0o755, nil); err != nil {
				return fmt.Errorf("download plugin %s: %w", task.PluginURL, err)
			}
			r.prepareImagel32Runtime(ctx, task.PluginURL, binaryPath)
		}
		spec, err := BuildTeraByteCaptureCommand(binaryPath, part.Path, outFile, reg.Disks)
		if err != nil {
			return err
		}
		report(25, fmt.Sprintf("Đang capture %s -> %s (TeraByte imagel)...", part.Path, task.OutputName))
		r.log("[CAPTURE] Running %s %s", spec.Name, strings.Join(spec.Args, " "))
		return r.finishCapture(ctx, clientID, outFile, task.OutputName, "imagel", "DRYRUN-TBI", func() error {
			restoreEnv := applyImagelEnvWithLibDir(r.imagel32LibDir)
			defer restoreEnv()
			if err := r.runCaptureStream(ctx, clientID, spec, "IMAGEL", fmt.Sprintf("Đang capture %s -> %s", part.Path, task.OutputName)); err != nil {
				return fmt.Errorf("imagel capture failed: %w", err)
			}
			return nil
		})
	}

	if task.Engine == contract.EnginePartclone {
		if !r.dryRun {
			if err := r.cleanPartcloneSwapFiles(ctx, part.Path); err != nil {
				return err
			}
		}
		spec, err := BuildPartcloneCaptureCommand(part.Path, outFile, task.Compression, reg.RAMBytes)
		if err != nil {
			return err
		}
		report(25, fmt.Sprintf("Đang capture %s -> %s (partclone)...", part.Path, task.OutputName))
		if spec.PipeFrom != nil {
			r.log("[CAPTURE] Running %s %s | %s %s", spec.PipeFrom.Name, strings.Join(spec.PipeFrom.Args, " "), spec.Name, strings.Join(spec.Args, " "))
		} else {
			r.log("[CAPTURE] Running %s %s", spec.Name, strings.Join(spec.Args, " "))
		}
		return r.finishCapture(ctx, clientID, outFile, task.OutputName, "partclone", "DRYRUN-PARTCLONE", func() error {
			if err := r.runCaptureStream(ctx, clientID, spec, "PARTCLONE", fmt.Sprintf("Đang capture %s -> %s", part.Path, task.OutputName)); err != nil {
				return fmt.Errorf("partclone capture failed: %w", err)
			}
			return nil
		})
	}

	cfgPath := filepath.Join(r.workDir, "wimlib-capture.cfg")
	if err := os.WriteFile(cfgPath, []byte(imager.DefaultWimScriptINI(nil)), 0o644); err != nil {
		return fmt.Errorf("write wimlib exclusion config: %w", err)
	}
	defer func() { _ = os.Remove(cfgPath) }()

	args := BuildWimlibCaptureArgs(part.Path, outFile, task.ImageName, cfgPath, task.Compression, reg.RAMBytes)
	spec := deploy.CommandSpec{Name: "wimlib-imagex", Args: args}

	report(25, fmt.Sprintf("Đang capture %s -> %s (%s)...", part.Path, task.OutputName, strings.ToUpper(task.Compression)))
	r.log("[CAPTURE] Running wimlib-imagex %s", strings.Join(args, " "))

	return r.finishCapture(ctx, clientID, outFile, task.OutputName, "WIM", "DRYRUN-WIM", func() error {
		if err := r.runCaptureStream(ctx, clientID, spec, "WIMLIB", fmt.Sprintf("Đang capture %s -> %s", part.Path, task.OutputName)); err != nil {
			return fmt.Errorf("wimlib-imagex capture failed: %w", err)
		}
		return nil
	})
}

func (r *AgentRunner) runCaptureStream(
	ctx context.Context,
	clientID string,
	spec deploy.CommandSpec,
	logTag string,
	stepPrefix string,
) error {
	var mu sync.Mutex
	var tailLines []string
	lastLoggedLine := ""
	lastReport := r.now()
	lastPct := -1.0
	lastOverall := 25.0
	lastScanNotice := time.Time{}
	partcloneBitmapPhase := false
	partcloneSawBitmap := false

	progressEmit := r.startAsyncProgressEmitter(ctx)
	defer progressEmit.Close()
	err := r.host.RunStream(ctx, spec, func(line string) {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		pct, speed, isProgress := deploy.ParseProgress(trimmed)
		if trimmed != "" {
			var shouldLogRaw bool
			mu.Lock()
			if len(tailLines) == 0 || tailLines[len(tailLines)-1] != trimmed {
				tailLines = append(tailLines, trimmed)
				if len(tailLines) > 10 {
					tailLines = tailLines[len(tailLines)-10:]
				}
			}
			if !isProgress && trimmed != lastLoggedLine {
				lastLoggedLine = trimmed
				shouldLogRaw = true
			}
			if logTag == "PARTCLONE" {
				if strings.Contains(lower, "calculating bitmap") {
					partcloneBitmapPhase = true
					partcloneSawBitmap = true
					lastPct = -1.0
				} else if partcloneBitmapPhase && (lower == "done!" ||
					strings.HasPrefix(lower, "file system:") ||
					strings.HasPrefix(lower, "device size:") ||
					strings.HasPrefix(lower, "space in use:")) {
					partcloneBitmapPhase = false
					lastPct = -1.0
				}
			}
			mu.Unlock()
			if shouldLogRaw {
				r.log("[%s] %s", logTag, trimmed)
			}
		}
		if isProgress {
			now := r.now()
			mu.Lock()
			if logTag == "PARTCLONE" && partcloneBitmapPhase && speed > 0 {
				partcloneBitmapPhase = false
				lastPct = -1.0
			}
			inBitmap := logTag == "PARTCLONE" && partcloneBitmapPhase
			var overall float64
			switch {
			case inBitmap:
				overall = 25.0 + pct*0.05 // 25% -> 30% during NTFS bitmap scan
			case logTag == "PARTCLONE" && partcloneSawBitmap:
				overall = 30.0 + pct*0.69 // 30% -> 99% during actual partition clone
			default:
				overall = 25.0 + pct*0.74
			}
			shouldSend := pct >= 100 || lastPct < 0 || pct-lastPct >= 2.0 ||
				(pct != lastPct && now.Sub(lastReport) >= time.Second) ||
				now.Sub(lastReport) >= DefaultProgressHeartbeatInterval
			if shouldSend {
				if overall < lastOverall {
					overall = lastOverall
				}
				lastOverall = overall
				lastPct = pct
				lastReport = now
			}
			mu.Unlock()
			if shouldSend {
				step := fmt.Sprintf("%s (%.1f%%)...", stepPrefix, pct)
				if inBitmap {
					step = fmt.Sprintf("%s (đang tính bitmap %.0f%%)...", stepPrefix, pct)
				}
				progressEmit.Emit(contract.ProgressUpdate{
					ClientID:        clientID,
					State:           contract.StateDeploying,
					ProgressPercent: overall,
					SpeedMBps:       speed,
					CurrentStep:     step,
				})
			}
			return
		}
		if logTag == "WIMLIB" && strings.Contains(strings.ToLower(trimmed), "scanning") {
			now := r.now()
			mu.Lock()
			shouldNotify := lastPct < 0 && (lastScanNotice.IsZero() || now.Sub(lastScanNotice) >= 2*time.Second)
			if shouldNotify {
				lastScanNotice = now
			}
			mu.Unlock()
			if shouldNotify {
				progressEmit.Emit(contract.ProgressUpdate{
					ClientID:        clientID,
					State:           contract.StateDeploying,
					ProgressPercent: 25,
					CurrentStep:     fmt.Sprintf("%s (đang quét file nguồn)...", stepPrefix),
				})
			}
		}
	})
	if err != nil {
		mu.Lock()
		tail := strings.Join(tailLines, " | ")
		mu.Unlock()
		if tail != "" {
			return fmt.Errorf("%w [output: %s]", err, tail)
		}
	}
	return err
}

func (r *AgentRunner) finishCapture(
	ctx context.Context,
	clientID string,
	outFile string,
	outputName string,
	engineLabel string,
	dryRunStub string,
	runFn func() error,
) error {
	if r.dryRun {
		time.Sleep(150 * time.Millisecond)
		if err := os.WriteFile(outFile, []byte(dryRunStub), 0o644); err != nil {
			return fmt.Errorf("write dry-run %s: %w", engineLabel, err)
		}
	} else {
		if err := runFn(); err != nil {
			return err
		}
		if engineLabel != "WIM" {
			info, statErr := os.Stat(outFile)
			if statErr != nil || info.Size() == 0 {
				return fmt.Errorf("%s capture finished but output file %s is missing or empty", engineLabel, outputName)
			}
		}
	}
	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StateCompleted,
		ProgressPercent: 100,
		SpeedMBps:       0,
		CurrentStep:     fmt.Sprintf("Hoàn tất capture %s", outputName),
	})
	return nil
}

func (r *AgentRunner) startCaptureTelemetry(ctx context.Context, diskPath string, reg contract.ClientRegistration) func() {
	if _, isLive := r.host.(*LiveHost); !isLive {
		return func() {}
	}
	nicName := ""
	if reg.NIC != nil {
		nicName = strings.TrimSpace(reg.NIC.Name)
	}
	sampler := newLiveDeployTelemetrySampler(diskPath, nicName)
	if sampler == nil {
		return func() {}
	}
	sampler.Sample(r.now())
	tCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-tCtx.Done():
				return
			case <-ticker.C:
				if snap, ok := sampler.Sample(r.now()); ok {
					if line := snap.FormatCapture(); line != "" {
						r.log("[CAPTURE] Stats: %s", line)
					}
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (r *AgentRunner) executePartcloneHTTPStream(
	ctx context.Context,
	clientID string,
	reg contract.ClientRegistration,
	task *contract.CaptureTask,
	part LinuxPartitionCandidate,
	report func(pct float64, step string),
) error {
	uploadURL := r.resolveURL(task.StreamUploadURL)
	if capThreads := zstdCaptureWorkerThreads(reg.RAMBytes, task.Compression); capThreads > 0 {
		r.log("[CAPTURE] RAM-aware zstd thread cap (%d MiB, %s): limiting compression to %d thread(s)", reg.RAMBytes/(1024*1024), strings.ToUpper(task.Compression), capThreads)
	}
	if !r.dryRun {
		if err := r.cleanPartcloneSwapFiles(ctx, part.Path); err != nil {
			return err
		}
	}
	stopTelemetry := r.startCaptureTelemetry(ctx, part.Path, reg)
	defer stopTelemetry()
	report(15, fmt.Sprintf("Đang stream HTTP capture %s -> %s (partclone)...", part.Path, task.OutputName))

	pr, pw := io.Pipe()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, pr)
	if err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return fmt.Errorf("create capture stream request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	// Skip single-threaded SHA-256 on the server CPU during bulk capture streaming.
	req.Header.Set("X-Checksum-Skip", "1")

	streamClient := &http.Client{Timeout: 0}
	if r.http != nil && r.http.Transport != nil {
		streamClient.Transport = r.http.Transport
	}

	uploadErrCh := make(chan error, 1)
	go func() {
		resp, doErr := streamClient.Do(req)
		if doErr != nil {
			_ = pr.CloseWithError(doErr)
			uploadErrCh <- fmt.Errorf("HTTP capture stream upload failed: %w", doErr)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			uploadErr := fmt.Errorf("HTTP capture stream upload returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			_ = pr.CloseWithError(uploadErr)
			uploadErrCh <- uploadErr
			return
		}
		uploadErrCh <- nil
	}()

	var streamErr error
	if r.dryRun {
		_, streamErr = pw.Write([]byte("DRYRUN-PARTCLONE"))
	} else {
		spec, specErr := BuildPartcloneStreamCaptureCommand(part.Path, task.OutputName, task.Compression, reg.RAMBytes, pw)
		if specErr != nil {
			streamErr = specErr
		} else {
			if spec.PipeFrom != nil {
				r.log("[CAPTURE] Streaming %s %s | %s %s -> %s", spec.PipeFrom.Name, strings.Join(spec.PipeFrom.Args, " "), spec.Name, strings.Join(spec.Args, " "), uploadURL)
			} else {
				r.log("[CAPTURE] Streaming %s %s -> %s", spec.Name, strings.Join(spec.Args, " "), uploadURL)
			}
			streamErr = r.runCaptureStream(ctx, clientID, spec, "PARTCLONE", fmt.Sprintf("Đang capture %s -> %s", part.Path, task.OutputName))
			if streamErr != nil {
				streamErr = fmt.Errorf("partclone stream capture failed: %w", streamErr)
			}
		}
	}
	if streamErr != nil {
		_ = pw.CloseWithError(streamErr)
	} else {
		_ = pw.Close()
	}

	uploadErr := <-uploadErrCh
	if streamErr != nil {
		return streamErr
	}
	if uploadErr != nil {
		return uploadErr
	}

	_ = r.ReportProgress(ctx, contract.ProgressUpdate{
		ClientID:        clientID,
		State:           contract.StateCompleted,
		ProgressPercent: 100,
		SpeedMBps:       0,
		CurrentStep:     fmt.Sprintf("Hoàn tất capture %s", task.OutputName),
	})
	return nil
}
