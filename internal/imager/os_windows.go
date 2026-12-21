//go:build windows

package imager

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var (
	imagerKernel32              = syscall.NewLazyDLL("kernel32.dll")
	procGetLogicalDriveStringsW = imagerKernel32.NewProc("GetLogicalDriveStringsW")
	procGetDriveTypeW           = imagerKernel32.NewProc("GetDriveTypeW")
	procGetVolumeInformationW   = imagerKernel32.NewProc("GetVolumeInformationW")
	procGetDiskFreeSpaceExW     = imagerKernel32.NewProc("GetDiskFreeSpaceExW")
	imagerAdvapi32              = syscall.NewLazyDLL("advapi32.dll")
	procImagerRegOpenKeyExW     = imagerAdvapi32.NewProc("RegOpenKeyExW")
	procImagerRegQueryValueExW  = imagerAdvapi32.NewProc("RegQueryValueExW")
	procImagerRegCloseKey       = imagerAdvapi32.NewProc("RegCloseKey")
)

const (
	driveFixed       = 3
	hkeyLocalMachine = uintptr(0x80000002)
	hkeyCurrentUser  = uintptr(0x80000001)
	keyQueryValue    = 0x0001
	keyWow6464Key    = 0x0100
	regSZ            = 1
	regExpandSZ      = 2
	regDWORD         = 4
)

type windowsHostDeps struct{}

func newHostPrepDeps() (PrepDeps, error) {
	return &windowsHostDeps{}, nil
}

func newHostCaptureDeps() (CaptureDeps, error) {
	return &windowsHostDeps{}, nil
}

func (w *windowsHostDeps) FileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (w *windowsHostDeps) RemoveAll(path string) error {
	return os.RemoveAll(path)
}

func (w *windowsHostDeps) ReadDir(path string) ([]os.DirEntry, error) {
	return os.ReadDir(path)
}

func (w *windowsHostDeps) WriteFile(path string, data []byte, perm os.FileMode) error {
	return os.WriteFile(path, data, perm)
}

func (w *windowsHostDeps) RemoveFile(path string) error {
	return os.Remove(path)
}

func (w *windowsHostDeps) TempDir() string {
	return os.TempDir()
}

func (w *windowsHostDeps) RunCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (w *windowsHostDeps) RunCommandStreaming(ctx context.Context, stdout, stderr io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

func resolveHKey(root string) (uintptr, bool) {
	switch strings.ToUpper(strings.TrimSpace(root)) {
	case "HKLM", "HKEY_LOCAL_MACHINE":
		return hkeyLocalMachine, true
	case "HKCU", "HKEY_CURRENT_USER":
		return hkeyCurrentUser, true
	default:
		return 0, false
	}
}

func (w *windowsHostDeps) RegKeyExists(root, subKey string) bool {
	hRoot, ok := resolveHKey(root)
	if !ok {
		return false
	}
	subPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return false
	}
	var handle uintptr
	r1, _, _ := procImagerRegOpenKeyExW.Call(
		hRoot,
		uintptr(unsafe.Pointer(subPtr)),
		0,
		keyQueryValue|keyWow6464Key,
		uintptr(unsafe.Pointer(&handle)),
	)
	if r1 != 0 {
		return false
	}
	_, _, _ = procImagerRegCloseKey.Call(handle)
	return true
}

func (w *windowsHostDeps) ReadRegDWORD(root, subKey, name string) (uint32, bool) {
	hRoot, ok := resolveHKey(root)
	if !ok {
		return 0, false
	}
	subPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return 0, false
	}
	var handle uintptr
	r1, _, _ := procImagerRegOpenKeyExW.Call(
		hRoot,
		uintptr(unsafe.Pointer(subPtr)),
		0,
		keyQueryValue|keyWow6464Key,
		uintptr(unsafe.Pointer(&handle)),
	)
	if r1 != 0 {
		return 0, false
	}
	defer func() { _, _, _ = procImagerRegCloseKey.Call(handle) }()

	valPtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, false
	}
	var typ uint32
	var buf [4]byte
	bufLen := uint32(len(buf))
	r1, _, _ = procImagerRegQueryValueExW.Call(
		handle,
		uintptr(unsafe.Pointer(valPtr)),
		0,
		uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r1 != 0 || typ != regDWORD || bufLen != 4 {
		return 0, false
	}
	return binary.LittleEndian.Uint32(buf[:]), true
}

