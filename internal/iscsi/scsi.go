package iscsi

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
)

const (
	// cdBlockSize is the standard ISO9660/UDF CD/DVD-ROM logical sector size.
	// Exposing WinPE ISOs as PDT=0x05 CD-ROM with 2048-byte blocks allows Windows
	// cdrom.sys + cdfs.sys/udfs.sys to auto-mount the ISO with a drive letter
	// immediately upon boot without requiring MBR/GPT partitions.
	cdBlockSize = 2048

	scsiStatusGood           byte = 0x00
	scsiStatusCheckCondition byte = 0x02

	// SCSI Sense Keys
	senseIllegalRequest byte = 0x05
	senseDataProtect    byte = 0x07

	// SCSI Additional Sense Codes
	ascInvalidCommandOpcode byte = 0x20
	ascLBAOutOfRange        byte = 0x21
	ascInvalidFieldInCDB    byte = 0x24
	ascWriteProtected       byte = 0x27
)

type scsiResult struct {
	status byte
	data   []byte
	sense  []byte
}

type cdromLUN struct {
	reader      io.ReaderAt
	size        int64
	totalBlocks uint64
	serial      string
	deviceID    []byte
}

func newCDROMLUN(reader io.ReaderAt, size int64, iqn string) *cdromLUN {
	blocks := uint64((size + cdBlockSize - 1) / cdBlockSize)
	if blocks == 0 {
		blocks = 1
	}
	sum := sha256.Sum256([]byte(iqn))
	serial := hex.EncodeToString(sum[:8])
	devID := []byte("LANDEPLY" + serial)
	return &cdromLUN{
		reader:      reader,
		size:        size,
		totalBlocks: blocks,
		serial:      serial,
		deviceID:    devID,
	}
}

func buildFixedSense(senseKey, asc, ascq byte) []byte {
	sense := make([]byte, 18)
	sense[0] = 0x70 // Current errors, fixed format
	sense[2] = senseKey
	sense[7] = 10 // Additional sense length
	sense[12] = asc
	sense[13] = ascq
	return sense
}

func checkCondition(senseKey, asc byte) scsiResult {
	return scsiResult{
		status: scsiStatusCheckCondition,
		sense:  buildFixedSense(senseKey, asc, 0x00),
	}
}

func clampAlloc(data []byte, allocLen uint32) []byte {
	if allocLen == 0 {
		return nil
	}
	if uint32(len(data)) > allocLen {
		return data[:allocLen]
	}
	return data
}

