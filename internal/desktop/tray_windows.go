//go:build windows

package desktop

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	shell32DLL                 = syscall.NewLazyDLL("shell32.dll")
	procGetModuleHandleW       = kernel32DLL.NewProc("GetModuleHandleW")
	procRegisterClassExW       = user32DLL.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32DLL.NewProc("CreateWindowExW")
	procDestroyWindow          = user32DLL.NewProc("DestroyWindow")
	procDefWindowProcW         = user32DLL.NewProc("DefWindowProcW")
	procGetMessageW            = user32DLL.NewProc("GetMessageW")
	procTranslateMessage       = user32DLL.NewProc("TranslateMessage")
	procDispatchMessageW       = user32DLL.NewProc("DispatchMessageW")
	procPostMessageW           = user32DLL.NewProc("PostMessageW")
	procPostQuitMessage        = user32DLL.NewProc("PostQuitMessage")
	procRegisterWindowMessageW = user32DLL.NewProc("RegisterWindowMessageW")
	procLoadIconW              = user32DLL.NewProc("LoadIconW")
	procCreateIconFromResEx    = user32DLL.NewProc("CreateIconFromResourceEx")
	procDestroyIcon            = user32DLL.NewProc("DestroyIcon")
	procCreatePopupMenu        = user32DLL.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32DLL.NewProc("AppendMenuW")
	procSetMenuDefaultItem     = user32DLL.NewProc("SetMenuDefaultItem")
	procTrackPopupMenu         = user32DLL.NewProc("TrackPopupMenu")
	procDestroyMenu            = user32DLL.NewProc("DestroyMenu")
	procGetCursorPos           = user32DLL.NewProc("GetCursorPos")
	procSetForegroundWindow    = user32DLL.NewProc("SetForegroundWindow")
	procShellNotifyIconW       = shell32DLL.NewProc("Shell_NotifyIconW")
)

const (
	wmNull           = 0x0000
	wmDestroy        = 0x0002
	wmClose          = 0x0010
	wmContextMenu    = 0x007B
	wmCommand        = 0x0111
	wmLButtonUp      = 0x0202
	wmLButtonDblClk  = 0x0203
	wmRButtonUp      = 0x0205
	wmTrayIcon       = 0x8001 // WM_APP + 1

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010
	niifInfo   = 0x00000001

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfDisabled  = 0x00000002
	mfSeparator = 0x00000800

	tpmLeftAlign   = 0x0000
	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020

	idiApplication = 32512

	cmdOpenApp       = 1001
	cmdOpenBrowser   = 1002
	cmdCopyLAN       = 1003
	cmdToggleConsole = 1004
	cmdQuit          = 1005
)

type point struct {
	x int32
	y int32
}

type winMsg struct {
	hWnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uTimeoutOrVer    uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         [16]byte
	hBalloonIcon     uintptr
}

type winTrayInstance struct {
	cfg       TrayConfig
	hwnd      uintptr
	hIcon     uintptr
	ownsIcon  bool
	iconAdded bool
}

var (
	trayClassOnce     sync.Once
	trayClassNamePtr  *uint16
	trayClassErr      error
	msgTaskbarCreated uint32

	trayMu        sync.RWMutex
	trayInstances = map[uintptr]*winTrayInstance{}
	trayWndProcCB = syscall.NewCallback(trayWndProc)
)

func ensureTrayWindowClass(hInstance uintptr) (*uint16, error) {
	trayClassOnce.Do(func() {
		name, err := syscall.UTF16PtrFromString("LanDeployTrayWindowClass")
		if err != nil {
			trayClassErr = err
			return
		}
		trayClassNamePtr = name

		if tbMsg, err := syscall.UTF16PtrFromString("TaskbarCreated"); err == nil {
			r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbMsg)))
			msgTaskbarCreated = uint32(r)
		}

		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   trayWndProcCB,
			hInstance:     hInstance,
			lpszClassName: trayClassNamePtr,
		}
		atom, _, regErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			trayClassErr = fmt.Errorf("RegisterClassExW: %w", regErr)
		}
	})
	return trayClassNamePtr, trayClassErr
}