func (w *windowsHostDeps) ReadRegString(root, subKey, name string) (string, bool) {
	hRoot, ok := resolveHKey(root)
	if !ok {
		return "", false
	}
	subPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return "", false
	}
	var handle uintptr
	r1, _, _ := procImagerRegOpenKeyExW.Call(
		hRoot,
		uintptr(unsafe.Pointer(subPtr)),
		0,
		keyQueryValue|keyWow6464Key,
		uintptr(unsafe.Pointer(&handle)),
	)
	if r1 != 0 {
		return "", false
	}
	defer func() { _, _, _ = procImagerRegCloseKey.Call(handle) }()

	valPtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return "", false
	}
	var typ uint32
	var bufLen uint32
	r1, _, _ = procImagerRegQueryValueExW.Call(
		handle,
		uintptr(unsafe.Pointer(valPtr)),
		0,
		uintptr(unsafe.Pointer(&typ)),
		0,
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r1 != 0 || bufLen == 0 || (typ != regSZ && typ != regExpandSZ) {
		return "", false
	}
	buf := make([]uint16, (bufLen+1)/2)
	r1, _, _ = procImagerRegQueryValueExW.Call(
		handle,
		uintptr(unsafe.Pointer(valPtr)),
		0,
		uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r1 != 0 {
		return "", false
	}
	return syscall.UTF16ToString(buf), true
}

// DiscoverVolumes enumerates fixed NTFS drives on Windows / WinPE using Win32 APIs only.
func (w *windowsHostDeps) DiscoverVolumes(ctx context.Context) ([]WindowsVolumeCandidate, error) {
	buf := make([]uint16, 256)
	n, _, _ := procGetLogicalDriveStringsW.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	if n == 0 {
		return nil, nil
	}

	winpeSysDrive := ""
	if w.RegKeyExists("HKLM", `SYSTEM\CurrentControlSet\Control\MiniNT`) {
		winpeSysDrive = extractDrivePrefix(defaultSystemRoot())
	}

	var result []WindowsVolumeCandidate
	start := 0
	for i := 0; i < int(n); i++ {
		if buf[i] != 0 {
			continue
		}
		if i > start {
			root := syscall.UTF16ToString(buf[start:i])
			if cand, ok := w.inspectDriveRoot(ctx, root, winpeSysDrive); ok {
				result = append(result, cand)
			}
		}
		start = i + 1
	}
	return result, nil
}

func (w *windowsHostDeps) inspectDriveRoot(ctx context.Context, root, winpeSysDrive string) (WindowsVolumeCandidate, bool) {
	rootPtr, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return WindowsVolumeCandidate{}, false
	}
	driveType, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(rootPtr)))
	if driveType != driveFixed {
		return WindowsVolumeCandidate{}, false
	}

	var volNameBuf [256]uint16
	var fsNameBuf [64]uint16
	r1, _, _ := procGetVolumeInformationW.Call(
		uintptr(unsafe.Pointer(rootPtr)),
		uintptr(unsafe.Pointer(&volNameBuf[0])),
		uintptr(len(volNameBuf)),
		0, 0, 0,
		uintptr(unsafe.Pointer(&fsNameBuf[0])),
		uintptr(len(fsNameBuf)),
	)

	fsName := ""
	volLabel := ""
	if r1 != 0 {
		volLabel = syscall.UTF16ToString(volNameBuf[:])
		fsName = syscall.UTF16ToString(fsNameBuf[:])
	}

	var freeBytes, totalBytes, totalFree uint64
	_, _, _ = procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(rootPtr)),
		uintptr(unsafe.Pointer(&freeBytes)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)

	driveLetter := extractDrivePrefix(root)
	cand := WindowsVolumeCandidate{
		DriveLetter: driveLetter,
		RootPath:    normalizeDriveRoot(root),
		Label:       volLabel,
		FileSystem:  fsName,
		TotalBytes:  totalBytes,
		FreeBytes:   freeBytes,
		IsWinPE:     winpeSysDrive != "" && strings.EqualFold(driveLetter, winpeSysDrive),
	}

	// If volume info failed (e.g. BitLocker-locked volume returns ERROR_FVE_LOCKED_VOLUME),
	// check manage-bde status to see if BitLocker is locking this drive.
	if fsName == "" {
		if out, err := w.RunCommand(ctx, "manage-bde.exe", "-status", driveLetter); err == nil {
			lower := strings.ToLower(out)
			if strings.Contains(lower, "locked") || isBitLockerActiveOutput(out) {
				cand.BitLockerLocked = true
				return cand, true
			}
		}
		return WindowsVolumeCandidate{}, false
	}

	if !strings.EqualFold(fsName, "NTFS") {
		return WindowsVolumeCandidate{}, false
	}

	kernelPath := filepath.Join(cand.RootPath, "Windows", "System32", "ntoskrnl.exe")
	cand.HasKernel = w.FileExists(kernelPath)

	if cand.HasKernel && !cand.IsWinPE {
		hiberPath := filepath.Join(cand.RootPath, "hiberfil.sys")
		if w.FileExists(hiberPath) {
			cand.HibernatedDirty = true
		}
	}

	return cand, true
}
