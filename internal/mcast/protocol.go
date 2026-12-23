package mcast

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"net"
	"regexp"
	"strconv"
	"strings"
)

const (
	// ProtocolVersion is the wire format version for LAN Deploy native multicast.
	ProtocolVersion uint8 = 1

	// HeaderSize is the fixed binary header size in bytes.
	HeaderSize = 24

	// DefaultPortBase is the default even UDP port base (data=9000, control=9001).
	DefaultPortBase = 9000

	// DefaultChunkSize keeps UDP payloads cleanly below 1500-byte Ethernet MTU
	// (1400 payload + 24 header + 28 IP/UDP = 1452 bytes) to prevent IP fragmentation.
	DefaultChunkSize = 1400

	// DefaultBlockChunks groups 128 chunks (~175 KiB) per ACK/NACK block so
	// NACK bitmaps fit in 16 bytes and RAM usage stays under 1 MiB.
	DefaultBlockChunks = 128

	// MaxChunkSize bounds wire payloads safely inside a single jumbo/standard UDP datagram.
	MaxChunkSize = 8192

	// MaxBlockChunks bounds bitmask size cleanly (up to 512 chunks -> 64-byte NACK bitmap).
	MaxBlockChunks = 512

	// DefaultMaxBitrateBytesPerSec is the default LAN-safe pacing cap (~800 Mbps = 100 MB/s)
	// used when MaxBitrate is empty so UDP bursts do not overrun NIC or switch buffers.
	DefaultMaxBitrateBytesPerSec int64 = 100 * 1024 * 1024

	// DefaultFECParity is the default number of interleaved XOR parity packets emitted per block.
	DefaultFECParity = 8

	// MaxFECParity caps the number of interleaved XOR parity stripes per block.
	MaxFECParity = 16

	// FlagFECEnabled indicates inline XOR FEC parity packets are active for the transfer/block.
	FlagFECEnabled uint16 = 1 << 0

	// flagFECParityShift and flagFECParityMask encode the active block parity count (0..MaxFECParity)
	// in Packet.Flags bits [5:1] without colliding with FlagFECEnabled (bit 0) or FlagPipelineW2 (bit 6).
	flagFECParityShift        = 1
	flagFECParityMask  uint16 = 0x1F << flagFECParityShift

	// FlagPipelineW2 advertises support for the 2-block pipelined sliding window (W=2).
	FlagPipelineW2 uint16 = 1 << 6
)

// SetFECParityFlag encodes parityCount (0..MaxFECParity) into Packet.Flags bits [5:1]
// and sets FlagFECEnabled iff parityCount > 0, preserving all other flag bits.
func SetFECParityFlag(flags uint16, parityCount int) uint16 {
	flags &^= FlagFECEnabled | flagFECParityMask
	if parityCount <= 0 {
		return flags
	}
	if parityCount > MaxFECParity {
		parityCount = MaxFECParity
	}
	return flags | FlagFECEnabled | (uint16(parityCount) << flagFECParityShift)
}

// GetFECParityFlag extracts the encoded block parity count from Packet.Flags bits [5:1].
func GetFECParityFlag(flags uint16) int {
	if flags&FlagFECEnabled == 0 {
		return 0
	}
	p := int((flags & flagFECParityMask) >> flagFECParityShift)
	if p > MaxFECParity {
		return MaxFECParity
	}
	return p
}

var magicBytes = [4]byte{'L', 'D', 'M', 'C'}

// PacketType identifies the role of a multicast wire datagram.
type PacketType uint8

const (
	PacketAnnounce PacketType = 1
	PacketJoin     PacketType = 2
	PacketJoinAck  PacketType = 3
	PacketStart    PacketType = 4
	PacketData     PacketType = 5
	PacketBlockEnd PacketType = 6
	PacketAck      PacketType = 7
	PacketNack     PacketType = 8
	PacketEOF      PacketType = 9
	PacketDone     PacketType = 10
	PacketAbort    PacketType = 11
	PacketFEC      PacketType = 12
)

// Packet represents a decoded LAN Deploy multicast datagram.
type Packet struct {
	Type        PacketType
	Flags       uint16
	SessionHash uint32
	BlockID     uint32
	ChunkIdx    uint16
	Payload     []byte
}

// SessionHash deterministically hashes a session ID into a 32-bit wire identifier.
func SessionHash(sessionID string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.TrimSpace(sessionID)))
	return h.Sum32()
}

// GroupAddrForPort derives a deterministic RFC 2365 org-local IPv4 multicast address
// (239.255.100.x) from an even UDP port base.
func GroupAddrForPort(portBase int) string {
	if portBase <= 0 {
		portBase = DefaultPortBase
	}
	octet := ((portBase / 2) % 250) + 1
	return fmt.Sprintf("239.255.100.%d", octet)
}

// ValidatePortBase checks that portBase is an even UDP port between 1024 and 65500.
func ValidatePortBase(portBase int) error {
	if portBase < 1024 || portBase > 65500 || portBase%2 != 0 {
		return fmt.Errorf("cổng UDP Multicast (PortBase) phải là số chẵn từ 1024 đến 65500 (nhận %d)", portBase)
	}
	return nil
}

