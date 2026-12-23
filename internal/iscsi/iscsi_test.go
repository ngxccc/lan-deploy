package iscsi

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type staticResolver struct {
	targets []Target
}

func (r *staticResolver) ListTargets() []Target {
	return r.targets
}

func (r *staticResolver) ResolveTarget(iqn string) (Target, bool) {
	for _, t := range r.targets {
		if strings.EqualFold(t.IQN, iqn) {
			return t, true
		}
	}
	return Target{}, false
}

func TestTargetIQNAndSANURI(t *testing.T) {
	iqn := TargetIQN("Anhdv Boot Free 27.1.0.ISO")
	want := "iqn.2026-01.lan-deploy:anhdv-boot-free-27.1.0.iso"
	if iqn != want {
		t.Fatalf("TargetIQN = %q, want %q", iqn, want)
	}
	uri := BuildIPXESANURI("192.168.1.10", 3260, "Anhdv Boot Free 27.1.0.ISO")
	wantURI := "iscsi:192.168.1.10::3260:0:" + want
	if uri != wantURI {
		t.Fatalf("BuildIPXESANURI = %q, want %q", uri, wantURI)
	}
}

func makeLoginPDU(itt, cmdSN uint32, csg, nsg byte, transit bool, pairs [][2]string) (*[bhsSize]byte, []byte) {
	var bhs [bhsSize]byte
	bhs[0] = opLoginReq | 0x40
	flags := csg << 2
	if transit {
		flags |= 0x80 | nsg
	}
	bhs[1] = flags
	bhs[8] = 0x00
	bhs[9] = 0x02
	bhs[10] = 0x3D
	binary.BigEndian.PutUint32(bhs[16:20], itt)
	binary.BigEndian.PutUint32(bhs[24:28], cmdSN)
	return &bhs, encodeTextParams(pairs)
}

func sendSCSICmd(t *testing.T, conn net.Conn, itt, cmdSN, expectedLen uint32, cdb []byte) (byte, []byte, []byte) {
	t.Helper()
	var bhs [bhsSize]byte
	bhs[0] = opSCSICmd
	bhs[1] = flagFinal | 0x40 // R=1 (Read)
	binary.BigEndian.PutUint32(bhs[16:20], itt)
	binary.BigEndian.PutUint32(bhs[20:24], expectedLen)
	binary.BigEndian.PutUint32(bhs[24:28], cmdSN)
	copy(bhs[32:48], cdb)
	if err := writePDU(conn, &bhs, nil); err != nil {
		t.Fatalf("write SCSI cmd 0x%02x: %v", cdb[0], err)
	}

	var data bytes.Buffer
	for {
		resp, err := readPDU(conn)
		if err != nil {
			t.Fatalf("read SCSI resp for 0x%02x: %v", cdb[0], err)
		}
		switch resp.opcode() {
		case opDataIn:
			data.Write(resp.data)
			if resp.bhs[1]&0x01 != 0 { // S=1 Status present
				return resp.bhs[3], data.Bytes(), nil
			}
		case opSCSIResp:
			var sense []byte
			if len(resp.data) >= 2 {
				sLen := int(binary.BigEndian.Uint16(resp.data[0:2]))
				if 2+sLen <= len(resp.data) {
					sense = resp.data[2 : 2+sLen]
				}
			}
			return resp.bhs[3], data.Bytes(), sense
		default:
			t.Fatalf("unexpected response opcode 0x%02x", resp.opcode())
		}
	}
}

