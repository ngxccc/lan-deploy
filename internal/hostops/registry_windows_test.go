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

func TestSetRegistryStringRoundTripHKCU(t *testing.T) {
	subKey := fmt.Sprintf(`Software\LanDeployUnitTestStr-%d`, time.Now().UnixNano())
	t.Cleanup(func() {
		procRegDeleteKeyW := advapi32DLL.NewProc("RegDeleteKeyW")
		if p, err := syscall.UTF16PtrFromString(subKey); err == nil {
			_, _, _ = procRegDeleteKeyW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(p)))
		}
	})

	if err := SetRegistryString("HKCU", subKey, "Flags", "506"); err != nil {
		t.Fatalf("SetRegistryString named value failed: %v", err)
	}
	if err := SetRegistryString("HKCU", subKey, "", ""); err != nil {
		t.Fatalf("SetRegistryString empty default value failed: %v", err)
	}
	if err := SetRegistryString("INVALID", subKey, "Flags", "506"); err == nil {
		t.Fatal("expected error for unsupported registry root")
	}

	subPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		t.Fatal(err)
	}
	var hKey syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, subPtr, 0, syscall.KEY_READ|regKeyWow6464Key, &hKey); err != nil {
		t.Fatalf("RegOpenKeyEx failed: %v", err)
	}
	defer syscall.RegCloseKey(hKey)

	readSZ := func(name string) string {
		t.Helper()
		valPtr, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			t.Fatal(err)
		}
		var typ uint32
		buf := make([]uint16, 64)
		bufBytes := uint32(len(buf) * 2)
		if err := syscall.RegQueryValueEx(hKey, valPtr, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &bufBytes); err != nil {
			t.Fatalf("RegQueryValueEx(%q) failed: %v", name, err)
		}
		if typ != syscall.REG_SZ {
			t.Fatalf("value %q type = %d, want REG_SZ", name, typ)
		}
		return syscall.UTF16ToString(buf[:bufBytes/2])
	}

	if got := readSZ("Flags"); got != "506" {
		t.Fatalf("Flags = %q, want %q", got, "506")
	}
	if got := readSZ(""); got != "" {
		t.Fatalf("(Default) = %q, want empty string", got)
	}
}