var reBitrate = regexp.MustCompile(`^[1-9][0-9]*[kKmMgG]?$`)

// ValidateBitrate validates an optional multicast rate cap string (e.g. "80m", "800m", "100000k", "1g").
func ValidateBitrate(rate string) error {
	_, err := ParseBitrate(rate)
	return err
}

// ParseBitrate parses a bitrate cap string (bits per second, with optional k/m/g suffix)
// into bytes per second. An empty string returns (0, nil) meaning use default pacing.
func ParseBitrate(rate string) (int64, error) {
	r := strings.TrimSpace(rate)
	if r == "" {
		return 0, nil
	}
	if !reBitrate.MatchString(r) {
		return 0, fmt.Errorf("giới hạn băng thông multicast không hợp lệ (%q): dùng dạng số kèm k/m/g (ví dụ 80m, 800m)", rate)
	}
	mult := int64(1)
	numPart := r
	last := r[len(r)-1]
	switch last {
	case 'k', 'K':
		mult = 1000
		numPart = r[:len(r)-1]
	case 'm', 'M':
		mult = 1000 * 1000
		numPart = r[:len(r)-1]
	case 'g', 'G':
		mult = 1000 * 1000 * 1000
		numPart = r[:len(r)-1]
	}
	val, err := strconv.ParseInt(numPart, 10, 64)
	if err != nil || val <= 0 {
		return 0, fmt.Errorf("giới hạn băng thông multicast không hợp lệ (%q)", rate)
	}
	// Guard against int64 overflow before multiplying.
	if val > (1<<62)/mult {
		return 0, fmt.Errorf("giới hạn băng thông multicast vượt quá giới hạn cho phép (%q)", rate)
	}
	bitsPerSec := val * mult
	bytesPerSec := bitsPerSec / 8
	if bytesPerSec < 1024 {
		bytesPerSec = 1024
	}
	return bytesPerSec, nil
}

// EncodePacket serializes pkt into dst (reusing dst if large enough) and appends an IEEE CRC32.
func EncodePacket(dst []byte, pkt Packet) ([]byte, error) {
	if len(pkt.Payload) > 0xFFFF {
		return nil, fmt.Errorf("mcast payload too large: %d", len(pkt.Payload))
	}
	total := HeaderSize + len(pkt.Payload)
	if cap(dst) < total {
		dst = make([]byte, total)
	} else {
		dst = dst[:total]
	}

	copy(dst[0:4], magicBytes[:])
	dst[4] = ProtocolVersion
	dst[5] = uint8(pkt.Type)
	binary.BigEndian.PutUint16(dst[6:8], pkt.Flags)
	binary.BigEndian.PutUint32(dst[8:12], pkt.SessionHash)
	binary.BigEndian.PutUint32(dst[12:16], pkt.BlockID)
	binary.BigEndian.PutUint16(dst[16:18], pkt.ChunkIdx)
	binary.BigEndian.PutUint16(dst[18:20], uint16(len(pkt.Payload)))
	copy(dst[HeaderSize:], pkt.Payload)

	crc := crc32.Update(0, crc32.IEEETable, dst[0:20])
	crc = crc32.Update(crc, crc32.IEEETable, dst[HeaderSize:])
	binary.BigEndian.PutUint32(dst[20:24], crc)
	return dst, nil
}

// DecodePacket parses and CRC32-verifies a raw UDP datagram.
// The returned Packet.Payload aliases raw to avoid per-packet allocations.
func DecodePacket(raw []byte) (Packet, error) {
	if len(raw) < HeaderSize {
		return Packet{}, errors.New("packet too short")
	}
	if raw[0] != magicBytes[0] || raw[1] != magicBytes[1] || raw[2] != magicBytes[2] || raw[3] != magicBytes[3] {
		return Packet{}, errors.New("invalid magic")
	}
	if raw[4] != ProtocolVersion {
		return Packet{}, fmt.Errorf("unsupported version %d", raw[4])
	}
	payloadLen := int(binary.BigEndian.Uint16(raw[18:20]))
	if HeaderSize+payloadLen > len(raw) {
		return Packet{}, errors.New("truncated payload")
	}
	payload := raw[HeaderSize : HeaderSize+payloadLen]

	wantCRC := binary.BigEndian.Uint32(raw[20:24])
	crc := crc32.Update(0, crc32.IEEETable, raw[0:20])
	crc = crc32.Update(crc, crc32.IEEETable, payload)
	if crc != wantCRC {
		return Packet{}, errors.New("crc32 mismatch")
	}

	return Packet{
		Type:        PacketType(raw[5]),
		Flags:       binary.BigEndian.Uint16(raw[6:8]),
		SessionHash: binary.BigEndian.Uint32(raw[8:12]),
		BlockID:     binary.BigEndian.Uint32(raw[12:16]),
		ChunkIdx:    binary.BigEndian.Uint16(raw[16:18]),
		Payload:     payload,
	}, nil
}

