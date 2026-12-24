package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func buildMockTeraByteArchive(t *testing.T, elfPayload []byte) []byte {
	t.Helper()

	// Build inner x64-bin.zip containing x64/imagel64.
	var innerBuf bytes.Buffer
	innerZW := zip.NewWriter(&innerBuf)
	f, err := innerZW.Create("x64/imagel64")
	if err != nil {
		t.Fatalf("create inner zip entry: %v", err)
	}
	if _, err := f.Write(elfPayload); err != nil {
		t.Fatalf("write inner zip entry: %v", err)
	}
	if err := innerZW.Close(); err != nil {
		t.Fatalf("close inner zip: %v", err)
	}

	// Build outer ifl_en_trial_x64.zip with stored x64-bin.zip + dummy large file.
	var outerBuf bytes.Buffer
	outerZW := zip.NewWriter(&outerBuf)
	hdr := &zip.FileHeader{
		Name:   "x64-bin.zip",
		Method: zip.Store,
	}
	w, err := outerZW.CreateHeader(hdr)
	if err != nil {
		t.Fatalf("create outer x64-bin.zip: %v", err)
	}
	if _, err := w.Write(innerBuf.Bytes()); err != nil {
		t.Fatalf("write outer x64-bin.zip: %v", err)
	}
	dummy, err := outerZW.Create("iflnet.iso")
	if err != nil {
		t.Fatalf("create dummy iso: %v", err)
	}
	_, _ = dummy.Write(bytes.Repeat([]byte("A"), 4096))
	if err := outerZW.Close(); err != nil {
		t.Fatalf("close outer zip: %v", err)
	}
	return outerBuf.Bytes()
}

func TestDownloadTeraByteImagelRangeAndFallback(t *testing.T) {
	elfPayload := append([]byte{0x7f, 'E', 'L', 'F'}, bytes.Repeat([]byte{0x90}, 256)...)
	archive := buildMockTeraByteArchive(t, elfPayload)

	// 1. Server with HTTP Range support + Cloudflare-like WAF rejecting Go-http-client UA with 403.
	rangeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); ua == "" || strings.Contains(ua, "Go-http-client") {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "ifl_en_trial_x64.zip", time.Unix(1700000000, 0), bytes.NewReader(archive))
	}))
	defer rangeSrv.Close()

	dest1 := filepath.Join(t.TempDir(), "custom", "plugins", "imagel64")
	res1, err := DownloadTeraByteImagel(context.Background(), rangeSrv.Client(), rangeSrv.URL+"/ifl_en_trial_x64.zip", dest1)
	if err != nil {
		t.Fatalf("Range download failed: %v", err)
	}
	if !res1.UsedRange {
		t.Errorf("expected UsedRange=true for Range-capable origin")
	}
	if res1.SizeBytes != int64(len(elfPayload)) {
		t.Errorf("SizeBytes = %d, want %d", res1.SizeBytes, len(elfPayload))
	}
	if !strings.Contains(res1.SourceEntry, "x64/imagel64") {
		t.Errorf("SourceEntry = %q, want x64/imagel64", res1.SourceEntry)
	}
	got1, err := os.ReadFile(dest1)
	if err != nil || !bytes.Equal(got1, elfPayload) {
		t.Fatalf("extracted binary mismatch (err=%v, len=%d)", err, len(got1))
	}

	// 2. Server without Range support (full-download fallback).
	noRangeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(archive)
		}
	}))
	defer noRangeSrv.Close()

	dest2 := filepath.Join(t.TempDir(), "custom", "plugins", "imagel64")
	res2, err := DownloadTeraByteImagel(context.Background(), noRangeSrv.Client(), noRangeSrv.URL+"/ifl_en_trial_x64.zip", dest2)
	if err != nil {
		t.Fatalf("Fallback download failed: %v", err)
	}
	if res2.UsedRange {
		t.Errorf("expected UsedRange=false when origin lacks Accept-Ranges")
	}
	got2, err := os.ReadFile(dest2)
	if err != nil || !bytes.Equal(got2, elfPayload) {
		t.Fatalf("fallback binary mismatch (err=%v, len=%d)", err, len(got2))
	}
}

