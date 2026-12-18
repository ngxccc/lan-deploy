//go:build windows

package hostops

import (
	"encoding/binary"
	"fmt"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestSetRegistryDWORDRoundTripHKCU(t *testing.T) {
	subKey := fmt.Sprintf(`Software\LanDeployUnitTest-%d`, time.Now().UnixNano())
	const valueName = "TestDWORD"
	const wantVal uint32 = 0x12345678

	t.Cleanup(func() {
		procRegDeleteKeyW := advapi32DLL.NewProc("RegDeleteKeyW")
		if p, err := syscall.UTF16PtrFromString(subKey); err == nil {
			_, _, _ = procRegDeleteKeyW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(p)))
		}
	})

	if err := SetRegistryDWORD("HKCU", subKey, valueName, wantVal); err != nil {
		t.Fatalf("SetRegistryDWORD failed: %v", err)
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

	valPtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		t.Fatal(err)
	}
	var typ uint32
	var buf [4]byte
	bufLen := uint32(len(buf))
	if err := syscall.RegQueryValueEx(hKey, valPtr, nil, &typ, &buf[0], &bufLen); err != nil {
		t.Fatalf("RegQueryValueEx failed: %v", err)
	}
	if typ != syscall.REG_DWORD || bufLen != 4 {
		t.Fatalf("unexpected type=%d len=%d", typ, bufLen)
	}
	got := binary.LittleEndian.Uint32(buf[:])
	if got != wantVal {
		t.Fatalf("got 0x%x, want 0x%x", got, wantVal)
	}
}