// encodeMetaPayload encodes (TotalBytes, ChunkSize, BlockChunks) into 16 bytes for ANNOUNCE/JOIN_ACK/START.
func encodeMetaPayload(totalBytes uint64, chunkSize, blockChunks uint16) []byte {
	buf := make([]byte, 16)
	binary.BigEndian.PutUint64(buf[0:8], totalBytes)
	binary.BigEndian.PutUint16(buf[8:10], chunkSize)
	binary.BigEndian.PutUint16(buf[10:12], blockChunks)
	return buf
}

func decodeMetaPayload(b []byte) (totalBytes uint64, chunkSize, blockChunks uint16, err error) {
	if len(b) < 12 {
		return 0, 0, 0, errors.New("meta payload too short")
	}
	totalBytes = binary.BigEndian.Uint64(b[0:8])
	chunkSize = binary.BigEndian.Uint16(b[8:10])
	blockChunks = binary.BigEndian.Uint16(b[10:12])
	return totalBytes, chunkSize, blockChunks, nil
}

func encodeBlockEndPayload(blockCRC uint32) []byte {
	buf := make([]byte, 4)
	binary.BigEndian.PutUint32(buf, blockCRC)
	return buf
}

func decodeBlockEndPayload(b []byte) (uint32, error) {
	if len(b) < 4 {
		return 0, errors.New("block_end payload too short")
	}
	return binary.BigEndian.Uint32(b[0:4]), nil
}

func encodeEOFPayload(totalBytes uint64, digest [32]byte) []byte {
	buf := make([]byte, 40)
	binary.BigEndian.PutUint64(buf[0:8], totalBytes)
	copy(buf[8:40], digest[:])
	return buf
}

func decodeEOFPayload(b []byte) (uint64, [32]byte, error) {
	var digest [32]byte
	if len(b) < 40 {
		return 0, digest, errors.New("eof payload too short")
	}
	total := binary.BigEndian.Uint64(b[0:8])
	copy(digest[:], b[8:40])
	return total, digest, nil
}

// bitmaskLen returns the number of bytes required to hold numBits flags.
func bitmaskLen(numBits int) int {
	return (numBits + 7) / 8
}

// setBit sets bit idx in mask.
func setBit(mask []byte, idx int) {
	byteIdx := idx / 8
	if byteIdx >= 0 && byteIdx < len(mask) {
		mask[byteIdx] |= 1 << uint(idx%8)
	}
}

// hasBit returns true if bit idx is set in mask.
func hasBit(mask []byte, idx int) bool {
	byteIdx := idx / 8
	if byteIdx < 0 || byteIdx >= len(mask) {
		return false
	}
	return (mask[byteIdx] & (1 << uint(idx%8))) != 0
}

// mergeBitmask ORs src into dst.
func mergeBitmask(dst, src []byte) {
	n := len(dst)
	if len(src) < n {
		n = len(src)
	}
	for i := 0; i < n; i++ {
		dst[i] |= src[i]
	}
}

// anyBitSet returns true if at least one bit in mask is non-zero.
func anyBitSet(mask []byte) bool {
	for _, b := range mask {
		if b != 0 {
			return true
		}
	}
	return false
}

// countBits returns the total number of set bits in mask.
func countBits(mask []byte) int {
	total := 0
	for _, b := range mask {
		for b != 0 {
			b &= b - 1
			total++
		}
	}
	return total
}

// resolveInterfaceByNameOrIP locates a multicast-capable network interface matching
// name or localIP. Returns nil if no explicit multicast-capable interface matches
// (allowing OS default routing on platforms such as Windows loopback).
func resolveInterfaceByNameOrIP(name, localIP string) *net.Interface {
	name = strings.TrimSpace(name)
	if name != "" {
		if iface, err := net.InterfaceByName(name); err == nil && iface != nil {
			if iface.Flags&net.FlagMulticast != 0 {
				return iface
			}
		}
	}
	targetIP := net.ParseIP(strings.TrimSpace(localIP)).To4()
	if targetIP == nil {
		return nil
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for i := range ifaces {
		iface := &ifaces[i]
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				if ip4 := ipNet.IP.To4(); ip4 != nil && ip4.Equal(targetIP) {
					return iface
				}
			}
		}
	}
	return nil
}

// resolveInterfaceForPeer uses the OS routing table to find the local interface
// facing peerIP, returning nil if no multicast-capable interface matches.
func resolveInterfaceForPeer(peerIP string, port int) *net.Interface {
	ip := net.ParseIP(strings.TrimSpace(peerIP)).To4()
	if ip == nil {
		return nil
	}
	if port <= 0 {
		port = DefaultPortBase
	}
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: ip, Port: port})
	if err != nil {
		return nil
	}
	localAddr, _ := conn.LocalAddr().(*net.UDPAddr)
	_ = conn.Close()
	if localAddr == nil || localAddr.IP == nil {
		return nil
	}
	return resolveInterfaceByNameOrIP("", localAddr.IP.String())
}