func TestHandleDownloadTeraBytePluginEndpoint(t *testing.T) {
	elfPayload := append([]byte{0x7f, 'E', 'L', 'F'}, bytes.Repeat([]byte{0xCC}, 512)...)
	archive := buildMockTeraByteArchive(t, elfPayload)

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "ifl_en_trial_x64.zip", time.Unix(1700000000, 0), bytes.NewReader(archive))
	}))
	defer origin.Close()

	rootDir := t.TempDir()
	scanner := NewScanner(rootDir)
	q := NewQueueManager(QueueOptions{Scanner: scanner})
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	h.terabyteDownloadURL = origin.URL + "/ifl_en_trial_x64.zip"
	h.terabyteHTTPClient = origin.Client()
	// Unauthenticated POST must be rejected with 401.
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodPost, contract.RoutePluginsDownloadTeraByte, nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated POST, got %d", unauthRec.Code)
	}
	h.auth = nil

	// Before download, TeraByte plugin must be unavailable.
	for _, pl := range scanner.ScanPlugins() {
		if pl.Engine == contract.EngineTeraByte && pl.Available {
			t.Fatalf("expected TeraByte plugin unavailable before download")
		}
	}

	req := httptest.NewRequest(http.MethodPost, contract.RoutePluginsDownloadTeraByte, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s = %d, body=%s", contract.RoutePluginsDownloadTeraByte, rec.Code, rec.Body.String())
	}

	var res TeraByteDownloadResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !res.OK || res.BinaryPath != contract.TeraBytePluginRelPath {
		t.Fatalf("unexpected response: %+v", res)
	}

	// Verify file exists at custom/plugins/imagel64 and ScanPlugins reports Available=true.
	savedPath := filepath.Join(rootDir, "data", "custom", "plugins", "imagel64")
	if _, err := os.Stat(savedPath); err != nil {
		t.Fatalf("expected saved plugin at %s: %v", savedPath, err)
	}
	foundReady := false
	for _, pl := range scanner.ScanPlugins() {
		if pl.Engine == contract.EngineTeraByte && pl.Available {
			foundReady = true
		}
	}
	if !foundReady {
		t.Fatalf("expected TeraByte plugin Available=true after download")
	}
}

func TestHandleImportTeraBytePluginEndpoint(t *testing.T) {
	elfPayload := append([]byte{0x7f, 'E', 'L', 'F'}, bytes.Repeat([]byte{0x90}, 256)...)
	archive := buildMockTeraByteArchive(t, elfPayload)

	makeUpload := func(filename string, content []byte) *http.Request {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := fw.Write(content); err != nil {
			t.Fatalf("write upload: %v", err)
		}
		if err := mw.Close(); err != nil {
			t.Fatalf("close multipart: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, contract.RoutePluginsImportTeraByte, &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		return req
	}

	rootDir := t.TempDir()
	scanner := NewScanner(rootDir)
	q := NewQueueManager(QueueOptions{Scanner: scanner})
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	h.auth = nil

	// 1. Nested zip upload
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, makeUpload("ifl_en_trial_x64.zip", archive))
	if rec1.Code != http.StatusOK {
		t.Fatalf("zip import failed: %d %s", rec1.Code, rec1.Body.String())
	}
	dest := filepath.Join(rootDir, filepath.FromSlash(contract.TeraBytePluginRelPath))
	if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, elfPayload) {
		t.Fatalf("zip import binary mismatch (err=%v, len=%d)", err, len(got))
	}

	// 2. Raw ELF upload
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, makeUpload("imagel", elfPayload))
	if rec2.Code != http.StatusOK {
		t.Fatalf("raw ELF import failed: %d %s", rec2.Code, rec2.Body.String())
	}

	// 3. Invalid file rejected
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, makeUpload("bad.txt", []byte("not-a-zip-or-elf")))
	if rec3.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid file, got %d", rec3.Code)
	}
}
