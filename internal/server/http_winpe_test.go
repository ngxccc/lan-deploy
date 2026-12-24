package server

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func buildMinimalTestISO(files map[string][]byte) []byte {
	const sector = 2048
	encodeUCS2BE := func(s string) []byte {
		u16 := utf16.Encode([]rune(s))
		out := make([]byte, len(u16)*2)
		for i, v := range u16 {
			binary.BigEndian.PutUint16(out[2*i:2*i+2], v)
		}
		return out
	}
	makeRec := func(name []byte, lba, size uint32, isDir bool) []byte {
		rl := 33 + len(name)
		if rl%2 == 1 {
			rl++
		}
		rec := make([]byte, rl)
		rec[0] = byte(rl)
		binary.LittleEndian.PutUint32(rec[2:6], lba)
		binary.LittleEndian.PutUint32(rec[10:14], size)
		if isDir {
			rec[25] = 0x02
		}
		rec[32] = byte(len(name))
		copy(rec[33:], name)
		return rec
	}

	type flatFile struct {
		name string
		data []byte
		lba  uint32
	}
	var list []flatFile
	nextLBA := uint32(20)
	for name, data := range files {
		list = append(list, flatFile{name: name, data: data, lba: nextLBA})
		secs := (uint32(len(data)) + sector - 1) / sector
		if secs == 0 {
			secs = 1
		}
		nextLBA += secs
	}

	img := make([]byte, int(nextLBA)*sector)
	rootLBA := uint32(19)
	writeVD := func(sec int, typ byte, joliet bool) {
		vd := img[sec*sector : (sec+1)*sector]
		vd[0] = typ
		copy(vd[1:6], "CD001")
		vd[6] = 1
		if joliet {
			copy(vd[88:91], []byte("%/E"))
		}
		binary.LittleEndian.PutUint16(vd[128:130], sector)
		rr := makeRec([]byte{0x00}, rootLBA, sector, true)
		copy(vd[156:156+len(rr)], rr)
	}
	writeVD(16, 1, false)
	writeVD(17, 2, true)
	img[18*sector] = 0xFF
	copy(img[18*sector+1:18*sector+6], "CD001")

	var rootBuf bytes.Buffer
	rootBuf.Write(makeRec([]byte{0x00}, rootLBA, sector, true))
	rootBuf.Write(makeRec([]byte{0x01}, rootLBA, sector, true))
	for _, f := range list {
		rootBuf.Write(makeRec(encodeUCS2BE(f.name+";1"), f.lba, uint32(len(f.data)), false))
		copy(img[int(f.lba)*sector:], f.data)
	}
	copy(img[int(rootLBA)*sector:], rootBuf.Bytes())
	return img
}

