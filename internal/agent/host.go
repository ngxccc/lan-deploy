package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

// HostAdapter isolates low-level Linux host interactions (hardware probing, shell-free
// command execution, filesystem mounts, free-space queries, and host power actions).
// All deployment business logic (partition planning, restore transport selection, BCD
// patching, bootloader installation, offline registry edits, Post-Install staging,
// and RTC sync) runs once inside AgentRunner and internal/deploy above this seam.
type HostAdapter interface {
	deploy.CommandRunner
	ProbeHardware(serverHost string) contract.ClientRegistration
	FreeBytesAt(path string) uint64
	MountSMB(ctx context.Context, shareURL, username, password, mountPoint string) (unmount func(), err error)
	MountSMBRW(ctx context.Context, shareURL, username, password, mountPoint string) (unmount func(), err error)
	MountNTFS(ctx context.Context, device, mountPoint string) (unmount func(), err error)
	MountFAT(ctx context.Context, device, mountPoint string) (unmount func(), err error)
	PowerAction(ctx context.Context, action contract.PostAction) error
}

// BuildSMBCredentialsContent formats a mount.cifs credentials file payload for username/password,
// splitting optional DOMAIN\user syntax into separate domain and username lines.
func BuildSMBCredentialsContent(username, password string) (string, error) {
	u := strings.TrimSpace(username)
	if u == "" {
		return "", errors.New("SMB username is required when building credentials file")
	}
	if strings.ContainsAny(u, "\r\n\x00") {
		return "", errors.New("SMB username contains invalid control characters")
	}
	if strings.ContainsAny(password, "\r\n\x00") {
		return "", errors.New("SMB password contains invalid control characters")
	}

	var b strings.Builder
	if idx := strings.IndexByte(u, '\\'); idx > 0 && idx < len(u)-1 {
		b.WriteString("domain=")
		b.WriteString(u[:idx])
		b.WriteByte('\n')
		u = u[idx+1:]
	}
	b.WriteString("username=")
	b.WriteString(u)
	b.WriteByte('\n')
	b.WriteString("password=")
	b.WriteString(password)
	b.WriteByte('\n')
	return b.String(), nil
}

// LiveHost executes real Linux hardware probes, mounts, shell-free commands, and power actions.
type LiveHost struct {
	Logf func(string, ...interface{})
}

func (l *LiveHost) log(format string, args ...interface{}) {
	if l.Logf != nil {
		l.Logf(format, args...)
	}
}

func (l *LiveHost) Run(ctx context.Context, spec deploy.CommandSpec) ([]byte, error) {
	return deploy.RunCommand(ctx, spec)
}

func (l *LiveHost) RunStream(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
	return deploy.RunCommandStream(ctx, spec, onLine)
}

func (l *LiveHost) ProbeHardware(serverHost string) contract.ClientRegistration {
	return deploy.ProbeHardware(serverHost)
}

func (l *LiveHost) FreeBytesAt(path string) uint64 {
	return freeBytesAt(path)
}

func (l *LiveHost) ensureCIFSModule(ctx context.Context) error {
	if raw, err := os.ReadFile("/proc/filesystems"); err == nil && deploy.HasKernelFilesystem(string(raw), "cifs") {
		return nil
	}
	out, modErr := l.Run(ctx, deploy.CommandSpec{Name: "modprobe", Args: []string{"cifs"}})
	if raw, err := os.ReadFile("/proc/filesystems"); err == nil && deploy.HasKernelFilesystem(string(raw), "cifs") {
		return nil
	}
	detail := strings.TrimSpace(string(out))
	if detail == "" && modErr != nil {
		detail = modErr.Error()
	}
	if detail == "" {
		detail = "cifs not listed in /proc/filesystems"
	}
	return fmt.Errorf("cifs kernel module unavailable (%s): update bootassets/initramfs.cpio.zst to match bootassets/vmlinuz", detail)
}

func (l *LiveHost) MountSMB(ctx context.Context, shareURL, username, password, mountPoint string) (func(), error) {
	return l.mountSMBMode(ctx, shareURL, username, password, mountPoint, false)
}