func TestISCSIServerEndToEndDiscoveryLoginAndSCSI(t *testing.T) {
	dir := t.TempDir()
	isoPath := filepath.Join(dir, "anhdv-boot-free-27.1.0.iso")
	// 150 KiB + 123 trailing bytes to test multi-PDU chunked reads and partial-sector zero padding.
	rawISO := make([]byte, 150*1024+123)
	for i := range rawISO {
		rawISO[i] = byte((i*31 + 7) & 0xFF)
	}
	if err := os.WriteFile(isoPath, rawISO, 0o600); err != nil {
		t.Fatalf("write iso: %v", err)
	}

	iqn := TargetIQN("anhdv-boot-free-27.1.0.iso")
	srv := NewServer("127.0.0.1:0", &staticResolver{
		targets: []Target{{IQN: iqn, Name: "anhdv-boot-free-27.1.0.iso", Path: isoPath, Size: int64(len(rawISO))}},
	})
	port, err := srv.ListenAndStart(context.Background())
	if err != nil {
		t.Fatalf("ListenAndStart: %v", err)
	}
	defer func() { _ = srv.Close() }()

	addr := fmt.Sprintf("127.0.0.1:%d", port)

	// 1. Discovery session (SendTargets=All)
	discConn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial discovery: %v", err)
	}
	bhs, data := makeLoginPDU(1, 0, 0, 3, true, [][2]string{
		{"InitiatorName", "iqn.2026-01.test:initiator"},
		{"SessionType", "Discovery"},
		{"AuthMethod", "None"},
	})
	if err := writePDU(discConn, bhs, data); err != nil {
		t.Fatalf("write discovery login: %v", err)
	}
	loginResp, err := readPDU(discConn)
	if err != nil || loginResp.opcode() != opLoginResp || loginResp.bhs[36] != 0 {
		t.Fatalf("discovery login failed: resp=%+v err=%v", loginResp, err)
	}
	var textBHS [bhsSize]byte
	textBHS[0] = opTextReq
	textBHS[1] = flagFinal
	binary.BigEndian.PutUint32(textBHS[16:20], 2)
	binary.BigEndian.PutUint32(textBHS[24:28], 1)
	if err := writePDU(discConn, &textBHS, encodeTextParams([][2]string{{"SendTargets", "All"}})); err != nil {
		t.Fatalf("write text req: %v", err)
	}
	textResp, err := readPDU(discConn)
	if err != nil || textResp.opcode() != opTextResp {
		t.Fatalf("read text resp: %v", err)
	}
	textParams := parseTextParams(textResp.data)
	if textParams["TargetName"] != iqn {
		t.Fatalf("discovery TargetName = %q, want %q", textParams["TargetName"], iqn)
	}
	_ = discConn.Close()

	// 2. Normal 2-stage login (Windows MSiSCSI style) + full SCSI command matrix
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial normal: %v", err)
	}
	defer func() { _ = conn.Close() }()

	// Stage 0 -> 1
	bhs, data = makeLoginPDU(10, 0, 0, 1, true, [][2]string{
		{"InitiatorName", "iqn.2026-01.test:winpe"},
		{"TargetName", iqn},
		{"SessionType", "Normal"},
		{"AuthMethod", "None"},
	})
	if err := writePDU(conn, bhs, data); err != nil {
		t.Fatalf("login stage 0: %v", err)
	}
	resp, err := readPDU(conn)
	if err != nil || resp.opcode() != opLoginResp || resp.bhs[36] != 0 {
		t.Fatalf("login stage 0 resp failed: %v", err)
	}

	// Stage 1 -> 3 (negotiate small 16 KiB MaxRecvDataSegmentLength to force multi-PDU Data-In)
	bhs, data = makeLoginPDU(11, 0, 1, 3, true, [][2]string{
		{"HeaderDigest", "None"},
		{"DataDigest", "None"},
		{"MaxRecvDataSegmentLength", "16384"},
	})
	if err := writePDU(conn, bhs, data); err != nil {
		t.Fatalf("login stage 1: %v", err)
	}
	resp, err = readPDU(conn)
	if err != nil || resp.opcode() != opLoginResp || resp.bhs[36] != 0 || binary.BigEndian.Uint16(resp.bhs[14:16]) == 0 {
		t.Fatalf("login stage 1 resp failed: err=%v", err)
	}

	// TEST UNIT READY
	if status, _, _ := sendSCSICmd(t, conn, 20, 1, 0, []byte{0x00, 0, 0, 0, 0, 0}); status != scsiStatusGood {
		t.Fatalf("TEST UNIT READY status=0x%02x", status)
	}

	// INQUIRY (PDT=0x05 CD-ROM, RMB=0x80)
	status, inq, _ := sendSCSICmd(t, conn, 21, 2, 36, []byte{0x12, 0, 0, 0, 36, 0})
	if status != scsiStatusGood || len(inq) != 36 || inq[0] != 0x05 || inq[1] != 0x80 {
		t.Fatalf("INQUIRY unexpected: status=0x%02x len=%d bytes=%x", status, len(inq), inq[:minInt(len(inq), 4)])
	}

	// INQUIRY VPD 0x83
	status, vpd83, _ := sendSCSICmd(t, conn, 22, 3, 64, []byte{0x12, 0x01, 0x83, 0, 64, 0})
	if status != scsiStatusGood || len(vpd83) < 12 || vpd83[1] != 0x83 {
		t.Fatalf("INQUIRY VPD 0x83 failed: status=0x%02x len=%d", status, len(vpd83))
	}

	// READ CAPACITY (10)
	status, cap10, _ := sendSCSICmd(t, conn, 23, 4, 8, []byte{0x25, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	wantBlocks := uint32((len(rawISO) + cdBlockSize - 1) / cdBlockSize)
	if status != scsiStatusGood || len(cap10) != 8 {
		t.Fatalf("READ CAPACITY(10) failed: status=0x%02x len=%d", status, len(cap10))
	}
	if gotLastLBA := binary.BigEndian.Uint32(cap10[0:4]); gotLastLBA != wantBlocks-1 {
		t.Fatalf("lastLBA=%d, want %d", gotLastLBA, wantBlocks-1)
	}
	if gotBS := binary.BigEndian.Uint32(cap10[4:8]); gotBS != cdBlockSize {
		t.Fatalf("blockSize=%d, want %d", gotBS, cdBlockSize)
	}

	// READ TOC (Format 0 LBA) — required by Windows cdrom.sys
	status, toc, _ := sendSCSICmd(t, conn, 24, 5, 20, []byte{0x43, 0x00, 0x00, 0, 0, 0, 0, 0, 20, 0})
	if status != scsiStatusGood || len(toc) != 20 || toc[2] != 1 || toc[3] != 1 || toc[14] != 0xAA {
		t.Fatalf("READ TOC unexpected: status=0x%02x toc=%x", status, toc)
	}

	// MODE SENSE (6) — Write Protect bit 0x80
	status, ms6, _ := sendSCSICmd(t, conn, 25, 6, 4, []byte{0x1A, 0, 0x3F, 0, 4, 0})
	if status != scsiStatusGood || len(ms6) != 4 || ms6[2]&0x80 == 0 {
		t.Fatalf("MODE SENSE(6) WP bit not set: status=0x%02x ms6=%x", status, ms6)
	}

	// READ (10) across the entire image (forces >9 Data-In PDUs at 16 KiB + trailing zero-padded sector)
	readCDB := make([]byte, 10)
	readCDB[0] = 0x28
	binary.BigEndian.PutUint32(readCDB[2:6], 0)
	binary.BigEndian.PutUint16(readCDB[7:9], uint16(wantBlocks))
	status, gotData, _ := sendSCSICmd(t, conn, 26, 7, wantBlocks*cdBlockSize, readCDB)
	if status != scsiStatusGood || len(gotData) != int(wantBlocks*cdBlockSize) {
		t.Fatalf("READ(10) failed: status=0x%02x len=%d", status, len(gotData))
	}
	if !bytes.Equal(gotData[:len(rawISO)], rawISO) {
		t.Fatalf("READ(10) payload mismatch")
	}
	for i := len(rawISO); i < len(gotData); i++ {
		if gotData[i] != 0 {
			t.Fatalf("expected zero padding at offset %d, got 0x%02x", i, gotData[i])
		}
	}

	// WRITE (10) rejected with CHECK CONDITION / DATA PROTECT (0x07, ASC 0x27)
	status, _, sense := sendSCSICmd(t, conn, 27, 8, 0, []byte{0x2A, 0, 0, 0, 0, 0, 0, 0, 1, 0})
	if status != scsiStatusCheckCondition || len(sense) < 14 || sense[2] != senseDataProtect || sense[12] != ascWriteProtected {
		t.Fatalf("WRITE(10) expected DATA PROTECT, got status=0x%02x sense=%x", status, sense)
	}

	// NOP-Out -> NOP-In keepalive
	var nopBHS [bhsSize]byte
	nopBHS[0] = opNopOut | 0x40
	nopBHS[1] = flagFinal
	binary.BigEndian.PutUint32(nopBHS[16:20], 99)
	binary.BigEndian.PutUint32(nopBHS[24:28], 9)
	if err := writePDU(conn, &nopBHS, []byte("ping")); err != nil {
		t.Fatalf("write NOP-Out: %v", err)
	}
	nopResp, err := readPDU(conn)
	if err != nil || nopResp.opcode() != opNopIn || nopResp.itt() != 99 || string(nopResp.data) != "ping" {
		t.Fatalf("NOP-In unexpected: resp=%+v err=%v", nopResp, err)
	}

	// Concurrent multi-client READ(10) under -race
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			c, dialErr := net.Dial("tcp", addr)
			if dialErr != nil {
				t.Errorf("client %d dial: %v", id, dialErr)
				return
			}
			defer func() { _ = c.Close() }()
			lbhs, ldata := makeLoginPDU(uint32(100+id), 0, 0, 3, true, [][2]string{
				{"InitiatorName", fmt.Sprintf("iqn.2026-01.test:c%d", id)},
				{"TargetName", iqn},
				{"SessionType", "Normal"},
			})
			if werr := writePDU(c, lbhs, ldata); werr != nil {
				t.Errorf("client %d login write: %v", id, werr)
				return
			}
			if _, rerr := readPDU(c); rerr != nil {
				t.Errorf("client %d login read: %v", id, rerr)
				return
			}
			st, rd, _ := sendSCSICmd(t, c, uint32(200+id), 1, 4096, []byte{0x28, 0, 0, 0, 0, 0, 0, 0, 2, 0})
			if st != scsiStatusGood || !bytes.Equal(rd, rawISO[:4096]) {
				t.Errorf("client %d READ(10) mismatch: status=0x%02x len=%d", id, st, len(rd))
			}
		}(i)
	}
	wg.Wait()

	// Logout
	var loBHS [bhsSize]byte
	loBHS[0] = opLogoutReq | 0x40
	loBHS[1] = flagFinal
	binary.BigEndian.PutUint32(loBHS[16:20], 300)
	binary.BigEndian.PutUint32(loBHS[24:28], 10)
	if err := writePDU(conn, &loBHS, nil); err != nil {
		t.Fatalf("write logout: %v", err)
	}
	loResp, err := readPDU(conn)
	if err != nil || loResp.opcode() != opLogoutResp || loResp.bhs[2] != 0 {
		t.Fatalf("logout resp unexpected: resp=%+v err=%v", loResp, err)
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