func (l *cdromLUN) execute(cdb []byte, expectedLen uint32, scratch *[]byte) scsiResult {
	if len(cdb) == 0 {
		return checkCondition(senseIllegalRequest, ascInvalidCommandOpcode)
	}
	switch cdb[0] {
	case 0x00: // TEST UNIT READY
		return scsiResult{status: scsiStatusGood}

	case 0x03: // REQUEST SENSE
		alloc := uint32(18)
		if len(cdb) >= 5 {
			alloc = uint32(cdb[4])
		}
		return scsiResult{status: scsiStatusGood, data: clampAlloc(buildFixedSense(0x00, 0x00, 0x00), alloc)}

	case 0x12: // INQUIRY
		return l.handleInquiry(cdb)

	case 0xA0: // REPORT LUNS
		return l.handleReportLUNs(cdb)

	case 0x25: // READ CAPACITY (10)
		return l.handleReadCapacity10()

	case 0x9E: // SERVICE ACTION IN (16)
		if len(cdb) >= 2 && (cdb[1]&0x1F) == 0x10 { // READ CAPACITY (16)
			return l.handleReadCapacity16(cdb)
		}
		return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)

	case 0x08: // READ (6)
		if len(cdb) < 6 {
			return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
		}
		lba := uint64(cdb[1]&0x1F)<<16 | uint64(cdb[2])<<8 | uint64(cdb[3])
		blocks := uint32(cdb[4])
		if blocks == 0 {
			blocks = 256
		}
		return l.handleRead(lba, blocks, expectedLen, scratch)

	case 0x28: // READ (10)
		if len(cdb) < 10 {
			return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
		}
		lba := uint64(binary.BigEndian.Uint32(cdb[2:6]))
		blocks := uint32(binary.BigEndian.Uint16(cdb[7:9]))
		return l.handleRead(lba, blocks, expectedLen, scratch)

	case 0x88: // READ (16)
		if len(cdb) < 16 {
			return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
		}
		lba := binary.BigEndian.Uint64(cdb[2:10])
		blocks := binary.BigEndian.Uint32(cdb[10:14])
		return l.handleRead(lba, blocks, expectedLen, scratch)

	case 0x43: // READ TOC/PMA/ATIP (required by Windows cdrom.sys)
		return l.handleReadTOC(cdb)

	case 0x46: // GET CONFIGURATION (MMC-5)
		return l.handleGetConfiguration(cdb)

	case 0x4A: // GET EVENT STATUS NOTIFICATION (MMC-5)
		return l.handleGetEventStatus(cdb)

	case 0x51: // READ DISC INFORMATION (MMC-5)
		return l.handleReadDiscInfo(cdb)

	case 0x52: // READ TRACK INFORMATION (MMC-5)
		return l.handleReadTrackInfo(cdb)

	case 0x1A: // MODE SENSE (6)
		alloc := uint32(4)
		if len(cdb) >= 5 {
			alloc = uint32(cdb[4])
		}
		// Mode Parameter Header (6): length=3, medium=0x00, device-specific=0x80 (WP), blockDescLen=0
		resp := []byte{0x03, 0x00, 0x80, 0x00}
		return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}

	case 0x5A: // MODE SENSE (10)
		alloc := uint32(8)
		if len(cdb) >= 9 {
			alloc = uint32(binary.BigEndian.Uint16(cdb[7:9]))
		}
		// Mode Parameter Header (10): length=6, medium=0x00, device-specific=0x80 (WP)
		resp := []byte{0x00, 0x06, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00}
		return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}

	case 0x1E, 0x35, 0x1B: // PREVENT ALLOW MEDIUM REMOVAL, SYNCHRONIZE CACHE (10), START STOP UNIT
		return scsiResult{status: scsiStatusGood}

	case 0x0A, 0x2A, 0x2E, 0x8A: // WRITE (6/10/16) / WRITE AND VERIFY
		return checkCondition(senseDataProtect, ascWriteProtected)

	default:
		return checkCondition(senseIllegalRequest, ascInvalidCommandOpcode)
	}
}

func (l *cdromLUN) handleInquiry(cdb []byte) scsiResult {
	if len(cdb) < 6 {
		return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
	}
	evpd := cdb[1]&0x01 != 0
	pageCode := cdb[2]
	alloc := uint32(binary.BigEndian.Uint16(cdb[3:5]))

	if !evpd {
		if pageCode != 0 {
			return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
		}
		resp := make([]byte, 36)
		resp[0] = 0x05 // PDT: CD/DVD-ROM
		resp[1] = 0x80 // RMB: Removable media
		resp[2] = 0x05 // SPC-3
		resp[3] = 0x02 // Response data format = 2
		resp[4] = 31   // Additional length (36 - 5)
		copy(resp[8:16], "LANDEPLY")
		copy(resp[16:32], "WinPE ISO CD-ROM")
		copy(resp[32:36], "0001")
		return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}
	}

	switch pageCode {
	case 0x00: // Supported VPD Pages
		resp := []byte{0x05, 0x00, 0x00, 0x03, 0x00, 0x80, 0x83}
		return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}

	case 0x80: // Unit Serial Number
		resp := make([]byte, 4+len(l.serial))
		resp[0] = 0x05
		resp[1] = 0x80
		binary.BigEndian.PutUint16(resp[2:4], uint16(len(l.serial)))
		copy(resp[4:], l.serial)
		return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}

	case 0x83: // Device Identification (T10 vendor ID descriptor)
		descLen := len(l.deviceID)
		resp := make([]byte, 8+descLen)
		resp[0] = 0x05
		resp[1] = 0x83
		binary.BigEndian.PutUint16(resp[2:4], uint16(4+descLen))
		resp[4] = 0x02 // Code Set: ASCII
		resp[5] = 0x01 // Association: Logical Unit, Type: T10 Vendor ID
		resp[7] = byte(descLen)
		copy(resp[8:], l.deviceID)
		return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}

	default:
		return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
	}
}

