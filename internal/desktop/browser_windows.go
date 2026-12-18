//go:build windows

package desktop

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	kernel32DLL            = syscall.NewLazyDLL("kernel32.dll")
	user32DLL              = syscall.NewLazyDLL("user32.dll")
	procGetConsoleWindow   = kernel32DLL.NewProc("GetConsoleWindow")
	procGetConsoleProcList = kernel32DLL.NewProc("GetConsoleProcessList")
	procGlobalAlloc        = kernel32DLL.NewProc("GlobalAlloc")
	procGlobalLock         = kernel32DLL.NewProc("GlobalLock")
	procGlobalUnlock       = kernel32DLL.NewProc("GlobalUnlock")
	procGlobalFree         = kernel32DLL.NewProc("GlobalFree")
	procRtlMoveMemory      = kernel32DLL.NewProc("RtlMoveMemory")
	procShowWindow         = user32DLL.NewProc("ShowWindow")
	procIsWindowVisible    = user32DLL.NewProc("IsWindowVisible")
	procOpenClipboard      = user32DLL.NewProc("OpenClipboard")
	procEmptyClipboard     = user32DLL.NewProc("EmptyClipboard")
	procSetClipboardData   = user32DLL.NewProc("SetClipboardData")
	procCloseClipboard     = user32DLL.NewProc("CloseClipboard")
)

const (
	swHide        = 0
	swShow        = 5
	gmemMoveable  = 0x0002
	cfUnicodeText = 13
)

// LaunchedByDoubleClick reports whether lan-deploy.exe owns a dedicated console window
// created exclusively for it (i.e. double-clicked from Windows Explorer, not run inside
// an existing PowerShell/CMD terminal).
func LaunchedByDoubleClick() bool {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return false
	}
	var pids [4]uint32
	n, _, _ := procGetConsoleProcList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return n == 1
}

// IsConsoleVisible reports whether the process's console window is currently visible.
func IsConsoleVisible() bool {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return false
	}
	r, _, _ := procIsWindowVisible.Call(hwnd)
	return r != 0
}

// SetConsoleVisible hides or shows the process's attached console window on Windows.
func SetConsoleVisible(visible bool) bool {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return false
	}
	cmd := uintptr(swHide)
	if visible {
		cmd = uintptr(swShow)
	}
	procShowWindow.Call(hwnd, cmd)
	return true
}

// HasConsoleWindow reports whether this process currently has an attached Win32 console window.
func HasConsoleWindow() bool {
	hwnd, _, _ := procGetConsoleWindow.Call()
	return hwnd != 0
}

// OpenAppWindow launches url in a standalone Chromium app window (Edge -> Chrome -> Brave),
// falling back to the system default browser if none are installed.
func OpenAppWindow(url string) (string, error) {
	spec, ok := ResolveAppBrowser(url, windowsBrowserCandidates(), fileExists)
	if ok {
		cmd := exec.Command(spec.Path, spec.Args...)
		if err := cmd.Start(); err == nil {
			go func() { _ = cmd.Wait() }()
			return spec.Name + " (--app)", nil
		}
	}
	if err := OpenDefaultBrowser(url); err != nil {
		return "", err
	}
	return "trình duyệt mặc định", nil
}

// OpenDefaultBrowser opens url in the user's configured default browser via rundll32 url.dll.
func OpenDefaultBrowser(url string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("không thể mở trình duyệt mặc định: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// CopyToClipboard copies UTF-16 text into the Windows clipboard natively via user32/kernel32.
func CopyToClipboard(text string) error {
	encoded := utf16.Encode([]rune(text + "\x00"))
	byteLen := uintptr(len(encoded) * 2)

	r, _, err := procOpenClipboard.Call(0)
	if r == 0 {
		return fmt.Errorf("OpenClipboard: %w", err)
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()

	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return fmt.Errorf("GlobalAlloc: %w", err)
	}
	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("GlobalLock: %w", err)
	}
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&encoded[0])), byteLen)
	procGlobalUnlock.Call(hMem)

	res, _, err := procSetClipboardData.Call(cfUnicodeText, hMem)
	if res == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("SetClipboardData: %w", err)
	}
	// Ownership of hMem transfers to the system after SetClipboardData succeeds.
	return nil
}

func windowsBrowserCandidates() []BrowserCandidate {
	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	localApp := os.Getenv("LocalAppData")

	var out []BrowserCandidate
	add := func(name, p string) {
		if p != "" {
			out = append(out, BrowserCandidate{Name: name, Path: p})
		}
	}

	// 1. Microsoft Edge (preinstalled on Windows 10/11)
	if pf86 != "" {
		add("Microsoft Edge", filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"))
	}
	if pf != "" {
		add("Microsoft Edge", filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"))
	}
	if localApp != "" {
		add("Microsoft Edge", filepath.Join(localApp, "Microsoft", "Edge", "Application", "msedge.exe"))
	}
	if p, err := exec.LookPath("msedge.exe"); err == nil {
		add("Microsoft Edge", p)
	}

	// 2. Google Chrome
	if pf != "" {
		add("Google Chrome", filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"))
	}
	if pf86 != "" {
		add("Google Chrome", filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"))
	}
	if localApp != "" {
		add("Google Chrome", filepath.Join(localApp, "Google", "Chrome", "Application", "chrome.exe"))
	}
	if p, err := exec.LookPath("chrome.exe"); err == nil {
		add("Google Chrome", p)
	}

	// 3. Brave Browser
	if pf != "" {
		add("Brave", filepath.Join(pf, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"))
	}
	if localApp != "" {
		add("Brave", filepath.Join(localApp, "BraveSoftware", "Brave-Browser", "Application", "brave.exe"))
	}
	if p, err := exec.LookPath("brave.exe"); err == nil {
		add("Brave", p)
	}

	return out
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