func (l *LiveHost) MountSMBRW(ctx context.Context, shareURL, username, password, mountPoint string) (func(), error) {
	return l.mountSMBMode(ctx, shareURL, username, password, mountPoint, true)
}

func (l *LiveHost) mountSMBMode(ctx context.Context, shareURL, username, password, mountPoint string, writable bool) (func(), error) {
	share := contract.NormalizeSMBShareURL(shareURL)
	if share == "" {
		return nil, errors.New("mount SMB: empty share URL")
	}
	if err := l.ensureCIFSModule(ctx); err != nil {
		return nil, fmt.Errorf("mount SMB %s failed: %w", share, err)
	}
	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return nil, fmt.Errorf("create smb mount dir: %w", err)
	}

	accessMode := "ro"
	if writable {
		accessMode = "rw"
	}
	baseOpt := "guest," + accessMode
	if strings.TrimSpace(username) != "" {
		credContent, err := BuildSMBCredentialsContent(username, password)
		if err != nil {
			return nil, fmt.Errorf("prepare SMB credentials: %w", err)
		}
		credFile, err := os.CreateTemp("", "lan-deploy-smb-*")
		if err != nil {
			return nil, fmt.Errorf("create SMB credentials temp file: %w", err)
		}
		credPath := credFile.Name()
		defer func() { _ = os.Remove(credPath) }()
		if err := credFile.Chmod(0o600); err != nil {
			_ = credFile.Close()
			return nil, fmt.Errorf("chmod SMB credentials file: %w", err)
		}
		if _, err := credFile.WriteString(credContent); err != nil {
			_ = credFile.Close()
			return nil, fmt.Errorf("write SMB credentials file: %w", err)
		}
		if err := credFile.Close(); err != nil {
			return nil, fmt.Errorf("close SMB credentials file: %w", err)
		}
		baseOpt = "credentials=" + credPath + "," + accessMode
	}

	var optionAttempts []string
	if writable {
		// Prefer 1 MiB write/read coalescing with default strict caching; dirty page-cache
		// usage is bounded via /proc/sys/vm/dirty_bytes during capture to prevent initramfs OOM
		// without paying cache=none's per-write SMB round-trip penalty.
		optionAttempts = []string{
			baseOpt + ",vers=3.0,wsize=1048576,rsize=1048576",
			baseOpt + ",vers=2.0,wsize=1048576,rsize=1048576",
			baseOpt + ",vers=3.0",
			baseOpt + ",vers=2.0",
			baseOpt,
		}
	} else {
		optionAttempts = []string{
			baseOpt + ",vers=3.0",
			baseOpt + ",vers=2.0",
			baseOpt,
		}
	}
	var errs []string
	for _, opt := range optionAttempts {
		spec := deploy.CommandSpec{
			Name: "mount",
			Args: []string{"-t", "cifs", share, mountPoint, "-o", opt},
		}
		if _, err := l.Run(ctx, spec); err == nil {
			if rawMounts, rErr := os.ReadFile("/proc/mounts"); rErr == nil {
				if negotiated := parseSMBMountOptions(string(rawMounts), mountPoint); negotiated != "" {
					l.log("[AGENT] SMB mount negotiated (%s): %s", mountPoint, negotiated)
				}
			}
			return func() {
				if out, err := deploy.RunCommand(context.Background(), deploy.CommandSpec{Name: "umount", Args: []string{mountPoint}}); err != nil {
					l.log("[AGENT] WARN: umount %s failed: %v (%s)", mountPoint, err, strings.TrimSpace(string(out)))
				}
			}, nil
		} else {
			errs = append(errs, err.Error())
		}
	}
	return nil, fmt.Errorf("mount SMB %s failed: %s", share, strings.Join(errs, " / "))
}

