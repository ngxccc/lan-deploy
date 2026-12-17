//go:build windows

package server

import (
	"context"
	"os/exec"
	"syscall"
	"time"
	"unsafe"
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
	// This runs in <1ms, preserves full UTF-16 Unicode paths, works without Administrator privileges,
	// and avoids PowerShell/WMI cold-start timeouts right after boot or restart.
	regShares, regErr := readWindowsLanmanSharesRegistry()
	if regErr == nil && len(regShares) > 0 {
		return dedupeLocalSMBShares(regShares), nil
	}

	// 2. Fallback: query PowerShell Get-SmbShare with UTF-8 output and an 8-second cold-start budget.
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, psErr := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command",
		"[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; Get-SmbShare | Where-Object { $_.Path -ne '' } | Select-Object Name,Path | ConvertTo-Json -Compress").Output()
	if psErr == nil {
		return dedupeLocalSMBShares(ParseWindowsSMBSharesJSON(out)), nil
	}

	if regErr == nil {
		// Registry opened cleanly and genuinely has zero disk shares.
		return nil, nil
	}
	return nil, psErr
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
	defer syscall.RegCloseKey(handle)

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
