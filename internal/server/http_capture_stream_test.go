package server

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestCaptureStreamUploadAndSHA256(t *testing.T) {
	scanner := NewScanner(t.TempDir())
	h := NewHTTPHandler(nil, scanner, HTTPOptions{})
	defer h.Close()

	payload := make([]byte, 256*1024+13)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	wantSum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(wantSum[:])

	cases := []struct {
		name      string
		filename  string
		skipHash  bool
		expectSHA string
	}{
		{name: "WIMWithSHA", filename: "win11-golden.wim", expectSHA: wantSHA},
		{name: "ESDWithSHA", filename: "lab.esd", expectSHA: wantSHA},
		{name: "TBIWithSHA", filename: "disk0.tbi", expectSHA: wantSHA},
		{name: "ImgZstWithSHA", filename: "win11.img.zst", expectSHA: wantSHA},
		{name: "PartcloneWithSHA", filename: "sda2.partclone", expectSHA: wantSHA},
		{name: "SkipChecksumHeader", filename: "fast.wim", skipHash: true, expectSHA: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/captures/stream?name="+tc.filename, bytes.NewReader(payload))
			if tc.skipHash {
				req.Header.Set("X-Checksum-Skip", "1")
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d, want 200; body=%s", rec.Code, rec.Body.String())
			}

			var resp captureStreamResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode json: %v (body=%s)", err, rec.Body.String())
			}
			if resp.Name != tc.filename {
				t.Fatalf("name=%q, want %q", resp.Name, tc.filename)
			}
			if resp.SizeBytes != int64(len(payload)) {
				t.Fatalf("size_bytes=%d, want %d", resp.SizeBytes, len(payload))
			}
			if resp.SHA256 != tc.expectSHA {
				t.Fatalf("sha256=%q, want %q", resp.SHA256, tc.expectSHA)
			}

			onDisk, err := os.ReadFile(filepath.Join(scanner.CapturesDir(), tc.filename))
			if err != nil {
				t.Fatalf("read captured file: %v", err)
			}
			if !bytes.Equal(onDisk, payload) {
				t.Fatalf("captured file contents mismatch")
			}
		})
	}
}

func TestCaptureStreamPathTraversalAndValidation(t *testing.T) {
	scanner := NewScanner(t.TempDir())
	h := NewHTTPHandler(nil, scanner, HTTPOptions{})
	defer h.Close()

	badNames := []string{
		"",
		"../evil.wim",
		`..\evil.wim`,
		"sub/evil.wim",
		"evil..wim",
		".wim",
		"payload.exe",
		"notes.txt",
		"script.img.gz",
	}
	for _, name := range badNames {
		req := httptest.NewRequest(http.MethodPost, "/api/captures/stream?name="+name, bytes.NewReader([]byte("x")))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("name=%q: status=%d, want 400; body=%s", name, rec.Code, rec.Body.String())
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/captures/stream?name=valid.wim", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status=%d, want 405", rec.Code)
	}
}

func TestCaptureStreamConcurrencyLimit(t *testing.T) {
	scanner := NewScanner(t.TempDir())
	h := NewHTTPHandler(nil, scanner, HTTPOptions{})
	defer h.Close()

	pr1, pw1 := io.Pipe()
	pr2, pw2 := io.Pipe()
	started1 := make(chan struct{})
	started2 := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	startUpload := func(filename string, pr *io.PipeReader, started chan struct{}) {
		defer wg.Done()
		req := httptest.NewRequest(http.MethodPost, "/api/captures/stream?name="+filename, pr)
		rec := httptest.NewRecorder()
		close(started)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("upload %s failed: status=%d body=%s", filename, rec.Code, rec.Body.String())
		}
	}

	go startUpload("slot1.wim", pr1, started1)
	go startUpload("slot2.wim", pr2, started2)
	<-started1
	<-started2

	// Wait until both slots in the semaphore are actually acquired by handlers.
	for len(captureStreamSem) < captureStreamMaxActive {
		// spin yield
	}

	req3 := httptest.NewRequest(http.MethodPost, "/api/captures/stream?name=slot3.wim", bytes.NewReader([]byte("overflow")))
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusTooManyRequests && rec3.Code != http.StatusServiceUnavailable {
		t.Fatalf("3rd concurrent upload status=%d, want 429 or 503; body=%s", rec3.Code, rec3.Body.String())
	}

	_, _ = pw1.Write([]byte("one"))
	_ = pw1.Close()
	_, _ = pw2.Write([]byte("two"))
	_ = pw2.Close()
	wg.Wait()
}

func TestCaptureStreamRollingDeadlineReleasesSemaphore(t *testing.T) {
	origTimeout := captureStreamReadTimeout
	captureStreamReadTimeout = 150 * time.Millisecond
	t.Cleanup(func() { captureStreamReadTimeout = origTimeout })

	scanner := NewScanner(t.TempDir())
	h := NewHTTPHandler(nil, scanner, HTTPOptions{})
	defer h.Close()

	srv := httptest.NewServer(h)
	defer srv.Close()

	// Connect with a raw TCP socket and send headers for a chunked upload, then stall without sending body bytes.
	addr := srv.Listener.Addr().String()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial test server: %v", err)
	}
	defer func() { _ = conn.Close() }()

	reqText := "POST /api/captures/stream?name=stalled.wim HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Transfer-Encoding: chunked\r\n\r\n"
	if _, err := conn.Write([]byte(reqText)); err != nil {
		t.Fatalf("write request headers: %v", err)
	}

	// Wait for the server to hit the rolling read deadline and respond/close.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.ReadAll(conn)

	// Semaphore must be completely free after the stalled stream times out.
	deadline := time.Now().Add(500 * time.Millisecond)
	for len(captureStreamSem) > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := len(captureStreamSem); got != 0 {
		t.Fatalf("captureStreamSem leaked %d slots after stalled upload deadline", got)
	}

	// A subsequent healthy upload must succeed cleanly.
	resp, err := http.Post(srv.URL+"/api/captures/stream?name=ok.wim", "application/octet-stream", bytes.NewReader([]byte("healthy")))
	if err != nil {
		t.Fatalf("subsequent upload failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("subsequent upload status=%d, want 200; body=%s", resp.StatusCode, string(body))
	}
}
