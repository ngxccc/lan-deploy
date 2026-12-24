package iscsi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
)

const (
	bhsSize          = 48
	maxDataSegLength = 256 * 1024 // 256 KiB per PDU safety cap

	// Initiator opcodes (RFC 3720 Section 10.2.1.2)
	opNopOut      byte = 0x00
	opSCSICmd     byte = 0x01
	opTaskMgmtReq byte = 0x02
	opLoginReq    byte = 0x03
	opTextReq     byte = 0x04
	opSCSIOut     byte = 0x05
	opLogoutReq   byte = 0x06

	// Target opcodes
	opNopIn        byte = 0x20
	opSCSIResp     byte = 0x21
	opTaskMgmtResp byte = 0x22
	opLoginResp    byte = 0x23
	opTextResp     byte = 0x24
	opDataIn       byte = 0x25
	opLogoutResp   byte = 0x26

	flagFinal byte = 0x80
)

type pdu struct {
	bhs  [bhsSize]byte
	data []byte
}

func (p *pdu) opcode() byte {
	return p.bhs[0] & 0x3F
}

func (p *pdu) immediate() bool {
	return p.bhs[0]&0x40 != 0
}

func (p *pdu) itt() uint32 {
	return binary.BigEndian.Uint32(p.bhs[16:20])
}

func (p *pdu) cmdSN() uint32 {
	return binary.BigEndian.Uint32(p.bhs[24:28])
}

func (p *pdu) dataSegmentLength() uint32 {
	return uint32(p.bhs[5])<<16 | uint32(p.bhs[6])<<8 | uint32(p.bhs[7])
}

func setDataSegmentLength(bhs *[bhsSize]byte, n int) {
	bhs[5] = byte(n >> 16)
	bhs[6] = byte(n >> 8)
	bhs[7] = byte(n)
}

func readPDU(r io.Reader) (*pdu, error) {
	var p pdu
	var scratch []byte
	if err := readPDUInto(r, &p, &scratch); err != nil {
		return nil, err
	}
	return &p, nil
}

func readPDUInto(r io.Reader, dst *pdu, scratch *[]byte) error {
	dst.data = nil
	if _, err := io.ReadFull(r, dst.bhs[:]); err != nil {
		return err
	}
	ahsLen := int(dst.bhs[4]) * 4
	if ahsLen > 4096 {
		return fmt.Errorf("iscsi: AHS length too large: %d", ahsLen)
	}
	if ahsLen > 0 {
		if _, err := io.CopyN(io.Discard, r, int64(ahsLen)); err != nil {
			return err
		}
	}
	dataLen := dst.dataSegmentLength()
	if dataLen > maxDataSegLength {
		return fmt.Errorf("iscsi: data segment too large: %d", dataLen)
	}
	if dataLen > 0 {
		pad := (4 - (dataLen % 4)) % 4
		need := int(dataLen + pad)
		if cap(*scratch) < need {
			*scratch = make([]byte, need)
		}
		buf := (*scratch)[:need]
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
		dst.data = buf[:dataLen]
	}
	return nil
}

func writePDU(w io.Writer, bhs *[bhsSize]byte, data []byte) error {
	setDataSegmentLength(bhs, len(data))
	if len(data) == 0 {
		_, err := w.Write(bhs[:])
		return err
	}
	pad := (4 - (len(data) % 4)) % 4
	var zeros [4]byte
	var vecs [3][]byte
	vecs[0] = bhs[:]
	vecs[1] = data
	n := 2
	if pad > 0 {
		vecs[2] = zeros[:pad]
		n = 3
	}
	bufs := net.Buffers(vecs[:n])
	_, err := bufs.WriteTo(w)
	return err
}

// parseTextParams decodes NUL-separated "Key=Value" pairs from Login/Text PDUs.
func parseTextParams(data []byte) map[string]string {
	params := make(map[string]string)
	for len(data) > 0 {
		end := 0
		for end < len(data) && data[end] != 0 {
			end++
		}
		entry := string(data[:end])
		if eq := strings.IndexByte(entry, '='); eq > 0 {
			params[entry[:eq]] = entry[eq+1:]
		}
		if end >= len(data) {
			break
		}
		data = data[end+1:]
	}
	return params
}

// encodeTextParams encodes ordered key-value pairs as NUL-terminated strings.
func encodeTextParams(pairs [][2]string) []byte {
	var b strings.Builder
	for _, kv := range pairs {
		b.WriteString(kv[0])
		b.WriteByte('=')
		b.WriteString(kv[1])
		b.WriteByte(0)
	}
	return []byte(b.String())
}

var errUnsupportedOpcode = errors.New("iscsi: unsupported opcode")