func TestHTTPWinPEUEFIHandoffAndWimbootStreaming(t *testing.T) {
	rootDir := t.TempDir()
	winpeDir := filepath.Join(rootDir, "data", "custom", "winpe")
	bootDir := filepath.Join(rootDir, "bootassets")
	if err := os.MkdirAll(winpeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bootDir, 0o755); err != nil {
		t.Fatal(err)
	}

	snponlyBytes := []byte("FAKE-SNPONLY-EFI-BINARY")
	if err := os.MkdirAll(filepath.Join(bootDir, "pxe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootDir, "pxe", "ipxe.efi"), snponlyBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	isoBytes := buildMinimalTestISO(map[string][]byte{
		"BCD":        []byte("BCD-CONTENT-123"),
		"boot.sdi":   []byte("SDI-CONTENT-456"),
		"W11x64.wim": []byte("WIM-CONTENT-7890"),
	})
	if err := os.WriteFile(filepath.Join(winpeDir, "anhdv-boot-free-27.1.0.iso"), isoBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(rootDir)
	h := NewHTTPHandler(NewQueueManager(QueueOptions{}), scanner, HTTPOptions{
		ServerIP: "192.168.50.1",
		HTTPPort: 8080,
		IPXEGenerator: func() string {
			return "#!ipxe\n:normal-menu\n"
		},
	})
	defer h.Close()

	// 1. GRUB2 UEFI chainloads /boot/winpe-uefi/<iso>/ipxe.efi
	req1 := httptest.NewRequest(http.MethodGet, "http://192.168.50.1:8080/boot/winpe-uefi/anhdv-boot-free-27.1.0.iso/ipxe.efi", nil)
	req1.RemoteAddr = "192.168.50.42:50001"
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Body.String() != string(snponlyBytes) {
		t.Fatalf("ipxe.efi fetch failed: code=%d body=%q", rec1.Code, rec1.Body.String())
	}

	// 2. ipxe.efi from same client IP fetches /boot/boot.ipxe -> auto-boots selected WinPE ISO
	req2 := httptest.NewRequest(http.MethodGet, "http://192.168.50.1:8080/boot/boot.ipxe", nil)
	req2.RemoteAddr = "192.168.50.42:50002"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("boot.ipxe status = %d, want 200", rec2.Code)
	}
	if !strings.Contains(rec2.Body.String(), "/boot/winpe-iso/anhdv-boot-free-27.1.0.iso/boot.ipxe?platform=${platform}") {
		t.Fatalf("expected auto-boot WinPE script, got:\n%s", rec2.Body.String())
	}

	// 3. Subsequent /boot/boot.ipxe returns normal menu (pending state consumed)
	req3 := httptest.NewRequest(http.MethodGet, "http://192.168.50.1:8080/boot/boot.ipxe", nil)
	req3.RemoteAddr = "192.168.50.42:50003"
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if !strings.Contains(rec3.Body.String(), ":normal-menu") {
		t.Fatalf("expected normal menu after pending entry consumed, got:\n%s", rec3.Body.String())
	}

	// 4. Per-ISO wimboot script endpoint
	req4 := httptest.NewRequest(http.MethodGet, "http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot-free-27.1.0.iso/boot.ipxe?platform=efi", nil)
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("winpe-iso boot.ipxe status = %d", rec4.Code)
	}
	body4 := rec4.Body.String()
	for _, want := range []string{
		"kernel http://192.168.50.1:8080/boot/assets/pxe/wimboot",
		"initrd --name BCD ",
		"initrd --name boot.sdi ",
		"initrd --name W11x64.wim ",
	} {
		if !strings.Contains(body4, want) {
			t.Fatalf("wimboot script missing %q:\n%s", want, body4)
		}
	}

	// 5. Stream file directly from inside ISO (full + HTTP Range)
	req5 := httptest.NewRequest(http.MethodGet, "http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot-free-27.1.0.iso/file?path=w11x64.wim", nil)
	rec5 := httptest.NewRecorder()
	h.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusOK || rec5.Body.String() != "WIM-CONTENT-7890" {
		t.Fatalf("file stream failed: code=%d body=%q", rec5.Code, rec5.Body.String())
	}

	reqRange := httptest.NewRequest(http.MethodGet, "http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot-free-27.1.0.iso/file?path=w11x64.wim", nil)
	reqRange.Header.Set("Range", "bytes=0-3")
	recRange := httptest.NewRecorder()
	h.ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent {
		t.Fatalf("range request status = %d, want 206", recRange.Code)
	}
	partial, _ := io.ReadAll(recRange.Body)
	if string(partial) != "WIM-" {
		t.Fatalf("range body = %q, want WIM-", string(partial))
	}

	// 6. Path traversal rejected
	reqBad := httptest.NewRequest(http.MethodGet, "http://192.168.50.1:8080/boot/winpe-uefi/..%2Fsecret.iso/ipxe.efi", nil)
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code == http.StatusOK {
		t.Fatalf("expected non-200 for traversal, got %d", recBad.Code)
	}
	reqBadFile := httptest.NewRequest(http.MethodGet, "http://192.168.50.1:8080/boot/winpe-iso/anhdv-boot-free-27.1.0.iso/file?path=../../etc/passwd", nil)
	recBadFile := httptest.NewRecorder()
	h.ServeHTTP(recBadFile, reqBadFile)
	if recBadFile.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for inner path traversal, got %d", recBadFile.Code)
	}
}