func (l *cdromLUN) handleReportLUNs(cdb []byte) scsiResult {
	alloc := uint32(16)
	if len(cdb) >= 10 {
		alloc = binary.BigEndian.Uint32(cdb[6:10])
	}
	resp := make([]byte, 16)
	binary.BigEndian.PutUint32(resp[0:4], 8) // 1 LUN * 8 bytes
	// LUN 0 is all zeros in resp[8:16]
	return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}
}

func (l *cdromLUN) handleReadCapacity10() scsiResult {
	resp := make([]byte, 8)
	lastLBA := l.totalBlocks - 1
	if lastLBA > 0xFFFFFFFF {
		lastLBA = 0xFFFFFFFF
	}
	binary.BigEndian.PutUint32(resp[0:4], uint32(lastLBA))
	binary.BigEndian.PutUint32(resp[4:8], cdBlockSize)
	return scsiResult{status: scsiStatusGood, data: resp}
}

func (l *cdromLUN) handleReadCapacity16(cdb []byte) scsiResult {
	alloc := uint32(32)
	if len(cdb) >= 14 {
		alloc = binary.BigEndian.Uint32(cdb[10:14])
	}
	resp := make([]byte, 32)
	binary.BigEndian.PutUint64(resp[0:8], l.totalBlocks-1)
	binary.BigEndian.PutUint32(resp[8:12], cdBlockSize)
	return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}
}

func (l *cdromLUN) handleRead(lba uint64, blocks uint32, expectedLen uint32, scratch *[]byte) scsiResult {
	if blocks == 0 {
		return scsiResult{status: scsiStatusGood}
	}
	if lba >= l.totalBlocks || uint64(blocks) > l.totalBlocks-lba {
		return checkCondition(senseIllegalRequest, ascLBAOutOfRange)
	}
	byteLen := uint64(blocks) * cdBlockSize
	// Guard against pathological read requests exceeding 8 MiB per single SCSI command.
	const maxSingleRead = 8 * 1024 * 1024
	if byteLen > maxSingleRead {
		return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
	}
	if expectedLen > 0 && uint64(expectedLen) < byteLen {
		byteLen = uint64(expectedLen)
	}
	var buf []byte
	if scratch != nil {
		if cap(*scratch) < int(byteLen) {
			*scratch = make([]byte, byteLen)
		}
		buf = (*scratch)[:byteLen]
	} else {
		buf = make([]byte, byteLen)
	}
	offset := int64(lba * cdBlockSize)
	var filled int
	if offset < l.size {
		toRead := int64(byteLen)
		if offset+toRead > l.size {
			toRead = l.size - offset
		}
		n, err := l.reader.ReadAt(buf[:toRead], offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return checkCondition(senseIllegalRequest, ascLBAOutOfRange)
		}
		filled = n
	}
	if filled < len(buf) {
		clear(buf[filled:])
	}
	return scsiResult{status: scsiStatusGood, data: buf}
}

func lbaToMSF(lba uint64) (m, s, f byte) {
	// MSF adds a 2-second (150-frame) pre-gap offset per MMC-5.
	frames := lba + 150
	if frames > 99*60*75 {
		frames = 99 * 60 * 75
	}
	m = byte(frames / (60 * 75))
	rem := frames % (60 * 75)
	s = byte(rem / 75)
	f = byte(rem % 75)
	return m, s, f
}

