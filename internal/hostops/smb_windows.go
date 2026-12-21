//go:build windows

package hostops

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

var (
	advapi32DLL                  = syscall.NewLazyDLL("advapi32.dll")
	procAllocateAndInitializeSid = advapi32DLL.NewProc("AllocateAndInitializeSid")
	procCheckTokenMembership     = advapi32DLL.NewProc("CheckTokenMembership")
	procFreeSid                  = advapi32DLL.NewProc("FreeSid")

	netapi32DLL          = syscall.NewLazyDLL("netapi32.dll")
	procNetShareEnum     = netapi32DLL.NewProc("NetShareEnum")
	procNetApiBufferFree = netapi32DLL.NewProc("NetApiBufferFree")
	procNetUserAdd       = netapi32DLL.NewProc("NetUserAdd")
	procNetUserSetInfo   = netapi32DLL.NewProc("NetUserSetInfo")
)

const (
	securityBuiltinDomainRID = 0x00000020
	domainAliasRIDAdmins     = 0x00000220

	netShareMaxPreferredLength = 0xFFFFFFFF
	netShareTypeMask           = 0x0FFFFFFF
	netShareTypeDiskTree       = 0x00000000
	netShareTypeSpecial        = 0x80000000

	nerrSuccess        = 0
	nerrUserExists     = 2224
	userPrivUser       = 1
	ufScript           = 0x0001
	ufPasswdCantChange = 0x0040
	ufNormalAccount    = 0x0200
	ufDontExpirePasswd = 0x10000
)

type sidIdentifierAuthority struct {
	Value [6]byte
}

var securityNTAuthority = sidIdentifierAuthority{Value: [6]byte{0, 0, 0, 0, 0, 5}}

// LocalSMBShare represents a local Windows SMB disk share discovered via Win32 NetShareEnum.
type LocalSMBShare struct {
	Name string
	Path string
}

type shareInfo2 struct {
	Netname     *uint16
	Type        uint32
	Remark      *uint16
	Permissions uint32
	MaxUses     uint32
	CurrentUses uint32
	Path        *uint16
	Passwd      *uint16
}

type userInfo1 struct {
	Name       *uint16
	Password   *uint16
	PasswordAg uint32
	Priv       uint32
	HomeDir    *uint16
	Comment    *uint16
	Flags      uint32
	ScriptPath *uint16
}

type userInfo1003 struct {
	Password *uint16
}

// IsAdministrator checks membership in BUILTIN\Administrators via native Win32 advapi32.dll
// (<1ms, works on Windows 7 SP1 through Windows 11, supports both elevated RunOnce and SYSTEM).
func IsAdministrator() (bool, error) {
	var adminSID uintptr
	r1, _, err := procAllocateAndInitializeSid.Call(
		uintptr(unsafe.Pointer(&securityNTAuthority)),
		2,
		securityBuiltinDomainRID,
		domainAliasRIDAdmins,
		0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&adminSID)),
	)
	if r1 == 0 {
		return false, fmt.Errorf("AllocateAndInitializeSid: %w", err)
	}
	defer func() { _, _, _ = procFreeSid.Call(adminSID) }()

	var isMember int32
	r1, _, err = procCheckTokenMembership.Call(
		0,
		adminSID,
		uintptr(unsafe.Pointer(&isMember)),
	)
	if r1 == 0 {
		return false, fmt.Errorf("CheckTokenMembership: %w", err)
	}
	return isMember != 0, nil
}

// EnumWindowsDiskShares enumerates non-special local disk SMB shares via netapi32.dll!NetShareEnum
// (level 2). Works natively on Windows 7/8/10/11 in <1ms with full UTF-16 Unicode paths and zero
// PowerShell subprocesses (replacing PowerShell Get-SmbShare fallback).
func EnumWindowsDiskShares() ([]LocalSMBShare, error) {
	var buf *shareInfo2
	var entriesRead uint32
	var totalEntries uint32

	r0, _, _ := procNetShareEnum.Call(
		0,
		2,
		uintptr(unsafe.Pointer(&buf)),
		netShareMaxPreferredLength,
		uintptr(unsafe.Pointer(&entriesRead)),
		uintptr(unsafe.Pointer(&totalEntries)),
		0,
	)
	if buf != nil {
		defer func() { _, _, _ = procNetApiBufferFree.Call(uintptr(unsafe.Pointer(buf))) }()
	}
	if r0 != 0 {
		return nil, fmt.Errorf("NetShareEnum(level 2): %w", syscall.Errno(r0))
	}
	if entriesRead == 0 || buf == nil {
		return nil, nil
	}

	rawEntries := unsafe.Slice(buf, int(entriesRead))
	shares := make([]LocalSMBShare, 0, len(rawEntries))
	for _, entry := range rawEntries {
		if entry.Type&netShareTypeMask != netShareTypeDiskTree {
			continue
		}
		if entry.Type&netShareTypeSpecial != 0 {
			continue
		}
		name := strings.TrimSpace(utf16PtrToString(entry.Netname))
		path := strings.TrimSpace(utf16PtrToString(entry.Path))
		if name == "" || path == "" || strings.HasSuffix(name, "$") {
			continue
		}
		shares = append(shares, LocalSMBShare{Name: name, Path: path})
	}
	return shares, nil
}

// EnsureLocalSMBUser creates or rotates a local Windows account via netapi32.dll!NetUserAdd and
// NetUserSetInfo so plaintext passwords never appear in `net user` process command lines.
func EnsureLocalSMBUser(username, password, comment string) (created bool, err error) {
	uPtr, err := syscall.UTF16PtrFromString(username)
	if err != nil {
		return false, err
	}
	pPtr, err := syscall.UTF16PtrFromString(password)
	if err != nil {
		return false, err
	}
	cPtr, err := syscall.UTF16PtrFromString(comment)
	if err != nil {
		return false, err
	}

	info := userInfo1{
		Name:     uPtr,
		Password: pPtr,
		Priv:     userPrivUser,
		Comment:  cPtr,
		Flags:    ufScript | ufNormalAccount | ufDontExpirePasswd | ufPasswdCantChange,
	}
	var parmErr uint32
	r0, _, _ := procNetUserAdd.Call(
		0,
		1,
		uintptr(unsafe.Pointer(&info)),
		uintptr(unsafe.Pointer(&parmErr)),
	)
	if r0 == nerrSuccess {
		return true, nil
	}
	if r0 != nerrUserExists {
		return false, fmt.Errorf("NetUserAdd(%s): %w (parmErr=%d)", username, syscall.Errno(r0), parmErr)
	}

	pwInfo := userInfo1003{Password: pPtr}
	r0, _, _ = procNetUserSetInfo.Call(
		0,
		uintptr(unsafe.Pointer(uPtr)),
		1003,
		uintptr(unsafe.Pointer(&pwInfo)),
		uintptr(unsafe.Pointer(&parmErr)),
	)
	if r0 != nerrSuccess {
		return false, fmt.Errorf("NetUserSetInfo(%s): %w (parmErr=%d)", username, syscall.Errno(r0), parmErr)
	}
	return false, nil
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	const maxChars = 32768
	s := unsafe.Slice(p, maxChars)
	for i, v := range s {
		if v == 0 {
			return syscall.UTF16ToString(s[:i])
		}
	}
	return syscall.UTF16ToString(s)
}