// StartTray registers a native Win32 system tray icon and message loop on a dedicated OS thread.
// It waits until the tray icon is registered (or fails), and cleans up automatically when ctx is cancelled.
func StartTray(ctx context.Context, cfg TrayConfig) (<-chan struct{}, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	readyCh := make(chan error, 1)
	doneCh := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(doneCh)

		hInstance, _, _ := procGetModuleHandleW.Call(0)
		className, err := ensureTrayWindowClass(hInstance)
		if err != nil {
			readyCh <- err
			return
		}

		titlePtr, _ := syscall.UTF16PtrFromString("LAN Deploy Tray")
		hwnd, _, createErr := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(titlePtr)),
			0,
			0, 0, 0, 0,
			0, 0,
			hInstance,
			0,
		)
		if hwnd == 0 {
			readyCh <- fmt.Errorf("CreateWindowExW: %w", createErr)
			return
		}

		hIcon, ownsIcon := createTrayIcon(cfg.PXEActive)
		inst := &winTrayInstance{
			cfg:      cfg,
			hwnd:     hwnd,
			hIcon:    hIcon,
			ownsIcon: ownsIcon,
		}

		trayMu.Lock()
		trayInstances[hwnd] = inst
		trayMu.Unlock()

		defer func() {
			inst.removeIcon()
			trayMu.Lock()
			delete(trayInstances, hwnd)
			trayMu.Unlock()
			if inst.ownsIcon && inst.hIcon != 0 {
				procDestroyIcon.Call(inst.hIcon)
			}
		}()

		if !inst.addIcon() {
			procDestroyWindow.Call(hwnd)
			readyCh <- fmt.Errorf("%w: Shell_NotifyIconW(NIM_ADD) failed", ErrTrayUnavailable)
			return
		}

		if cfg.HideConsole {
			SetConsoleVisible(false)
		}

		readyCh <- nil

		stopWatch := make(chan struct{})
		defer close(stopWatch)
		go func() {
			select {
			case <-ctx.Done():
				procPostMessageW.Call(hwnd, wmClose, 0, 0)
			case <-stopWatch:
			}
		}()

		var msg winMsg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}()

	if err := <-readyCh; err != nil {
		<-doneCh
		return doneCh, err
	}
	return doneCh, nil
}

func createTrayIcon(pxeActive bool) (uintptr, bool) {
	if pngBytes, err := BuildTrayIconPNG(pxeActive); err == nil && len(pngBytes) > 0 {
		hIcon, _, _ := procCreateIconFromResEx.Call(
			uintptr(unsafe.Pointer(&pngBytes[0])),
			uintptr(len(pngBytes)),
			1,          // TRUE = icon
			0x00030000, // version
			32, 32,
			0,
		)
		if hIcon != 0 {
			return hIcon, true
		}
	}
	hIcon, _, _ := procLoadIconW.Call(0, idiApplication)
	return hIcon, false
}

func (inst *winTrayInstance) baseNID() notifyIconDataW {
	nid := notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             inst.hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmTrayIcon,
		hIcon:            inst.hIcon,
	}
	copyUTF16(nid.szTip[:], FormatTrayTooltip(inst.cfg.ServerAddr, inst.cfg.ModeLabel, inst.cfg.PXEActive))
	return nid
}

func (inst *winTrayInstance) addIcon() bool {
	nid := inst.baseNID()
	r, _, _ := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	inst.iconAdded = r != 0
	return inst.iconAdded
}

func (inst *winTrayInstance) removeIcon() {
	if !inst.iconAdded {
		return
	}
	nid := notifyIconDataW{
		cbSize: uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:   inst.hwnd,
		uID:    1,
	}
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	inst.iconAdded = false
}

