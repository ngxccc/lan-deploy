package server

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/iso9660"
)

func buildMockELF(class byte, fill byte, size int) []byte {
	b := make([]byte, size)
	copy(b[:4], []byte{0x7f, 'E', 'L', 'F'})
	b[4] = class // 1 = ELF32 (386), 2 = ELF64 (amd64)
	for i := 5; i < size; i++ {
		b[i] = fill
	}
	return b
}

func buildMockNewcCPIO(files map[string][]byte) []byte {
	var buf bytes.Buffer
	writeEntry := func(name string, content []byte) {
		nameBytes := append([]byte(name), 0)
		hdr := fmt.Sprintf("070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
			1, 0o100755, 0, 0, 1, 0, len(content), 0, 0, 0, 0, len(nameBytes), 0)
		buf.WriteString(hdr)
		buf.Write(nameBytes)
		for buf.Len()%4 != 0 {
			buf.WriteByte(0)
		}
		buf.Write(content)
		for buf.Len()%4 != 0 {
			buf.WriteByte(0)
		}
	}
	for name, content := range files {
		writeEntry(name, content)
	}
	writeEntry("TRAILER!!!", nil)
	return buf.Bytes()
}

// buildMockIFL32Archive creates a synthetic ifl_en_trial.zip containing iflnet.iso -> INITRMFS.GZ -> tbu/imagel.
func buildMockIFL32Archive(t *testing.T, elf32 []byte) []byte {
	t.Helper()

	cpioBytes := buildMockNewcCPIO(map[string][]byte{
		"etc/version":      []byte("4.13\n"),
		"lib/ld-2.31.so":   []byte("mock-ld-2.31"),
		"lib/libc-2.31.so": []byte("mock-libc-2.31"),
		"tbu/imagel":       elf32,
	})
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(cpioBytes); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	initrdBytes := gzBuf.Bytes()

	// Construct minimal valid ISO9660 image:
	// Sector 16: Primary Volume Descriptor
	// Sector 17: Root Directory (contains INITRMFS.GZ;1 pointing to sector 18)
	// Sector 18+: INITRMFS.GZ payload
	initrdSectors := (len(initrdBytes) + iso9660.SectorSize - 1) / iso9660.SectorSize
	iso := make([]byte, (18+initrdSectors)*iso9660.SectorSize)

	// PVD at sector 16
	pvd := iso[16*iso9660.SectorSize : 17*iso9660.SectorSize]
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	// Root directory record at offset 156 (34 bytes)
	pvd[156] = 34
	binary.LittleEndian.PutUint32(pvd[156+2:156+6], 17)
	binary.LittleEndian.PutUint32(pvd[156+10:156+14], iso9660.SectorSize)
	pvd[156+25] = 0x02 // directory flag
	pvd[156+32] = 1
	pvd[156+33] = 0x00

	// Root directory at sector 17
	rootDir := iso[17*iso9660.SectorSize : 18*iso9660.SectorSize]
	entryName := "INITRMFS.GZ;1"
	recLen := 33 + len(entryName)
	if recLen%2 != 0 {
		recLen++
	}
	rootDir[0] = byte(recLen)
	binary.LittleEndian.PutUint32(rootDir[2:6], 18)
	binary.LittleEndian.PutUint32(rootDir[10:14], uint32(len(initrdBytes)))
	rootDir[25] = 0x00 // regular file
	rootDir[32] = byte(len(entryName))
	copy(rootDir[33:33+len(entryName)], entryName)

	// INITRMFS.GZ at sector 18
	copy(iso[18*iso9660.SectorSize:], initrdBytes)

	// Wrap iflnet.iso inside outer zip (ifl_en_trial.zip)
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, err := zw.Create("iflnet.iso")
	if err != nil {
		t.Fatalf("create iflnet.iso entry: %v", err)
	}
	if _, err := fw.Write(iso); err != nil {
		t.Fatalf("write iflnet.iso entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close outer zip: %v", err)
	}
	return zipBuf.Bytes()
}

