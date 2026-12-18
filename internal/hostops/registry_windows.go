//go:build windows

package hostops

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

var (
	procRegCreateKeyExW = advapi32DLL.NewProc("RegCreateKeyExW")
	procRegSetValueExW  = advapi32DLL.NewProc("RegSetValueExW")
)

const (
	hkeyCurrentUser  uintptr = 0x80000001
	hkeyLocalMachine uintptr = 0x80000002

	regKeySetValue    = 0x0002
	regKeyCreateSub   = 0x0004
	regKeyWow6464Key  = 0x0100
	regOptionNonVol   = 0
	regTypeDWORD      = 4
)

// SetRegistryDWORD creates or opens rootKey\subKey in the 64-bit Windows registry view
// and writes a REG_DWORD value natively via advapi32.dll with zero subprocesses.
func SetRegistryDWORD(rootKey, subKey, valueName string, value uint32) error {
	var hRoot uintptr
	switch strings.ToUpper(strings.TrimSpace(rootKey)) {
	case "HKLM", "HKEY_LOCAL_MACHINE":
		hRoot = hkeyLocalMachine
	case "HKCU", "HKEY_CURRENT_USER":
		hRoot = hkeyCurrentUser
	default:
		return fmt.Errorf("unsupported registry root key %q", rootKey)
	}
	subKey = strings.TrimSpace(subKey)
	if subKey == "" {
		return fmt.Errorf("registry subkey is required")
	}

	subPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return fmt.Errorf("encode registry subkey %q: %w", subKey, err)
	}
	valPtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return fmt.Errorf("encode registry value name %q: %w", valueName, err)
	}

	var hKey syscall.Handle
	r0, _, _ := procRegCreateKeyExW.Call(
		hRoot,
		uintptr(unsafe.Pointer(subPtr)),
		0,
		0,
		regOptionNonVol,
		regKeySetValue|regKeyCreateSub|regKeyWow6464Key,
		0,
		uintptr(unsafe.Pointer(&hKey)),
		0,
	)
	if r0 != 0 {
		return fmt.Errorf("RegCreateKeyExW(%s\\%s): %w", rootKey, subKey, syscall.Errno(r0))
	}
	defer syscall.RegCloseKey(hKey)

	v := value
	r0, _, _ = procRegSetValueExW.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valPtr)),
		0,
		regTypeDWORD,
		uintptr(unsafe.Pointer(&v)),
		4,
	)
	if r0 != 0 {
		return fmt.Errorf("RegSetValueExW(%s\\%s\\%s): %w", rootKey, subKey, valueName, syscall.Errno(r0))
	}
	return nil
}