func (inst *winTrayInstance) showBalloon(title, body string) {
	if !inst.iconAdded {
		return
	}
	nid := inst.baseNID()
	nid.uFlags |= nifInfo
	nid.dwInfoFlags = niifInfo
	copyUTF16(nid.szInfoTitle[:], title)
	copyUTF16(nid.szInfo[:], body)
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (inst *winTrayInstance) showContextMenu() {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	appendMenuItem := func(flags uintptr, id uintptr, label string) {
		var ptr uintptr
		if label != "" {
			u16, err := syscall.UTF16PtrFromString(label)
			if err != nil {
				return
			}
			ptr = uintptr(unsafe.Pointer(u16))
		}
		procAppendMenuW.Call(hMenu, flags, id, ptr)
	}

	pxeText := "PXE: Đang chạy"
	if !inst.cfg.PXEActive {
		pxeText = "PXE: Tắt (-no-pxe)"
	}
	statusLine := pxeText
	if inst.cfg.ModeLabel != "" {
		statusLine = fmt.Sprintf("%s (%s)", pxeText, inst.cfg.ModeLabel)
	}

	appendMenuItem(mfString|mfDisabled|mfGrayed, 0, fmt.Sprintf("LAN Deploy — %s", inst.cfg.ServerAddr))
	appendMenuItem(mfString|mfDisabled|mfGrayed, 0, statusLine)
	appendMenuItem(mfSeparator, 0, "")
	appendMenuItem(mfString, cmdOpenApp, "Mở ứng dụng (App Window)")
	procSetMenuDefaultItem.Call(hMenu, cmdOpenApp, 0)
	appendMenuItem(mfString, cmdOpenBrowser, "Mở bằng trình duyệt mặc định")
	if inst.cfg.LANURL != "" {
		appendMenuItem(mfString, cmdCopyLAN, fmt.Sprintf("Sao chép địa chỉ LAN (%s)", inst.cfg.LANURL))
	}
	if HasConsoleWindow() {
		if IsConsoleVisible() {
			appendMenuItem(mfString, cmdToggleConsole, "Ẩn cửa sổ Console")
		} else {
			appendMenuItem(mfString, cmdToggleConsole, "Hiện cửa sổ Console")
		}
	}
	appendMenuItem(mfSeparator, 0, "")
	appendMenuItem(mfString, cmdQuit, "Dừng máy chủ && Thoát")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(inst.hwnd)
	procTrackPopupMenu.Call(
		hMenu,
		tpmLeftAlign|tpmBottomAlign|tpmRightButton,
		uintptr(pt.x),
		uintptr(pt.y),
		0,
		inst.hwnd,
		0,
	)
	procPostMessageW.Call(inst.hwnd, wmNull, 0, 0)
}

func (inst *winTrayInstance) handleCommand(cmdID uint16) {
	switch cmdID {
	case cmdOpenApp:
		if inst.cfg.OnOpenApp != nil {
			go inst.cfg.OnOpenApp()
		}
	case cmdOpenBrowser:
		if inst.cfg.OnOpenWeb != nil {
			go inst.cfg.OnOpenWeb()
		}
	case cmdCopyLAN:
		if inst.cfg.LANURL != "" {
			if err := CopyToClipboard(inst.cfg.LANURL); err == nil {
				inst.showBalloon("LAN Deploy", "Đã sao chép: "+inst.cfg.LANURL)
			} else if inst.cfg.Logf != nil {
				inst.cfg.Logf("[Tray] Không thể sao chép địa chỉ LAN: %v", err)
			}
		}
	case cmdToggleConsole:
		SetConsoleVisible(!IsConsoleVisible())
	case cmdQuit:
		if inst.cfg.OnQuit != nil {
			go inst.cfg.OnQuit()
		}
	}
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	trayMu.RLock()
	inst := trayInstances[hwnd]
	trayMu.RUnlock()

	if inst != nil {
		if msgTaskbarCreated != 0 && msg == msgTaskbarCreated {
			inst.addIcon()
			return 0
		}
		switch msg {
		case wmTrayIcon:
			switch uint32(lParam) {
			case wmLButtonUp, wmLButtonDblClk:
				if inst.cfg.OnOpenApp != nil {
					go inst.cfg.OnOpenApp()
				}
				return 0
			case wmRButtonUp, wmContextMenu:
				inst.showContextMenu()
				return 0
			}
		case wmCommand:
			inst.handleCommand(uint16(wParam & 0xFFFF))
			return 0
		case wmClose:
			inst.removeIcon()
			procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			procPostQuitMessage.Call(0)
			return 0
		}
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

func copyUTF16(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	encoded := utf16.Encode([]rune(s))
	maxLen := len(dst) - 1
	if len(encoded) > maxLen {
		encoded = encoded[:maxLen]
	}
	copy(dst, encoded)
	dst[len(encoded)] = 0
}
