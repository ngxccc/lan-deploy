//go:build windows

package hostops

import (
	"encoding/binary"
	"errors"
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

	regKeySetValue   = 0x0002
	regKeyCreateSub  = 0x0004
	regKeyWow6464Key = 0x0100
	regOptionNonVol  = 0
	regTypeSZ        = 1
	regTypeDWORD     = 4
)

func resolveRegistryRoot(rootKey string) (syscall.Handle, uintptr, error) {
	switch strings.ToUpper(strings.TrimSpace(rootKey)) {
	case "HKLM", "HKEY_LOCAL_MACHINE":
		return syscall.HKEY_LOCAL_MACHINE, hkeyLocalMachine, nil
	case "HKCU", "HKEY_CURRENT_USER":
		return syscall.HKEY_CURRENT_USER, hkeyCurrentUser, nil
	default:
		return 0, 0, fmt.Errorf("unsupported registry root key %q", rootKey)
	}
}

// GetRegistryDWORD reads a REG_DWORD value from rootKey\subKey in the 64-bit Windows registry view
// via native Win32 advapi32.dll. Returns (0, false, nil) when the key or value does not exist.
func GetRegistryDWORD(rootKey, subKey, valueName string) (uint32, bool, error) {
	hRoot, _, err := resolveRegistryRoot(rootKey)
	if err != nil {
		return 0, false, err
	}
	subKey = strings.TrimSpace(subKey)
	if subKey == "" {
		return 0, false, fmt.Errorf("registry subkey is required")
	}

	subPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return 0, false, fmt.Errorf("encode registry subkey %q: %w", subKey, err)
	}
	var hKey syscall.Handle
	if err := syscall.RegOpenKeyEx(hRoot, subPtr, 0, syscall.KEY_READ|regKeyWow6464Key, &hKey); err != nil {
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, syscall.ERROR_PATH_NOT_FOUND) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("RegOpenKeyEx(%s\\%s): %w", rootKey, subKey, err)
	}
	defer func() { _ = syscall.RegCloseKey(hKey) }()

	valPtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return 0, false, fmt.Errorf("encode registry value name %q: %w", valueName, err)
	}
	var typ uint32
	var buf [4]byte
	bufLen := uint32(len(buf))
	if err := syscall.RegQueryValueEx(hKey, valPtr, nil, &typ, &buf[0], &bufLen); err != nil {
		if errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("RegQueryValueEx(%s\\%s\\%s): %w", rootKey, subKey, valueName, err)
	}
	if typ != syscall.REG_DWORD || bufLen != 4 {
		return 0, true, fmt.Errorf("registry value %s\\%s\\%s has type=%d len=%d (want REG_DWORD)", rootKey, subKey, valueName, typ, bufLen)
	}
	return binary.LittleEndian.Uint32(buf[:]), true, nil
}

// SetRegistryDWORD creates or opens rootKey\subKey in the 64-bit Windows registry view
// and writes a REG_DWORD value natively via advapi32.dll with zero subprocesses.
func SetRegistryDWORD(rootKey, subKey, valueName string, value uint32) error {
	_, hRootPtr, err := resolveRegistryRoot(rootKey)
	if err != nil {
		return err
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
		hRootPtr,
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
	defer func() { _ = syscall.RegCloseKey(hKey) }()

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

// SetRegistryString creates or opens rootKey\subKey in the 64-bit Windows registry view
// and writes a REG_SZ string value natively via advapi32.dll (empty valueName sets the key's default value).
func SetRegistryString(rootKey, subKey, valueName, value string) error {
	_, hRootPtr, err := resolveRegistryRoot(rootKey)
	if err != nil {
		return err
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
	dataUTF16, err := syscall.UTF16FromString(value)
	if err != nil {
		return fmt.Errorf("encode registry string value %q: %w", value, err)
	}

	var hKey syscall.Handle
	r0, _, _ := procRegCreateKeyExW.Call(
		hRootPtr,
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
	defer func() { _ = syscall.RegCloseKey(hKey) }()

	r0, _, _ = procRegSetValueExW.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valPtr)),
		0,
		regTypeSZ,
		uintptr(unsafe.Pointer(&dataUTF16[0])),
		uintptr(len(dataUTF16)*2),
	)
	if r0 != 0 {
		return fmt.Errorf("RegSetValueExW(%s\\%s\\%s): %w", rootKey, subKey, valueName, syscall.Errno(r0))
	}
	return nil
}
