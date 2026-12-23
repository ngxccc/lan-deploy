package iscsi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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
	if _, err := io.ReadFull(r, p.bhs[:]); err != nil {
		return nil, err
	}
	ahsLen := int(p.bhs[4]) * 4
	if ahsLen > 4096 {
		return nil, fmt.Errorf("iscsi: AHS length too large: %d", ahsLen)
	}
	if ahsLen > 0 {
		if _, err := io.CopyN(io.Discard, r, int64(ahsLen)); err != nil {
			return nil, err
		}
	}
	dataLen := p.dataSegmentLength()
	if dataLen > maxDataSegLength {
		return nil, fmt.Errorf("iscsi: data segment too large: %d", dataLen)
	}
	if dataLen > 0 {
		pad := (4 - (dataLen % 4)) % 4
		buf := make([]byte, dataLen+pad)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		p.data = buf[:dataLen]
	}
	return &p, nil
}

func writePDU(w io.Writer, bhs *[bhsSize]byte, data []byte) error {
	setDataSegmentLength(bhs, len(data))
	if _, err := w.Write(bhs[:]); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	if pad := (4 - (len(data) % 4)) % 4; pad > 0 {
		var zeros [4]byte
		if _, err := w.Write(zeros[:pad]); err != nil {
			return err
		}
	}
	return nil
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