func (l *LiveHost) MountNTFS(ctx context.Context, device, mountPoint string) (func(), error) {
	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return nil, err
	}
	readMounts := func() string {
		raw, err := os.ReadFile("/proc/mounts")
		if err != nil {
			return ""
		}
		return string(raw)
	}
	if err := mountNTFSWritable(ctx, device, mountPoint, l.Run, readMounts, l.log); err != nil {
		return nil, err
	}
	return func() {
		if out, err := deploy.RunCommand(context.Background(), deploy.CommandSpec{Name: "umount", Args: []string{mountPoint}}); err != nil {
			l.log("[AGENT] WARN: umount %s failed: %v (%s)", mountPoint, err, strings.TrimSpace(string(out)))
		}
	}, nil
}

// mountNTFSWritable mounts an NTFS partition read-write with remove_hiberfile so Windows
// Fast Startup images restored via partclone do not silently fall back to read-only.
// If the initial mount fails or falls back to ro in /proc/mounts, it unmounts, runs
// ntfsfix -d to clear the dirty/hibernated NTFS state, and remounts rw.
func mountNTFSWritable(
	ctx context.Context,
	device string,
	mountPoint string,
	run func(context.Context, deploy.CommandSpec) ([]byte, error),
	readMounts func() string,
	logf func(string, ...interface{}),
) error {
	mountSpec := deploy.CommandSpec{
		Name: "ntfs-3g",
		Args: []string{"-o", "rw,remove_hiberfile", device, mountPoint},
	}

	_, firstErr := run(ctx, mountSpec)
	if firstErr == nil {
		if readMounts == nil || !isMountReadOnly(readMounts(), mountPoint) {
			return nil
		}
		if logf != nil {
			logf("[AGENT] WARN: NTFS mount %s (%s) fell back to read-only; unmounting and running ntfsfix -d", device, mountPoint)
		}
		if out, uErr := run(ctx, deploy.CommandSpec{Name: "umount", Args: []string{mountPoint}}); uErr != nil && logf != nil {
			logf("[AGENT] WARN: umount %s before ntfsfix failed: %v (%s)", mountPoint, uErr, strings.TrimSpace(string(out)))
		}
	} else if logf != nil {
		logf("[AGENT] WARN: initial ntfs-3g mount of %s failed (%v); running ntfsfix -d and retrying", device, firstErr)
	}

	if out, fixErr := run(ctx, deploy.CommandSpec{Name: "ntfsfix", Args: []string{"-d", device}}); fixErr != nil && logf != nil {
		logf("[AGENT] WARN: ntfsfix -d %s failed: %v (%s)", device, fixErr, strings.TrimSpace(string(out)))
	}

	if _, retryErr := run(ctx, mountSpec); retryErr != nil {
		return fmt.Errorf("mount NTFS %s after ntfsfix: %w", device, retryErr)
	}
	if readMounts != nil && isMountReadOnly(readMounts(), mountPoint) {
		if out, uErr := run(ctx, deploy.CommandSpec{Name: "umount", Args: []string{mountPoint}}); uErr != nil && logf != nil {
			logf("[AGENT] WARN: umount read-only %s failed: %v (%s)", mountPoint, uErr, strings.TrimSpace(string(out)))
		}
		return fmt.Errorf("mount NTFS %s: mounted read-only even after remove_hiberfile and ntfsfix -d", device)
	}
	return nil
}

// isMountReadOnly reports whether the latest /proc/mounts entry for mountPoint has the "ro" option.
func isMountReadOnly(procMounts, mountPoint string) bool {
	target := filepath.Clean(mountPoint)
	matchedRO := false
	for _, line := range strings.Split(procMounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if filepath.Clean(fields[1]) != target {
			continue
		}
		isRO := false
		for _, opt := range strings.Split(fields[3], ",") {
			if opt == "ro" {
				isRO = true
				break
			}
		}
		matchedRO = isRO
	}
	return matchedRO
}

func (l *LiveHost) MountFAT(ctx context.Context, device, mountPoint string) (func(), error) {
	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return nil, err
	}
	if _, err := l.Run(ctx, deploy.CommandSpec{Name: "mount", Args: []string{device, mountPoint}}); err != nil {
		return nil, fmt.Errorf("mount FAT %s: %w", device, err)
	}
	return func() {
		if out, err := deploy.RunCommand(context.Background(), deploy.CommandSpec{Name: "umount", Args: []string{mountPoint}}); err != nil {
			l.log("[AGENT] WARN: umount %s failed: %v (%s)", mountPoint, err, strings.TrimSpace(string(out)))
		}
	}, nil
}

