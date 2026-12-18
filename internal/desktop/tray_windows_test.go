//go:build windows

package desktop

import (
	"context"
	"errors"
	"testing"
	"time"
	"unsafe"
)

func TestWin32StructLayoutsAndIconCreation(t *testing.T) {
	if got := unsafe.Sizeof(notifyIconDataW{}); got != 976 {
		t.Fatalf("sizeof(NOTIFYICONDATAW) = %d, want 976 on amd64", got)
	}
	if got := unsafe.Sizeof(wndClassExW{}); got != 80 {
		t.Fatalf("sizeof(WNDCLASSEXW) = %d, want 80 on amd64", got)
	}
	if got := unsafe.Sizeof(winMsg{}); got != 48 {
		t.Fatalf("sizeof(MSG) = %d, want 48 on amd64", got)
	}

	for _, active := range []bool{true, false} {
		hIcon, owns := createTrayIcon(active)
		if hIcon == 0 {
			t.Fatalf("createTrayIcon(%v) returned null HICON", active)
		}
		if owns {
			procDestroyIcon.Call(hIcon)
		}
	}
}

func TestStartTrayLifecycleOnWindows(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done, err := StartTray(ctx, TrayConfig{
		LocalURL:   "http://127.0.0.1:8080",
		LANURL:     "http://127.0.0.1:8080",
		ServerAddr: "127.0.0.1:8080",
		ModeLabel:  "ProxyDHCP",
		PXEActive:  true,
	})
	if err != nil {
		if errors.Is(err, ErrTrayUnavailable) {
			t.Logf("headless Windows session has no taskbar shell (expected in CI): %v", err)
			return
		}
		t.Fatalf("unexpected StartTray error: %v", err)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("StartTray did not exit cleanly after context cancellation")
	}
}
