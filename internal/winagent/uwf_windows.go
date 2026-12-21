//go:build windows

package winagent

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"lan-deploy/internal/contract"
)

func uwfmgrPath() string {
	sysRoot := os.Getenv("SystemRoot")
	if strings.TrimSpace(sysRoot) == "" {
		sysRoot = `C:\Windows`
	}
	return filepath.Join(sysRoot, "System32", "uwfmgr.exe")
}

func detectUWFState(osVersion string) string {
	if !ParseUWFEditionSupported(osVersion) {
		return contract.UWFStateUnsupported
	}
	exe := uwfmgrPath()
	if _, err := os.Stat(exe); err != nil {
		return contract.UWFStateNotInstalled
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, "get-config").CombinedOutput()
	if err != nil && len(out) == 0 {
		return contract.UWFStateDisabled
	}
	st := ParseUWFGetConfig(string(out))
	if st == contract.UWFStateUnknown {
		return contract.UWFStateDisabled
	}
	return st
}

func runUWFStep(ctx context.Context, out io.Writer, name string, args ...string) error {
	_, _ = fmt.Fprintf(out, "> %s %s\n", name, strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = out
	cmd.Stderr = out
	return cmd.Run()
}

func applyUWFFreeze(ctx context.Context, osVersion string, out io.Writer) (string, bool, error) {
	if !ParseUWFEditionSupported(osVersion) {
		return contract.UWFStateUnsupported, false, fmt.Errorf("phiên bản Windows hiện tại (%s) không hỗ trợ Unified Write Filter (chỉ hỗ trợ Enterprise / Education / IoT LTSC)", osVersion)
	}
	exe := uwfmgrPath()
	if _, err := os.Stat(exe); err != nil {
		_, _ = fmt.Fprintln(out, "[UWF] Tính năng Client-UnifiedWriteFilter chưa cài — đang bật qua DISM...")
		if err := runUWFStep(ctx, out, "dism.exe", "/Online", "/Enable-Feature", "/FeatureName:Client-UnifiedWriteFilter", "/All", "/NoRestart"); err != nil {
			return contract.UWFStateNotInstalled, false, fmt.Errorf("không thể bật tính năng Client-UnifiedWriteFilter qua DISM: %w", err)
		}
		if _, statErr := os.Stat(exe); statErr != nil {
			_, _ = fmt.Fprintln(out, "[UWF] Đã bật tính năng UWF. Cần khởi động lại máy rồi bấm 'Bật đóng băng (UWF)' thêm 1 lần để khóa ổ C:.")
			return contract.UWFStatePendingEnable, true, nil
		}
	}

	// Microsoft Learn: Fast Startup must be disabled so shutdown clears the UWF overlay cleanly.
	_ = runUWFStep(ctx, out, "reg.exe", "add", `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Power`, "/v", "HiberbootEnabled", "/t", "REG_DWORD", "/d", "0", "/f")
	// Use Disk overlay (4096 MB) to prevent RAM exhaustion on 4-8 GB lab PCs.
	_ = runUWFStep(ctx, out, exe, "overlay", "set-type", "Disk")
	_ = runUWFStep(ctx, out, exe, "overlay", "set-size", "4096")
	// Exclude LanDeploy Agent directory so config & self-updates persist across frozen reboots.
	_ = runUWFStep(ctx, out, exe, "file", "add-exclusion", contract.PostInstallWindowsBaseDir)

	if err := runUWFStep(ctx, out, exe, "volume", "protect", "C:"); err != nil {
		return contract.UWFStateDisabled, false, fmt.Errorf("không thể bảo vệ ổ C: bằng UWF: %w", err)
	}
	if err := runUWFStep(ctx, out, exe, "filter", "enable"); err != nil {
		return contract.UWFStateDisabled, false, fmt.Errorf("không thể bật bộ lọc UWF: %w", err)
	}
	_, _ = fmt.Fprintln(out, "[UWF] Đã cấu hình đóng băng ổ C: (Disk Overlay 4096 MB, loại trừ C:\\ProgramData\\LanDeploy). Đang khởi động lại để kích hoạt...")
	return contract.UWFStatePendingEnable, true, nil
}

func applyUWFUnfreeze(ctx context.Context, osVersion string, out io.Writer) (string, bool, error) {
	if !ParseUWFEditionSupported(osVersion) {
		return contract.UWFStateUnsupported, false, fmt.Errorf("phiên bản Windows hiện tại (%s) không hỗ trợ Unified Write Filter", osVersion)
	}
	exe := uwfmgrPath()
	if _, err := os.Stat(exe); err != nil {
		return contract.UWFStateNotInstalled, false, fmt.Errorf("chưa cài đặt tính năng Unified Write Filter (uwfmgr.exe không tồn tại)")
	}
	if err := runUWFStep(ctx, out, exe, "filter", "disable"); err != nil {
		return contract.UWFStateEnabled, false, fmt.Errorf("không thể tắt bộ lọc UWF: %w", err)
	}
	_, _ = fmt.Fprintln(out, "[UWF] Đã tắt đóng băng UWF. Đang khởi động lại máy để mở băng...")
	return contract.UWFStatePendingDisable, true, nil
}
