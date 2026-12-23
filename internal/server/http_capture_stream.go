package server

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	routeCapturesStream    = "/api/captures/stream"
	captureStreamBufSize   = 1 << 20 // 1 MiB buffered disk writer
	captureStreamMaxActive = 2       // protect single HDD from concurrent write thrashing
)

var (
	captureStreamSem         = make(chan struct{}, captureStreamMaxActive)
	captureStreamReadTimeout = 30 * time.Second
	allowedCaptureStreamExt  = []string{".wim", ".esd", ".tbi", ".img.zst", ".partclone"}
)

type captureStreamDeadlineReader struct {
	r       io.Reader
	rc      *http.ResponseController
	timeout time.Duration
}

func (d *captureStreamDeadlineReader) Read(p []byte) (int, error) {
	if d.rc != nil && d.timeout > 0 {
		_ = d.rc.SetReadDeadline(time.Now().Add(d.timeout))
	}
	return d.r.Read(p)
}

type captureStreamResponse struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

func validateCaptureStreamFilename(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("thiếu tham số tên file capture (?name=...)")
	}
	if strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || strings.ContainsRune(name, '\x00') {
		return "", errors.New("tên file capture không hợp lệ (chứa ký tự đường dẫn)")
	}
	if filepath.Base(name) != name || name == "." {
		return "", errors.New("tên file capture không hợp lệ")
	}
	lower := strings.ToLower(name)
	extOK := false
	for _, ext := range allowedCaptureStreamExt {
		if strings.HasSuffix(lower, ext) && len(name) > len(ext) {
			extOK = true
			break
		}
	}
	if !extOK {
		return "", errors.New("định dạng file capture không được hỗ trợ (chỉ chấp nhận .wim, .esd, .tbi, .img.zst, .partclone)")
	}
	return name, nil
}

// handleCaptureStream streams an uploaded image directly to capturesDir via a 1 MiB buffered writer
// with optional incremental SHA-256 verification and atomic rename.
// Concurrent uploads are bounded by a 2-slot semaphore to prevent single-HDD thrashing.
func (h *HTTPHandler) handleCaptureStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "chỉ hỗ trợ POST")
		return
	}

	cleanName, err := validateCaptureStreamFilename(r.URL.Query().Get("name"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if h.scanner == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chưa cấu hình thư mục captures")
		return
	}
	capturesDir := strings.TrimSpace(h.scanner.CapturesDir())
	if capturesDir == "" {
		writeJSONError(w, http.StatusServiceUnavailable, "chưa cấu hình thư mục captures")
		return
	}

	// Non-blocking 2-slot concurrency gate protecting single-HDD throughput.
	select {
	case captureStreamSem <- struct{}{}:
		defer func() { <-captureStreamSem }()
	default:
		writeJSONError(w, http.StatusTooManyRequests, "đã đạt giới hạn 2 luồng upload capture đồng thời, vui lòng thử lại sau")
		return
	}

	if err := os.MkdirAll(capturesDir, 0o755); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "không thể tạo thư mục captures: "+err.Error())
		return
	}

	tmpFile, err := os.CreateTemp(capturesDir, ".capture-stream-*.tmp")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "không thể tạo file tạm capture: "+err.Error())
		return
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	skipChecksum := strings.TrimSpace(r.Header.Get("X-Checksum-Skip")) == "1"
	bw := bufio.NewWriterSize(tmpFile, captureStreamBufSize)
	src := &captureStreamDeadlineReader{
		r:       r.Body,
		rc:      http.NewResponseController(w),
		timeout: captureStreamReadTimeout,
	}

	var (
		written int64
		copyErr error
		shaHex  string
	)
	if skipChecksum {
		written, copyErr = copyWithPool(bw, src)
	} else {
		hasher := sha256.New()
		mw := io.MultiWriter(bw, hasher)
		written, copyErr = copyWithPool(mw, src)
		shaHex = hex.EncodeToString(hasher.Sum(nil))
	}
	if copyErr != nil {
		_ = tmpFile.Close()
		writeJSONError(w, http.StatusInternalServerError, "lỗi ghi luồng dữ liệu capture: "+copyErr.Error())
		return
	}
	if err := bw.Flush(); err != nil {
		_ = tmpFile.Close()
		writeJSONError(w, http.StatusInternalServerError, "lỗi flush dữ liệu capture: "+err.Error())
		return
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		writeJSONError(w, http.StatusInternalServerError, "lỗi sync file capture xuống đĩa: "+err.Error())
		return
	}
	if err := tmpFile.Close(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "lỗi đóng file tạm capture: "+err.Error())
		return
	}

	destPath := filepath.Join(capturesDir, cleanName)
	if err := os.Rename(tmpPath, destPath); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "lỗi đổi tên file capture: "+err.Error())
		return
	}
	cleanupTmp = false

	writeJSON(w, http.StatusOK, captureStreamResponse{
		Name:      cleanName,
		SizeBytes: written,
		SHA256:    shaHex,
	})
}
