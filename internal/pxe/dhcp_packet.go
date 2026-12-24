package pxe

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
)

const (
	bootpHeaderLen   = 236
	dhcpMinPacketLen = 240 // 236-byte BOOTP header + 4-byte magic cookie
	dhcpMinReplyLen  = 300 // Standard RFC 2131 minimum packet size
	defaultDHCPPort  = 67
	defaultProxyPort = 4011
	defaultTFTPPort  = 69
	defaultHTTPPort  = 8080
	dhcpClientPort   = 68
	bootpOpRequest   = 1
	bootpOpReply     = 2
	bootpHTypeEth    = 1
	bootpHLenEth     = 6
	bootpFlagBcast   = 0x8000
)

// DHCP message types (Option 53).
const (
	dhcpDiscover byte = 1
	dhcpOffer    byte = 2
	dhcpRequest  byte = 3
	dhcpDecline  byte = 4
	dhcpAck      byte = 5
	dhcpNak      byte = 6
	dhcpRelease  byte = 7
	dhcpInform   byte = 8
)

// DHCP option codes (RFC 2132 / RFC 4578 / PXE 2.1).
const (
	optPad            byte = 0
	optSubnetMask     byte = 1
	optRouter         byte = 3
	optDNS            byte = 6
	optVendorSpecific byte = 43
	optRequestedIP    byte = 50
	optLeaseTime      byte = 51
	optMessageType    byte = 53
	optServerID       byte = 54
	optVendorClass    byte = 60
	optTFTPServerName byte = 66
	optBootfileName   byte = 67
	optUserClass      byte = 77
	optClientArch     byte = 93
	optClientGUID     byte = 97
	optIPXEEncap      byte = 175
	optEnd            byte = 255
)

var dhcpMagicCookie = [4]byte{99, 130, 83, 99}

// dhcpOption represents an ordered DHCP TLV option for wire serialization.
type dhcpOption struct {
	Code  byte
	Value []byte
}

// dhcpPacket represents a parsed RFC 2131 BOOTP/DHCP packet.
type dhcpPacket struct {
	Op        byte
	HType     byte
	HLen      byte
	Hops      byte
	XID       uint32
	Secs      uint16
	Flags     uint16
	CIAddr    net.IP
	YIAddr    net.IP
	SIAddr    net.IP
	GIAddr    net.IP
	CHAddr    net.HardwareAddr
	CHAddrRaw [16]byte
	SName     string
	File      string
	Options   map[byte][]byte
}

func parseDHCPPacket(data []byte) (*dhcpPacket, error) {
	if len(data) < dhcpMinPacketLen {
		return nil, fmt.Errorf("dhcp packet too short: %d bytes", len(data))
	}
	if data[236] != dhcpMagicCookie[0] ||
		data[237] != dhcpMagicCookie[1] ||
		data[238] != dhcpMagicCookie[2] ||
		data[239] != dhcpMagicCookie[3] {
		return nil, errors.New("invalid dhcp magic cookie")
	}

	p := &dhcpPacket{
		Op:      data[0],
		HType:   data[1],
		HLen:    data[2],
		Hops:    data[3],
		XID:     binary.BigEndian.Uint32(data[4:8]),
		Secs:    binary.BigEndian.Uint16(data[8:10]),
		Flags:   binary.BigEndian.Uint16(data[10:12]),
		CIAddr:  net.IPv4(data[12], data[13], data[14], data[15]).To4(),
		YIAddr:  net.IPv4(data[16], data[17], data[18], data[19]).To4(),
		SIAddr:  net.IPv4(data[20], data[21], data[22], data[23]).To4(),
		GIAddr:  net.IPv4(data[24], data[25], data[26], data[27]).To4(),
		SName:   trimNullString(data[44:108]),
		File:    trimNullString(data[108:236]),
		Options: make(map[byte][]byte),
	}

	copy(p.CHAddrRaw[:], data[28:44])
	hlen := int(p.HLen)
	if hlen > 16 {
		hlen = 16
	}
	if hlen > 0 {
		mac := make([]byte, hlen)
		copy(mac, p.CHAddrRaw[:hlen])
		p.CHAddr = net.HardwareAddr(mac)
	}

	// Parse RFC 2132 TLV options.
	offset := dhcpMinPacketLen
	for offset < len(data) {
		code := data[offset]
		offset++
		if code == optPad {
			continue
		}
		if code == optEnd {
			break
		}
		if offset >= len(data) {
			return nil, fmt.Errorf("truncated dhcp option %d length", code)
		}
		optLen := int(data[offset])
		offset++
		if offset+optLen > len(data) {
			return nil, fmt.Errorf("truncated dhcp option %d payload (need %d, have %d)", code, optLen, len(data)-offset)
		}
		val := make([]byte, optLen)
		copy(val, data[offset:offset+optLen])
		if existing, ok := p.Options[code]; ok {
			// RFC 3396 option concatenation if an option appears multiple times.
			p.Options[code] = append(existing, val...)
		} else {
			p.Options[code] = val
		}
		offset += optLen
	}

	return p, nil
}