func TestImportTeraByteImagelDual_SideBySide64And32(t *testing.T) {
	elf64 := buildMockELF(2, 0x64, 512)
	elf32 := buildMockELF(1, 0x32, 384)
	zip64 := buildMockTeraByteArchive(t, elf64)
	zip32 := buildMockIFL32Archive(t, elf32)

	rootDir := t.TempDir()
	scanner := NewScanner(rootDir)
	q := NewQueueManager(QueueOptions{Scanner: scanner})
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	h.auth = nil

	upload := func(filename string, payload []byte) contract.TeraByteDownloadResponse {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := fw.Write(payload); err != nil {
			t.Fatalf("write payload: %v", err)
		}
		if err := mw.Close(); err != nil {
			t.Fatalf("close multipart: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, contract.RoutePluginsImportTeraByte, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("import %s failed: %d %s", filename, rec.Code, rec.Body.String())
		}
		var res contract.TeraByteDownloadResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		return res
	}

	// 1. Import 64-bit zip -> custom/plugins/imagel64
	res64 := upload("ifl_en_trial_x64.zip", zip64)
	if res64.BinaryPath != contract.TeraBytePluginRelPath || res64.Arch != "amd64" {
		t.Fatalf("unexpected 64-bit import result: %+v", res64)
	}

	// 2. Import 32-bit ifl_en_trial.zip (iflnet.iso -> INITRMFS.GZ -> tbu/imagel) -> custom/plugins/imagel32
	res32 := upload("ifl_en_trial.zip", zip32)
	if res32.BinaryPath != contract.TeraBytePlugin32RelPath || res32.Arch != "386" {
		t.Fatalf("unexpected 32-bit import result: %+v", res32)
	}
	if !strings.Contains(res32.SourceEntry, "iflnet.iso") || !strings.Contains(res32.SourceEntry, "tbu/imagel") {
		t.Fatalf("expected iflnet.iso -> INITRMFS.GZ -> tbu/imagel source entry, got %q", res32.SourceEntry)
	}

	// 3. Verify BOTH binaries exist intact side-by-side
	got64, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePluginRelPath)))
	if err != nil || !bytes.Equal(got64, elf64) {
		t.Fatalf("64-bit binary missing or overwritten after 32-bit import (err=%v)", err)
	}
	got32, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePlugin32RelPath)))
	if err != nil || !bytes.Equal(got32, elf32) {
		t.Fatalf("32-bit binary mismatch (err=%v)", err)
	}
	libsPath := filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePlugin32LibsRelPath))
	if info, err := os.Stat(libsPath); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty %s extracted alongside imagel32 (err=%v)", contract.TeraBytePlugin32LibsRelPath, err)
	}

	// 4. Verify ScanPlugins reports both 64-bit and 32-bit available
	plugins := scanner.ScanPlugins()
	var tb *contract.PluginStatus
	for i := range plugins {
		if plugins[i].Engine == contract.EngineTeraByte {
			tb = &plugins[i]
			break
		}
	}
	if tb == nil || !tb.Available || !strings.Contains(tb.Notes, "32-bit") {
		t.Fatalf("unexpected TeraByte PluginStatus: %+v", tb)
	}
}

