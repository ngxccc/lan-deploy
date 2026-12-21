package winagent

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func TestCollectAndUploadSingleFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "report.txt")
	if err := os.WriteFile(target, []byte("single-file-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	var gotFilename, gotToken, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get(contract.HeaderAgentToken)
		gotFilename = r.URL.Query().Get("filename")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"count":1}`))
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	count, totalBytes, err := collectAndUploadFiles(
		context.Background(),
		srv.Client(),
		srv.URL,
		"tok-123",
		"aa:bb:cc:dd:ee:01",
		"PC-01",
		&contract.WinAgentCollectPayload{Paths: []string{target}, Label: "Logs"},
		&logBuf,
	)
	if err != nil {
		t.Fatalf("collectAndUploadFiles failed: %v", err)
	}
	if count != 1 || totalBytes != int64(len("single-file-payload")) {
		t.Fatalf("unexpected stats: count=%d total=%d", count, totalBytes)
	}
	if gotToken != "tok-123" || gotFilename != "report.txt" || gotBody != "single-file-payload" {
		t.Fatalf("unexpected upload: token=%q filename=%q body=%q", gotToken, gotFilename, gotBody)
	}
}

func TestCollectAndUploadDirectoryZipped(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "one.txt"), []byte("one"), 0o644)
	_ = os.WriteFile(filepath.Join(sub, "two.txt"), []byte("two"), 0o644)

	var gotFilename string
	var gotZip []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotFilename = r.URL.Query().Get("filename")
		gotZip, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"count":1}`))
	}))
	defer srv.Close()

	count, _, err := collectAndUploadFiles(
		context.Background(),
		srv.Client(),
		srv.URL,
		"tok-123",
		"aa:bb:cc:dd:ee:02",
		"PC-02",
		&contract.WinAgentCollectPayload{Paths: []string{dir}, Label: "BaiThi"},
		io.Discard,
	)
	if err != nil {
		t.Fatalf("collectAndUploadFiles dir failed: %v", err)
	}
	if count != 2 {
		t.Fatalf("expected 2 files collected, got %d", count)
	}
	if !strings.HasSuffix(gotFilename, ".zip") {
		t.Fatalf("expected .zip filename, got %q", gotFilename)
	}
	zr, err := zip.NewReader(bytes.NewReader(gotZip), int64(len(gotZip)))
	if err != nil {
		t.Fatalf("invalid zip payload: %v", err)
	}
	if len(zr.File) != 2 {
		t.Fatalf("expected 2 entries in zip, got %d", len(zr.File))
	}
}

func TestCollectAndUploadEnforcesMaxFiles(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "1.txt"), []byte("1"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "2.txt"), []byte("2"), 0o644)

	_, _, err := collectAndUploadFiles(
		context.Background(),
		http.DefaultClient,
		"http://127.0.0.1:1",
		"tok",
		"id",
		"PC",
		&contract.WinAgentCollectPayload{Paths: []string{dir}, MaxFiles: 1},
		io.Discard,
	)
	if err == nil || !strings.Contains(err.Error(), "giới hạn 1 tệp") {
		t.Fatalf("expected maxFiles limit error, got %v", err)
	}
}