func (l *LiveHost) PowerAction(_ context.Context, action contract.PostAction) error {
	switch strings.ToLower(strings.TrimSpace(string(action))) {
	case string(contract.PostActionReboot):
		l.log("[AGENT] Executing post-action: reboot")
		syncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = l.Run(syncCtx, deploy.CommandSpec{Name: "sync"})
		cancel()
		if err := kernelSyncAndPower(false); err == nil {
			return nil
		}
		rebCtx, rebCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer rebCancel()
		_, err := l.Run(rebCtx, deploy.CommandSpec{Name: "reboot", Args: []string{"-f"}})
		return err
	case string(contract.PostActionShutdown), "poweroff":
		l.log("[AGENT] Executing post-action: poweroff")
		syncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = l.Run(syncCtx, deploy.CommandSpec{Name: "sync"})
		cancel()
		if err := kernelSyncAndPower(true); err == nil {
			return nil
		}
		powCtx, powCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer powCancel()
		_, err := l.Run(powCtx, deploy.CommandSpec{Name: "poweroff", Args: []string{"-f"}})
		return err
	default:
		l.log("[AGENT] PostAction=%s: staying idle", action)
		return nil
	}
}

// DryRunHost simulates destructive Linux host calls (disk commands, mounts, power actions)
// backed by real temporary mount directories with a minimal Windows tree so
// deploy.InstallBootloader, deploy.PatchOfflineHostname, and deploy.StagePostInstallOnWindows
// execute their real staging and validation paths end-to-end.
type DryRunHost struct {
	MockMAC   string
	MockDisks []contract.DiskInfo
	FreeBytes uint64 // defaults to 16 GiB when 0
	StepDelay time.Duration
	Logf      func(string, ...interface{})
}

func (d *DryRunHost) log(format string, args ...interface{}) {
	if d.Logf != nil {
		d.Logf(format, args...)
	}
}

func (d *DryRunHost) ProbeHardware(serverHost string) contract.ClientRegistration {
	reg := deploy.ProbeHardware(serverHost)
	if strings.TrimSpace(d.MockMAC) != "" {
		reg.MAC = strings.TrimSpace(d.MockMAC)
	} else if reg.MAC == "" {
		reg.MAC = "02:00:00:00:00:01"
	}
	if reg.IP == "" {
		reg.IP = "127.0.0.1"
	}
	if reg.Model == "" {
		reg.Model = "DryRun Virtual PC"
	}
	if reg.CPUModel == "" {
		reg.CPUModel = "Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz"
		reg.CPUCores = 6
		reg.CPUThreads = 12
	}
	if reg.NIC == nil {
		reg.NIC = &contract.NICInfo{Name: "eth0", SpeedMbps: 1000, Driver: "virtio_net"}
	}
	if len(reg.GPUs) == 0 {
		reg.GPUs = []contract.GPUInfo{{VendorID: "8086", DeviceID: "9bc8", Name: "Intel UHD Graphics 630"}}
	}
	if len(d.MockDisks) > 0 {
		reg.Disks = append([]contract.DiskInfo(nil), d.MockDisks...)
	} else {
		reg.Disks = []contract.DiskInfo{{
			Path:      "/dev/sda",
			Model:     "DryRun Virtual SSD 250GB",
			SizeBytes: 250 * 1000 * 1000 * 1000,
			Transport: "sata",
			MediaType: "ssd",
			Removable: false,
			PartTable: "gpt",
		}}
	}
	return reg
}

func (d *DryRunHost) FreeBytesAt(_ string) uint64 {
	if d.FreeBytes > 0 {
		return d.FreeBytes
	}
	return 16 * 1024 * 1024 * 1024
}

func (d *DryRunHost) Run(ctx context.Context, spec deploy.CommandSpec) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	d.log("[DRY-RUN] run: %s", spec.String())
	return nil, nil
}