func TestDownloadTeraByteImagelDual_AndCPUAVXFallback(t *testing.T) {
	elf64 := buildMockELF(2, 0x64, 512)
	elf32 := buildMockELF(1, 0x32, 384)
	zip64 := buildMockTeraByteArchive(t, elf64)
	zip32 := buildMockIFL32Archive(t, elf32)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ifl_en_trial_x64.zip":
			http.ServeContent(w, r, "ifl_en_trial_x64.zip", time.Time{}, bytes.NewReader(zip64))
		case "/ifl_en_trial.zip":
			http.ServeContent(w, r, "ifl_en_trial.zip", time.Time{}, bytes.NewReader(zip32))
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()

	rootDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootDir, "data", "images"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "data", "images", "WIN10.TBI"), []byte("tbi"), 0o644); err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(rootDir)
	cfgStore := NewConfigStore(contract.DHCPModeStandalone, contract.DeployConfig{
		ImageName:      "WIN10.TBI",
		Engine:         contract.EngineTeraByte,
		LayoutMode:     contract.LayoutSplitCD,
		CSizeGB:        100,
		MaxConcurrency: 4,
		AutoApprove:    true,
	}, nil)
	q := NewQueueManager(QueueOptions{Scanner: scanner, ConfigStore: cfgStore})
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	h.auth = nil
	h.terabyteDownloadURL = origin.URL + "/ifl_en_trial_x64.zip"
	h.terabyteDownload32URL = origin.URL + "/ifl_en_trial.zip"
	h.terabyteHTTPClient = origin.Client()

	// Trigger dual auto-download
	req := httptest.NewRequest(http.MethodPost, contract.RoutePluginsDownloadTeraByte, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dual download failed: %d %s", rec.Code, rec.Body.String())
	}
	var dlRes contract.TeraByteDownloadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &dlRes); err != nil {
		t.Fatalf("unmarshal download response: %v", err)
	}
	if !dlRes.OK || dlRes.BinaryPath != contract.TeraBytePluginRelPath || dlRes.FallbackBinaryPath != contract.TeraBytePlugin32RelPath {
		t.Fatalf("expected both 64-bit and 32-bit binaries downloaded, got %+v", dlRes)
	}

	// Register legacy non-AVX client (e.g. HP Compaq Elite 8300 / Pentium G2030) and modern AVX client
	noAVX := false
	hasAVX := true
	legacyClient := q.RegisterClient(contract.ClientRegistration{
		MAC:       "88:51:fb:63:f5:fb",
		IP:        "192.168.102.121",
		Model:     "HP Compaq Elite 8300 SFF",
		CPUModel:  "Intel(R) Pentium(R) CPU G2030 @ 3.00GHz",
		CPUHasAVX: &noAVX,
		Firmware:  contract.FirmwareLegacy,
		Arch:      "amd64",
		Disks:     []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 320 << 30}},
	})
	modernClient := q.RegisterClient(contract.ClientRegistration{
		MAC:       "aa:bb:cc:dd:ee:01",
		IP:        "192.168.102.122",
		Model:     "FPT Elead",
		CPUModel:  "Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz",
		CPUHasAVX: &hasAVX,
		Firmware:  contract.FirmwareUEFI,
		Arch:      "amd64",
		Disks:     []contract.DiskInfo{{Path: "/dev/sda", SizeBytes: 256 << 30}},
	})

	pollLegacy, err := q.PollClient(legacyClient.ID, "http://192.168.102.109:8080")
	if err != nil || pollLegacy.Task == nil {
		t.Fatalf("poll legacy client: err=%v task=%v", err, pollLegacy.Task)
	}
	if pollLegacy.Task.PluginURL != "http://192.168.102.109:8080/plugins/imagel32" {
		t.Fatalf("expected non-AVX client to receive /plugins/imagel32, got %q", pollLegacy.Task.PluginURL)
	}

	pollModern, err := q.PollClient(modernClient.ID, "http://192.168.102.109:8080")
	if err != nil || pollModern.Task == nil {
		t.Fatalf("poll modern client: err=%v task=%v", err, pollModern.Task)
	}
	if pollModern.Task.PluginURL != "http://192.168.102.109:8080/plugins/imagel64" {
		t.Fatalf("expected AVX client to receive /plugins/imagel64, got %q", pollModern.Task.PluginURL)
	}
}

func TestImportTeraByteImagelDual_SingleZipWithBoth64And32(t *testing.T) {
	elf64 := buildMockELF(2, 0x64, 512)
	elf32 := buildMockELF(1, 0x32, 384)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f64, err := zw.Create("x64/imagel64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f64.Write(elf64); err != nil {
		t.Fatal(err)
	}
	f32, err := zw.Create("tbu/imagel")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f32.Write(elf32); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	rootDir := t.TempDir()
	res, err := ImportTeraByteImagelDual(bytes.NewReader(zipBuf.Bytes()), "combined.zip", rootDir)
	if err != nil {
		t.Fatalf("ImportTeraByteImagelDual: %v", err)
	}
	if res.BinaryPath != contract.TeraBytePluginRelPath || res.FallbackBinaryPath != contract.TeraBytePlugin32RelPath {
		t.Fatalf("expected both binaries extracted from single zip, got %+v", res)
	}
	got64, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePluginRelPath)))
	if err != nil || !bytes.Equal(got64, elf64) {
		t.Fatalf("64-bit mismatch: err=%v", err)
	}
	got32, err := os.ReadFile(filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePlugin32RelPath)))
	if err != nil || !bytes.Equal(got32, elf32) {
		t.Fatalf("32-bit mismatch: err=%v", err)
	}
}
