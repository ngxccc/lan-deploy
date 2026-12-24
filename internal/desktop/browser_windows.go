//go:build windows

package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	browserLaunchTimeout = 10 * time.Second

	processQueryLimitedInformation = 0x1000
	tokenDuplicate                 = 0x0002
	// TOKEN_ASSIGN_PRIMARY | TOKEN_DUPLICATE | TOKEN_QUERY | TOKEN_ADJUST_DEFAULT | TOKEN_ADJUST_SESSIONID
	tokenPrimaryAccess    = 0x0001 | 0x0002 | 0x0008 | 0x0080 | 0x0100
	securityImpersonation = 2
	tokenPrimary          = 1
)

var (
	modUser32                   = syscall.NewLazyDLL("user32.dll")
	procGetShellWindow          = modUser32.NewProc("GetShellWindow")
	procGetWindowThreadProcess  = modUser32.NewProc("GetWindowThreadProcessId")
	modAdvapi32                 = syscall.NewLazyDLL("advapi32.dll")
	procDuplicateTokenEx        = modAdvapi32.NewProc("DuplicateTokenEx")
	procCreateProcessWithTokenW = modAdvapi32.NewProc("CreateProcessWithTokenW")
)

// OpenDefaultBrowser opens url in the user's non-elevated default browser session.
// When lan-deploy.exe runs elevated as Administrator, it duplicates the desktop shell's
// medium-integrity token and launches rundll32 url.dll,FileProtocolHandler via
// CreateProcessWithTokenW so Chrome/Edge opens a new tab in the existing user profile.
// Falls back to direct rundll32 url.dll when already non-elevated or when no shell window exists.
func OpenDefaultBrowser(url string) error {
	cleanURL := strings.TrimSpace(url)
	if cleanURL == "" {
		return errors.New("không thể mở trình duyệt mặc định: URL rỗng")
	}
	if err := openBrowserAsDesktopUser(cleanURL); err == nil {
		return nil
	}
	if err := startDetached("rundll32", "url.dll,FileProtocolHandler", cleanURL); err != nil {
		return fmt.Errorf("không thể mở trình duyệt mặc định: %w", err)
	}
	return nil
}

func openBrowserAsDesktopUser(url string) error {
	hwnd, _, _ := procGetShellWindow.Call()
	if hwnd == 0 {
		return errors.New("no desktop shell window")
	}

	var shellPID uint32
	_, _, _ = procGetWindowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&shellPID)))
	if shellPID == 0 {
		return errors.New("shell window has no process id")
	}

	shellProc, err := syscall.OpenProcess(processQueryLimitedInformation, false, shellPID)
	if err != nil {
		return err
	}
	defer func() { _ = syscall.CloseHandle(shellProc) }()

	var shellToken syscall.Token
	if err := syscall.OpenProcessToken(shellProc, tokenDuplicate, &shellToken); err != nil {
		return err
	}
	defer func() { _ = shellToken.Close() }()

	var primaryToken syscall.Token
	r1, _, dupErr := procDuplicateTokenEx.Call(
		uintptr(shellToken),
		tokenPrimaryAccess,
		0,
		securityImpersonation,
		tokenPrimary,
		uintptr(unsafe.Pointer(&primaryToken)),
	)
	if r1 == 0 {
		return dupErr
	}
	defer func() { _ = primaryToken.Close() }()

	appPath := resolveRundll32Path(os.Getenv("SystemRoot"))
	cmdLine := buildRundll32CommandLine(appPath, url)
	cmdLineUTF16, err := syscall.UTF16FromString(cmdLine)
	if err != nil {
		return err
	}

	var appUTF16 *uint16
	if appPath != "" {
		appUTF16, err = syscall.UTF16PtrFromString(appPath)
		if err != nil {
			return err
		}
	}

	var si syscall.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi syscall.ProcessInformation
	r1, _, createErr := procCreateProcessWithTokenW.Call(
		uintptr(primaryToken),
		0,
		uintptr(unsafe.Pointer(appUTF16)),
		uintptr(unsafe.Pointer(&cmdLineUTF16[0])),
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&si)),
		uintptr(unsafe.Pointer(&pi)),
	)
	if r1 == 0 {
		return createErr
	}
	_ = syscall.CloseHandle(pi.Thread)
	_ = syscall.CloseHandle(pi.Process)
	return nil
}

func resolveRundll32Path(systemRoot string) string {
	root := strings.TrimSpace(systemRoot)
	if root == "" {
		return ""
	}
	return filepath.Join(root, "System32", "rundll32.exe")
}

func buildRundll32CommandLine(appPath, url string) string {
	exe := "rundll32.exe"
	if strings.TrimSpace(appPath) != "" {
		exe = syscall.EscapeArg(appPath)
	}
	return fmt.Sprintf("%s url.dll,FileProtocolHandler %s", exe, syscall.EscapeArg(url))
}

func startDetached(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), browserLaunchTimeout)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	go func() {
		defer cancel()
		_ = cmd.Wait()
	}()
	return nil
}