func (d *DryRunHost) RunStream(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := spec.Validate(); err != nil {
		return err
	}
	d.log("[DRY-RUN] stream: %s", spec.String())

	samples := []string{
		"Progress: 25% Rate: 95.4 MB/s",
		"Progress: 60% Rate: 112.8 MB/s",
		"Progress: 90% Rate: 118.2 MB/s",
		"Progress: 100% Rate: 115.0 MB/s",
	}

	for _, line := range samples {
		if err := ctx.Err(); err != nil {
			return err
		}
		if onLine != nil {
			onLine(line)
		}
		if d.StepDelay > 0 {
			if err := sleepWithContext(ctx, d.StepDelay); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *DryRunHost) MountSMBRW(ctx context.Context, shareURL, username, password, mountPoint string) (func(), error) {
	return d.MountSMB(ctx, shareURL, username, password, mountPoint)
}

func (d *DryRunHost) MountSMB(_ context.Context, shareURL, username, password, mountPoint string) (func(), error) {
	share := contract.NormalizeSMBShareURL(shareURL)
	if share == "" {
		return nil, errors.New("mount SMB: empty share URL")
	}
	authMode := "guest"
	if strings.TrimSpace(username) != "" {
		if _, err := BuildSMBCredentialsContent(username, password); err != nil {
			return nil, fmt.Errorf("prepare SMB credentials: %w", err)
		}
		authMode = "user=" + strings.TrimSpace(username)
	}
	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return nil, err
	}
	d.log("[DRY-RUN] mount SMB %s (%s) -> %s", share, authMode, mountPoint)
	return func() {
		d.log("[DRY-RUN] umount %s", mountPoint)
		_ = os.RemoveAll(mountPoint)
	}, nil
}

func (d *DryRunHost) MountNTFS(_ context.Context, device, mountPoint string) (func(), error) {
	if err := seedDryRunWindowsTree(mountPoint); err != nil {
		return nil, fmt.Errorf("prepare dry-run NTFS mount %s: %w", mountPoint, err)
	}
	d.log("[DRY-RUN] mount NTFS %s -> %s", device, mountPoint)
	return func() {
		d.log("[DRY-RUN] umount %s", mountPoint)
		_ = os.RemoveAll(mountPoint)
	}, nil
}

func (d *DryRunHost) MountFAT(_ context.Context, device, mountPoint string) (func(), error) {
	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return nil, err
	}
	d.log("[DRY-RUN] mount FAT %s -> %s", device, mountPoint)
	return func() {
		d.log("[DRY-RUN] umount %s", mountPoint)
		_ = os.RemoveAll(mountPoint)
	}, nil
}

func (d *DryRunHost) PowerAction(_ context.Context, action contract.PostAction) error {
	d.log("[DRY-RUN] PostAction=%s (skipping host power action)", action)
	return nil
}

// seedDryRunWindowsTree creates a minimal synthetic Windows directory skeleton inside mountPoint
// so deploy.InstallBootloader, deploy.PatchOfflineHostname, and deploy.StagePostInstallOnWindows
// exercise their real file copy, manifest rendering, and hook installation paths in dry-run mode.
func seedDryRunWindowsTree(mountPoint string) error {
	dirs := []string{
		filepath.Join(mountPoint, "Windows", "Boot", "EFI"),
		filepath.Join(mountPoint, "Windows", "Boot", "PCAT"),
		filepath.Join(mountPoint, "Windows", "System32", "config"),
		filepath.Join(mountPoint, "Windows", "Setup", "Scripts"),
		filepath.Join(mountPoint, "ProgramData"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	files := map[string][]byte{
		filepath.Join(mountPoint, "Windows", "Boot", "EFI", "bootmgfw.efi"):    []byte("DRYRUN-EFI"),
		filepath.Join(mountPoint, "Windows", "Boot", "PCAT", "bootmgr"):        []byte("DRYRUN-BOOTMGR"),
		filepath.Join(mountPoint, "Windows", "System32", "config", "SYSTEM"):   []byte("regf"),
		filepath.Join(mountPoint, "Windows", "System32", "config", "SOFTWARE"): []byte("regf"),
	}
	for path, data := range files {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
