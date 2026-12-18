//go:build windows

package hostops

import (
	"fmt"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestGetAndSetRegistryDWORDRoundTripHKCU(t *testing.T) {
	subKey := fmt.Sprintf(`Software\LanDeployUnitTest-%d`, time.Now().UnixNano())
	const valueName = "TestDWORD"
	const wantVal uint32 = 0x12345678

	t.Cleanup(func() {
		procRegDeleteKeyW := advapi32DLL.NewProc("RegDeleteKeyW")
		if p, err := syscall.UTF16PtrFromString(subKey); err == nil {
			_, _, _ = procRegDeleteKeyW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(p)))
		}
	})

	// Missing key returns exists=false, err=nil.
	if _, exists, err := GetRegistryDWORD("HKCU", subKey, valueName); err != nil || exists {
		t.Fatalf("missing key: exists=%v err=%v, want false/nil", exists, err)
	}

	if err := SetRegistryDWORD("HKCU", subKey, valueName, wantVal); err != nil {
		t.Fatalf("SetRegistryDWORD failed: %v", err)
	}

	got, exists, err := GetRegistryDWORD("HKCU", subKey, valueName)
	if err != nil || !exists {
		t.Fatalf("GetRegistryDWORD failed: exists=%v err=%v", exists, err)
	}
	if got != wantVal {
		t.Fatalf("got 0x%x, want 0x%x", got, wantVal)
	}

	// Missing value under existing key returns exists=false, err=nil.
	if _, exists, err := GetRegistryDWORD("HKCU", subKey, "NoSuchValue"); err != nil || exists {
		t.Fatalf("missing value: exists=%v err=%v, want false/nil", exists, err)
	}
}
