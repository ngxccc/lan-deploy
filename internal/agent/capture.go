package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// ParseBlkidExport parses `blkid -o export` output into a map keyed by device path (DEVNAME).
func ParseBlkidExport(output string) map[string]struct{ FSType, Label string } {
	res := make(map[string]struct{ FSType, Label string })
	var dev, fsType, label string
	flush := func() {
		if dev != "" {
			res[dev] = struct{ FSType, Label string }{FSType: fsType, Label: label}
		}
		dev, fsType, label = "", "", ""
	}
	for _, raw := range strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			flush()
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		switch key {
		case "DEVNAME":
			dev = val
		case "TYPE":
			fsType = val
		case "LABEL":
			label = val
		}
	}
	flush()
	return res
}

func hasPathCaseInsensitive(root string, segments ...string) bool {
	cur := root
	for _, seg := range segments {
		entries, err := os.ReadDir(cur)
		if err != nil {
			return false
		}
		found := ""
		for _, e := range entries {
			if strings.EqualFold(e.Name(), seg) {
				found = filepath.Join(cur, e.Name())
				break
			}
		}
		if found == "" {
			return false
		}
		cur = found
	}
	return true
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
			meta := ParseBlkidExport(string(blkidOut))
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

// BuildPartcloneCaptureCommand builds the block-level NTFS capture command via partclone.ntfs.
// Outputs ending in .img.zst are streamed through zstd without creating an intermediate file.
func BuildPartcloneCaptureCommand(sourcePartPath, outputFile, compression string) (deploy.CommandSpec, error) {
	src := strings.TrimSpace(sourcePartPath)
	out := strings.TrimSpace(outputFile)
	if src == "" {
		return deploy.CommandSpec{}, fmt.Errorf("partclone capture: source partition is required")
	}
	if out == "" {
		return deploy.CommandSpec{}, fmt.Errorf("partclone capture: output file is required")
	}
	if strings.HasSuffix(strings.ToLower(out), ".img.zst") {
		zstdLevel := "-3"
		switch strings.ToLower(strings.TrimSpace(compression)) {
		case "fast", "xpress", "none":
			zstdLevel = "-1"
		case "max", "lzms":
			zstdLevel = "-9"
		}
		return deploy.CommandSpec{
			Name: "zstd",
			Args: []string{"-T0", zstdLevel, "-f", "-o", out},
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
	stopHeartbeat := r.startDeployHeartbeat(ctx, clientID)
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

	report(15, fmt.Sprintf("Đang kết nối SMB captures/ (%s)...", task.CaptureSMBURL))
	smbMount := filepath.Join(r.workDir, "captures_mnt")
	unmountSMB, err := r.host.MountSMBRW(ctx, task.CaptureSMBURL, task.CaptureSMBUser, task.CaptureSMBPass, smbMount)
	if err != nil {
		return fmt.Errorf("mount writable captures SMB share %s: %w", task.CaptureSMBURL, err)
	}
	defer unmountSMB()

	outFile := filepath.Join(smbMount, task.OutputName)
	if task.Engine == contract.EngineTeraByte {
		binaryPath := "imagel"
		if !r.dryRun {
			if strings.TrimSpace(task.PluginURL) == "" {
				return fmt.Errorf("terabyte capture requires plugin_url (/plugins/terabyte/imagel)")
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
		}
		spec, err := BuildTeraByteCaptureCommand(binaryPath, part.Path, outFile, reg.Disks)
		if err != nil {
			return err
		}
		report(25, fmt.Sprintf("Đang capture %s -> %s (TeraByte imagel)...", part.Path, task.OutputName))
		r.log("[CAPTURE] Running %s %s", spec.Name, strings.Join(spec.Args, " "))
		if r.dryRun {
			time.Sleep(150 * time.Millisecond)
			if err := os.WriteFile(outFile, []byte("DRYRUN-TBI"), 0o644); err != nil {
				return fmt.Errorf("write dry-run TBI: %w", err)
			}
		} else {
			// TeraByte imagel (even with --con) initializes ncurses on startup and exits if TERM is unset.
			prevTERM, hadTERM := os.LookupEnv("TERM")
			if strings.TrimSpace(prevTERM) == "" {
				_ = os.Setenv("TERM", "linux")
				defer func() {
					if hadTERM {
						_ = os.Setenv("TERM", prevTERM)
					} else {
						_ = os.Unsetenv("TERM")
					}
				}()
			}
			// Route imagel to the isolated glibc runtime in Alpine initramfs without affecting musl tools.
			prevLD, hadLD := os.LookupEnv("LD_LIBRARY_PATH")
			if strings.TrimSpace(prevLD) == "" {
				if _, err := os.Stat("/lib/x86_64-linux-gnu/libc.so.6"); err == nil {
					_ = os.Setenv("LD_LIBRARY_PATH", "/lib/x86_64-linux-gnu")
					defer func() {
						if hadLD {
							_ = os.Setenv("LD_LIBRARY_PATH", prevLD)
						} else {
							_ = os.Unsetenv("LD_LIBRARY_PATH")
						}
					}()
				}
			}
			if err := r.host.RunStream(ctx, spec, func(line string) {
				if trimmed := strings.TrimSpace(line); trimmed != "" {
					r.log("[IMAGEL] %s", trimmed)
				}
				if pct, speed, ok := deploy.ParseProgress(line); ok {
					mapped := 25 + pct*0.74
					_ = r.ReportProgress(ctx, contract.ProgressUpdate{
						ClientID:        clientID,
						State:           contract.StateDeploying,
						ProgressPercent: mapped,
						SpeedMBps:       speed,
						CurrentStep:     fmt.Sprintf("Đang capture %s -> %s (%.0f%%)...", part.Path, task.OutputName, pct),
					})
				}
			}); err != nil {
				return fmt.Errorf("imagel capture failed: %w", err)
			}
			info, statErr := os.Stat(outFile)
			if statErr != nil || info.Size() == 0 {
				return fmt.Errorf("imagel capture finished but output file %s is missing or empty", task.OutputName)
			}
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

	if task.Engine == contract.EnginePartclone {
		spec, err := BuildPartcloneCaptureCommand(part.Path, outFile, task.Compression)
		if err != nil {
			return err
		}
		report(25, fmt.Sprintf("Đang capture %s -> %s (partclone)...", part.Path, task.OutputName))
		if spec.PipeFrom != nil {
			r.log("[CAPTURE] Running %s %s | %s %s", spec.PipeFrom.Name, strings.Join(spec.PipeFrom.Args, " "), spec.Name, strings.Join(spec.Args, " "))
		} else {
			r.log("[CAPTURE] Running %s %s", spec.Name, strings.Join(spec.Args, " "))
		}
		if r.dryRun {
			time.Sleep(150 * time.Millisecond)
			if err := os.WriteFile(outFile, []byte("DRYRUN-PARTCLONE"), 0o644); err != nil {
				return fmt.Errorf("write dry-run partclone image: %w", err)
			}
		} else {
			if err := r.host.RunStream(ctx, spec, func(line string) {
				if trimmed := strings.TrimSpace(line); trimmed != "" {
					r.log("[PARTCLONE] %s", trimmed)
				}
			}); err != nil {
				return fmt.Errorf("partclone capture failed: %w", err)
			}
			info, statErr := os.Stat(outFile)
			if statErr != nil || info.Size() == 0 {
				return fmt.Errorf("partclone capture finished but output file %s is missing or empty", task.OutputName)
			}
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

	cfgPath := filepath.Join(r.workDir, "wimlib-capture.cfg")
	if err := os.WriteFile(cfgPath, []byte(imager.DefaultWimScriptINI(nil)), 0o644); err != nil {
		return fmt.Errorf("write wimlib exclusion config: %w", err)
	}
	defer func() { _ = os.Remove(cfgPath) }()

	imgName := strings.TrimSpace(task.ImageName)
	if imgName == "" {
		imgName = "Windows"
	}

	compFlag := "--compress=LZX"
	extraArgs := []string{}
	switch strings.ToLower(strings.TrimSpace(task.Compression)) {
	case "xpress":
		compFlag = "--compress=XPRESS"
	case "lzms":
		compFlag = "--compress=LZMS"
		extraArgs = append(extraArgs, "--solid")
	case "none":
		compFlag = "--compress=NONE"
	}

	args := []string{
		"capture",
		part.Path,
		outFile,
		imgName,
		compFlag,
		"--config=" + cfgPath,
		"--check",
	}
	args = append(args, extraArgs...)

	report(25, fmt.Sprintf("Đang capture %s -> %s (%s)...", part.Path, task.OutputName, strings.ToUpper(task.Compression)))
	r.log("[CAPTURE] Running wimlib-imagex %s", strings.Join(args, " "))

	if r.dryRun {
		time.Sleep(150 * time.Millisecond)
		if err := os.WriteFile(outFile, []byte("DRYRUN-WIM"), 0o644); err != nil {
			return fmt.Errorf("write dry-run WIM: %w", err)
		}
	} else {
		if out, err := r.host.Run(ctx, deploy.CommandSpec{Name: "wimlib-imagex", Args: args}); err != nil {
			return fmt.Errorf("wimlib-imagex capture failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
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
