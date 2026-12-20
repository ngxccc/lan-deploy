package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

func (r *AgentRunner) discoverWindowsPartition(ctx context.Context, explicitPart string) (LinuxPartitionCandidate, error) {
	if r.dryRun {
		part := strings.TrimSpace(explicitPart)
		if part == "" {
			part = "/dev/sda3"
		}
		return LinuxPartitionCandidate{
			Path:      part,
			FSType:    "ntfs",
			Size:      "100G",
			Label:     "Windows",
			HasKernel: true,
		}, nil
	}

	out, err := r.host.Run(ctx, deploy.CommandSpec{Name: "lsblk", Args: []string{"-P", "-o", "NAME,PATH,FSTYPE,SIZE,LABEL"}})
	if err != nil {
		return LinuxPartitionCandidate{}, fmt.Errorf("discover partitions via lsblk: %w", err)
	}
	rawCands := ParseLSBLKPairs(string(out))

	probeMount := filepath.Join(r.workDir, "capture_probe_mnt")
	var inspected []LinuxPartitionCandidate
	for _, c := range rawCands {
		if c.BitLocker {
			inspected = append(inspected, c)
			continue
		}
		if !strings.EqualFold(c.FSType, "ntfs") {
			continue
		}
		unmount, mErr := r.host.MountNTFS(ctx, c.Path, probeMount)
		if mErr != nil {
			// If ntfs-3g refuses to mount because of hibernation/dirty state, surface as Hibernated.
			lowerErr := strings.ToLower(mErr.Error())
			if strings.Contains(lowerErr, "hibernat") || strings.Contains(lowerErr, "unsafe state") {
				c.HasKernel = true
				c.Hibernated = true
				inspected = append(inspected, c)
			}
			continue
		}
		if _, statErr := os.Stat(filepath.Join(probeMount, "Windows", "System32", "ntoskrnl.exe")); statErr == nil {
			c.HasKernel = true
		}
		if _, statErr := os.Stat(filepath.Join(probeMount, "hiberfil.sys")); statErr == nil {
			c.Hibernated = true
		}
		unmount()
		inspected = append(inspected, c)
	}
	return SelectLinuxWindowsPartition(inspected, explicitPart)
}

// ExecuteCapture mounts the writable captures/ SMB share and captures the discovered Windows NTFS
// partition into a standard DISM-compatible .wim/.esd file via wimlib-imagex.
func (r *AgentRunner) ExecuteCapture(
	ctx context.Context,
	clientID string,
	_ contract.ClientRegistration,
	task *contract.CaptureTask,
) error {
	if task == nil {
		return fmt.Errorf("nil capture task")
	}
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
	part, err := r.discoverWindowsPartition(ctx, task.SourcePartition)
	if err != nil {
		return err
	}
	r.log("[CAPTURE] Selected Windows partition: %s (%s)", part.Path, part.Label)

	report(15, fmt.Sprintf("Đang kết nối SMB captures/ (%s)...", task.CaptureSMBURL))
	smbMount := filepath.Join(r.workDir, "captures_mnt")
	unmountSMB, err := r.host.MountSMBRW(ctx, task.CaptureSMBURL, task.CaptureSMBUser, task.CaptureSMBPass, smbMount)
	if err != nil {
		return fmt.Errorf("mount writable captures SMB share %s: %w", task.CaptureSMBURL, err)
	}
	defer unmountSMB()

	cfgPath := filepath.Join(r.workDir, "wimlib-capture.cfg")
	if err := os.WriteFile(cfgPath, []byte(imager.DefaultWimScriptINI(nil)), 0o644); err != nil {
		return fmt.Errorf("write wimlib exclusion config: %w", err)
	}
	defer func() { _ = os.Remove(cfgPath) }()

	outFile := filepath.Join(smbMount, task.OutputName)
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