func marshalDHCPPacket(p *dhcpPacket, opts []dhcpOption) []byte {
	var buf bytes.Buffer
	header := make([]byte, bootpHeaderLen)
	header[0] = p.Op
	header[1] = p.HType
	header[2] = p.HLen
	header[3] = p.Hops
	binary.BigEndian.PutUint32(header[4:8], p.XID)
	binary.BigEndian.PutUint16(header[8:10], p.Secs)
	binary.BigEndian.PutUint16(header[10:12], p.Flags)

	copyIP4(header[12:16], p.CIAddr)
	copyIP4(header[16:20], p.YIAddr)
	copyIP4(header[20:24], p.SIAddr)
	copyIP4(header[24:28], p.GIAddr)

	if len(p.CHAddr) > 0 {
		copy(header[28:44], p.CHAddr)
	} else {
		copy(header[28:44], p.CHAddrRaw[:])
	}

	copyCString(header[44:108], p.SName)
	copyCString(header[108:236], p.File)

	buf.Write(header)
	buf.Write(dhcpMagicCookie[:])

	for _, opt := range opts {
		if opt.Code == optPad || opt.Code == optEnd {
			continue
		}
		val := opt.Value
		for len(val) > 255 {
			buf.WriteByte(opt.Code)
			buf.WriteByte(255)
			buf.Write(val[:255])
			val = val[255:]
		}
		buf.WriteByte(opt.Code)
		buf.WriteByte(byte(len(val)))
		buf.Write(val)
		if opt.Code == optTFTPServerName || opt.Code == optBootfileName {
			// Emit an RFC 2132 PAD (0x00) byte after Option 66/67 so UEFI PXE
			// firmware (e.g. AMI Aptio V / ASUS EDK2) that reads Option 67
			// directly from the packet buffer as a C-string stops cleanly at
			// 0x00 instead of bleeding into subsequent options (e.g. Option 97
			// 0x61 0x11 -> "shimx64.efia\x11") or Option 255 (0xFF). Strict
			// RFC 2132 parsers skip 0x00 pad bytes without altering optLen.
			buf.WriteByte(optPad)
		}
	}
	buf.WriteByte(optEnd)

	for buf.Len() < dhcpMinReplyLen {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func (p *dhcpPacket) messageType() byte {
	if v := p.Options[optMessageType]; len(v) == 1 {
		return v[0]
	}
	return 0
}

func (p *dhcpPacket) requestedIP() net.IP {
	if v := p.Options[optRequestedIP]; len(v) == 4 {
		return net.IPv4(v[0], v[1], v[2], v[3]).To4()
	}
	return nil
}

func (p *dhcpPacket) serverID() net.IP {
	if v := p.Options[optServerID]; len(v) == 4 {
		return net.IPv4(v[0], v[1], v[2], v[3]).To4()
	}
	return nil
}

func (p *dhcpPacket) vendorClass() string {
	return string(p.Options[optVendorClass])
}

func (p *dhcpPacket) isHTTPClient() bool {
	return strings.HasPrefix(p.vendorClass(), "HTTPClient")
}

func (p *dhcpPacket) isPXEClient() bool {
	vc := p.vendorClass()
	return strings.HasPrefix(vc, "PXEClient") || strings.HasPrefix(vc, "HTTPClient")
}

func (p *dhcpPacket) isIPXE() bool {
	if uc, ok := p.Options[optUserClass]; ok && bytes.Contains(uc, []byte("iPXE")) {
		return true
	}
	if _, ok := p.Options[optIPXEEncap]; ok {
		return true
	}
	return false
}

func (p *dhcpPacket) clientArch() ClientArch {
	return DetectClientArch(p.Options[optClientArch])
}

func (p *dhcpPacket) macKey() string {
	if len(p.CHAddr) > 0 {
		return strings.ToLower(p.CHAddr.String())
	}
	return fmt.Sprintf("%x", p.CHAddrRaw[:6])
}

// buildPXEVendorOptions builds DHCP Option 43 sub-options for PXE 2.1 clients.
// Sub-option 6 (PXE_DISCOVERY_CONTROL) = 0x08 instructs the client to use the
// bootfile provided in the reply while still accepting port 4011 PXE requests.
func buildPXEVendorOptions() []byte {
	return []byte{
		6, 1, 0x0b, // PXE_DISCOVERY_CONTROL: USE_BOOTFILE | DISABLE_MCAST | DISABLE_BCAST
		255, // PXE_END
	}
}

func ipToUint32(ip net.IP) uint32 {
	ip4 := ip.To4()
	if ip4 == nil {
		return 0
	}
	return binary.BigEndian.Uint32(ip4)
}

func uint32ToIP(v uint32) net.IP {
	ip := make(net.IP, 4)
	binary.BigEndian.PutUint32(ip, v)
	return ip
}

func copyIP4(dst []byte, ip net.IP) {
	if ip4 := ip.To4(); ip4 != nil {
		copy(dst, ip4)
	}
}

func copyCString(dst []byte, s string) {
	if len(s) >= len(dst) {
		copy(dst, s[:len(dst)-1])
		return
	}
	copy(dst, s)
}

func trimNullString(b []byte) string {
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		return string(b[:idx])
	}
	return string(b)
}
