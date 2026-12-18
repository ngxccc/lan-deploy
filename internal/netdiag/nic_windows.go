//go:build windows

package netdiag

import (
	"net"
	"syscall"
	"unsafe"

	"lan-deploy/internal/protocol"
)

const (
	ifTypeIEEE80211               uint32 = 71
	ndisPhysicalMediumNative80211 uint32 = 9
	ifOperStatusUp                uint32 = 1
)

// mibIfRow2 matches Windows netioapi.h MIB_IF_ROW2 (1352 bytes).
type mibIfRow2 struct {
	InterfaceLuid               uint64
	InterfaceIndex              uint32
	InterfaceGuid               [16]byte
	Alias                       [257]uint16
	Description                 [257]uint16
	PhysicalAddressLength       uint32
	PhysicalAddress             [32]byte
	PermanentPhysicalAddress    [32]byte
	Mtu                         uint32
	Type                        uint32
	TunnelType                  uint32
	MediaType                   uint32
	PhysicalMediumType          uint32
	AccessType                  uint32
	DirectionType               uint32
	InterfaceAndOperStatusFlags uint8
	_                           [3]byte
	OperStatus                  uint32
	AdminStatus                 uint32
	MediaConnectState           uint32
	NetworkGuid                 [16]byte
	ConnectionType              uint32
	_                           [4]byte
	TransmitLinkSpeed           uint64
	ReceiveLinkSpeed            uint64
	InOctets                    uint64
	InUcastPkts                 uint64
	InNUcastPkts                uint64
	InDiscards                  uint64
	InErrors                    uint64
	InUnknownProtos             uint64
	InUcastOctets               uint64
	InMulticastOctets           uint64
	InBroadcastOctets           uint64
	OutOctets                   uint64
	OutUcastPkts                uint64
	OutNUcastPkts               uint64
	OutDiscards                 uint64
	OutErrors                   uint64
	OutUcastOctets              uint64
	OutMulticastOctets          uint64
	OutBroadcastOctets          uint64
	OutQLen                     uint64
}

var (
	modIPHlpAPI    = syscall.NewLazyDLL("iphlpapi.dll")
	procGetIfEntry = modIPHlpAPI.NewProc("GetIfEntry2")
)

func probeOSNIC(iface *net.Interface, info *protocol.ServerNetworkInfo) {
	if iface == nil || info == nil || iface.Index <= 0 {
		return
	}
	if err := procGetIfEntry.Find(); err != nil {
		return
	}

	var row mibIfRow2
	row.InterfaceIndex = uint32(iface.Index)
	ret, _, _ := procGetIfEntry.Call(uintptr(unsafe.Pointer(&row)))
	if ret != 0 {
		return
	}

	if row.Mtu > 0 {
		info.MTU = int(row.Mtu)
	}
	info.LinkUp = row.OperStatus == ifOperStatusUp
	info.IsWireless = row.Type == ifTypeIEEE80211 || row.PhysicalMediumType == ndisPhysicalMediumNative80211

	// TransmitLinkSpeed is bits/sec; ^uint64(0) means unknown.
	speedBps := row.TransmitLinkSpeed
	if speedBps == 0 || speedBps == ^uint64(0) {
		speedBps = row.ReceiveLinkSpeed
	}
	if speedBps > 0 && speedBps != ^uint64(0) {
		mbps := int(speedBps / 1000000)
		if mbps > 0 {
			info.SpeedMbps = mbps
		}
	}

	info.RXErrors = row.InErrors
	info.TXErrors = row.OutErrors
	info.RXDropped = row.InDiscards
	info.TXDropped = row.OutDiscards
	if info.Driver == "" {
		info.Driver = utf16ToString(row.Description[:])
	}
}

func utf16ToString(s []uint16) string {
	for i, v := range s {
		if v == 0 {
			return syscall.UTF16ToString(s[:i])
		}
	}
	return syscall.UTF16ToString(s)
}
