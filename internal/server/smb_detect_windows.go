//go:build windows

package server

import (
	"syscall"
	"unsafe"

	"lan-deploy/internal/hostops"
)

var (
	advapi32DLL       = syscall.NewLazyDLL("advapi32.dll")
	procRegEnumValueW = advapi32DLL.NewProc("RegEnumValueW")
)

const (
	winErrMoreData    syscall.Errno = 234
	winErrNoMoreItems syscall.Errno = 259
)

func listLocalSMBShares() []LocalSMBShare {
	shares, _ := listLocalSMBSharesWithErr()
	return shares
}

func listLocalSMBSharesWithErr() ([]LocalSMBShare, error) {
	// 1. Primary: read HKLM\SYSTEM\CurrentControlSet\Services\LanmanServer\Shares directly via Win32 API.
	// Runs in <1ms, preserves full UTF-16 Unicode paths, works without Administrator privileges,
	// and avoids cold-start timeouts right after boot or restart.
	regShares, regErr := readWindowsLanmanSharesRegistry()
	if regErr == nil && len(regShares) > 0 {
		return dedupeLocalSMBShares(regShares), nil
	}

	// 2. Fallback: native Win32 netapi32.dll!NetShareEnum (level 2).
	// Runs in <1ms, works on Windows 7/8/10/11 (unlike PowerShell Get-SmbShare which requires Win8+),
	// and eliminates PowerShell subprocesses from lan-deploy.exe.
	apiShares, apiErr := hostops.EnumWindowsDiskShares()
	if apiErr == nil {
		out := make([]LocalSMBShare, 0, len(apiShares))
		for _, sh := range apiShares {
			out = append(out, LocalSMBShare{Name: sh.Name, Path: sh.Path})
		}
		return dedupeLocalSMBShares(out), nil
	}

	if regErr == nil {
		// Registry opened cleanly and genuinely has zero disk shares.
		return nil, nil
	}
	return nil, apiErr
}

func readWindowsLanmanSharesRegistry() ([]LocalSMBShare, error) {
	subkey, err := syscall.UTF16PtrFromString(`SYSTEM\CurrentControlSet\Services\LanmanServer\Shares`)
	if err != nil {
		return nil, err
	}
	var handle syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, subkey, 0, syscall.KEY_READ, &handle); err != nil {
		return nil, err
	}
	defer func() { _ = syscall.RegCloseKey(handle) }()

	var shares []LocalSMBShare
	nameBuf := make([]uint16, 256)
	dataBuf := make([]byte, 1024)

	for idx := uint32(0); ; idx++ {
		for {
			nameLen := uint32(len(nameBuf))
			dataLen := uint32(len(dataBuf))
			var valType uint32

			r0, _, _ := procRegEnumValueW.Call(
				uintptr(handle),
				uintptr(idx),
				uintptr(unsafe.Pointer(&nameBuf[0])),
				uintptr(unsafe.Pointer(&nameLen)),
				0,
				uintptr(unsafe.Pointer(&valType)),
				uintptr(unsafe.Pointer(&dataBuf[0])),
				uintptr(unsafe.Pointer(&dataLen)),
			)
			errno := syscall.Errno(r0)
			if errno == winErrNoMoreItems {
				return shares, nil
			}
			if errno == winErrMoreData {
				if int(nameLen)+1 > len(nameBuf) {
					nameBuf = make([]uint16, int(nameLen)+1)
				} else if nameLen >= uint32(len(nameBuf))-1 {
					nameBuf = make([]uint16, len(nameBuf)*2)
				}
				if int(dataLen) > len(dataBuf) {
					dataBuf = make([]byte, int(dataLen))
				} else {
					dataBuf = make([]byte, len(dataBuf)*2)
				}
				continue
			}
			if errno != 0 {
				return shares, errno
			}

			if valType == syscall.REG_MULTI_SZ && dataLen > 0 {
				valName := syscall.UTF16ToString(nameBuf[:nameLen])
				entries := DecodeUTF16MultiSZ(dataBuf[:dataLen])
				if sh, ok := ParseWindowsLanmanShareMultiSZ(valName, entries); ok {
					shares = append(shares, sh)
				}
			}
			break
		}
	}
}