func (l *cdromLUN) handleReadTOC(cdb []byte) scsiResult {
	if len(cdb) < 10 {
		return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
	}
	msf := cdb[1]&0x02 != 0
	format := cdb[2] & 0x0F
	alloc := uint32(binary.BigEndian.Uint16(cdb[7:9]))

	switch format {
	case 0x00: // Formatted TOC (Track 1 + Lead-Out 0xAA)
		resp := make([]byte, 20)
		binary.BigEndian.PutUint16(resp[0:2], 18) // Data length excluding length field
		resp[2] = 1                               // First track
		resp[3] = 1                               // Last track

		// Track 1 descriptor
		resp[5] = 0x14 // ADR=1, Control=4 (Data track)
		resp[6] = 1    // Track 1
		if msf {
			m, s, f := lbaToMSF(0)
			resp[9], resp[10], resp[11] = m, s, f
		}

		// Lead-out track (0xAA)
		resp[13] = 0x14
		resp[14] = 0xAA
		if msf {
			m, s, f := lbaToMSF(l.totalBlocks)
			resp[17], resp[18], resp[19] = m, s, f
		} else {
			leadOut := l.totalBlocks
			if leadOut > 0xFFFFFFFF {
				leadOut = 0xFFFFFFFF
			}
			binary.BigEndian.PutUint32(resp[16:20], uint32(leadOut))
		}
		return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}

	case 0x01: // Multi-session info (1 session starting at Track 1, LBA 0)
		resp := make([]byte, 12)
		binary.BigEndian.PutUint16(resp[0:2], 10)
		resp[2] = 1 // First complete session
		resp[3] = 1 // Last complete session
		resp[5] = 0x14
		resp[6] = 1
		if msf {
			m, s, f := lbaToMSF(0)
			resp[9], resp[10], resp[11] = m, s, f
		}
		return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}

	default:
		return checkCondition(senseIllegalRequest, ascInvalidFieldInCDB)
	}
}

func (l *cdromLUN) handleGetConfiguration(cdb []byte) scsiResult {
	alloc := uint32(16)
	if len(cdb) >= 9 {
		alloc = uint32(binary.BigEndian.Uint16(cdb[7:9]))
	}
	// Feature Header (8 bytes) + Profile List Feature 0x0000 (8 bytes: DVD-ROM 0x0010 current)
	resp := make([]byte, 16)
	binary.BigEndian.PutUint32(resp[0:4], 12) // Data length excluding length field
	binary.BigEndian.PutUint16(resp[6:8], 0x0010)
	// Feature 0x0000: Profile List
	resp[10] = 0x03 // Persistent + Current
	resp[11] = 0x04 // Additional length (1 profile * 4 bytes)
	binary.BigEndian.PutUint16(resp[12:14], 0x0010)
	resp[14] = 0x01 // CurrentP = 1
	return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}
}

func (l *cdromLUN) handleGetEventStatus(cdb []byte) scsiResult {
	alloc := uint32(8)
	if len(cdb) >= 9 {
		alloc = uint32(binary.BigEndian.Uint16(cdb[7:9]))
	}
	// Event Header (4 bytes) + Media Event Descriptor (4 bytes: Media Present = 0x02)
	resp := []byte{
		0x00, 0x06, // Event descriptor length
		0x04,       // Notification class: Media (0x04)
		0x10,       // Supported event classes: Media bit
		0x00,       // Media event: NoChange
		0x02,       // Media status: Media Present (bit 1)
		0x00, 0x00, // Start/End slot
	}
	return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}
}

func (l *cdromLUN) handleReadDiscInfo(cdb []byte) scsiResult {
	alloc := uint32(34)
	if len(cdb) >= 9 {
		alloc = uint32(binary.BigEndian.Uint16(cdb[7:9]))
	}
	resp := make([]byte, 34)
	binary.BigEndian.PutUint16(resp[0:2], 32)
	resp[2] = 0x0E // Complete disc (0x02) + Complete last session (0x0C)
	resp[3] = 1    // First track on disc
	resp[4] = 1    // Number of sessions (LSB)
	resp[5] = 1    // First track in last session (LSB)
	resp[6] = 1    // Last track in last session (LSB)
	return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}
}

func (l *cdromLUN) handleReadTrackInfo(cdb []byte) scsiResult {
	alloc := uint32(36)
	if len(cdb) >= 9 {
		alloc = uint32(binary.BigEndian.Uint16(cdb[7:9]))
	}
	resp := make([]byte, 36)
	binary.BigEndian.PutUint16(resp[0:2], 34)
	resp[2] = 1    // Track 1 (LSB)
	resp[3] = 1    // Session 1 (LSB)
	resp[5] = 0x04 // Track mode: Data
	resp[6] = 0x01 // Data mode 1
	trackSize := l.totalBlocks
	if trackSize > 0xFFFFFFFF {
		trackSize = 0xFFFFFFFF
	}
	binary.BigEndian.PutUint32(resp[24:28], uint32(trackSize))
	return scsiResult{status: scsiStatusGood, data: clampAlloc(resp, alloc)}
}
