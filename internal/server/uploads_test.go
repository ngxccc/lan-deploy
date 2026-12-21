package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
)

func TestUploadStoreSaveListGetDeleteClear(t *testing.T) {
	dir := t.TempDir()
	store := NewUploadStore(dir)

	item, err := store.Save(UploadSaveMeta{
		Filename: "../../secret/BaiThi 01.docx",
		Sender:   "May 05 / Lab A",
		ClientIP: "192.168.1.55",
		Source:   contract.UploadSourceWeb,
		Note:     "Ca 1",
	}, strings.NewReader("hello world content"))
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if item.Filename != "BaiThi 01.docx" {
		t.Fatalf("expected sanitized filename, got %q", item.Filename)
	}
	if item.SizeBytes != int64(len("hello world content")) {
		t.Fatalf("unexpected size: %d", item.SizeBytes)
	}
	if item.SHA256 == "" {
		t.Fatal("expected non-empty SHA256")
	}

	// Reload from disk to verify index persistence.
	reloaded := NewUploadStore(dir)
	items, total := reloaded.List()
	if len(items) != 1 || total != item.SizeBytes {
		t.Fatalf("expected 1 item (%d bytes), got %d (%d bytes)", item.SizeBytes, len(items), total)
	}

	got, path, ok := reloaded.Get(item.ID)
	if !ok || got.ID != item.ID || path == "" {
		t.Fatalf("Get failed: ok=%v path=%q", ok, path)
	}

	if err := reloaded.Delete(item.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if list, _ := reloaded.List(); len(list) != 0 {
		t.Fatalf("expected empty list after delete, got %d", len(list))
	}
}

func TestUploadHTTPMultipartRawArchiveAndPage(t *testing.T) {
	root := t.TempDir()
	cfgStore := NewConfigStore(contract.DHCPModeProxy, contract.DeployConfig{AgentToken: "tok-upload-test"}, nil)
	q := NewQueueManager(QueueOptions{ConfigStore: cfgStore, ServerIP: "127.0.0.1", InterfaceName: "eth0"})
	scanner := NewScanner(root)
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	defer h.Close()

	// 1. GET /upload standalone HTML page
	req := httptest.NewRequest(http.MethodGet, contract.RouteUploadPage, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Gửi file về LAN Deploy Server") {
		t.Fatalf("GET /upload failed: status=%d", rec.Code)
	}

	// 2. POST /api/uploads (multipart with 2 files)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("sender", "May01")
	_ = mw.WriteField("note", "BaiThi")
	p1, _ := mw.CreateFormFile("file", "a.txt")
	_, _ = p1.Write([]byte("alpha"))
	p2, _ := mw.CreateFormFile("file", "b.txt")
	_, _ = p2.Write([]byte("beta-content"))
	_ = mw.Close()

	req = httptest.NewRequest(http.MethodPost, contract.RouteUploads, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST multipart /api/uploads failed: %d %s", rec.Code, rec.Body.String())
	}
	var created contract.UploadCreateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Count != 2 {
		t.Fatalf("unexpected create response: %v %+v", err, created)
	}

	// 3. POST /api/uploads (raw binary)
	req = httptest.NewRequest(http.MethodPost, contract.RouteUploads+"?filename=raw.log&sender=WinPE", strings.NewReader("raw-log-line"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST raw /api/uploads failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. GET /api/uploads (admin loopback)
	req = httptest.NewRequest(http.MethodGet, contract.RouteUploads, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/uploads failed: %d %s", rec.Code, rec.Body.String())
	}
	var listed contract.UploadsListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Items) != 3 {
		t.Fatalf("expected 3 uploaded items, got %d (%v)", len(listed.Items), err)
	}

	// 5. GET /api/uploads/{id} download
	dlID := created.Items[0].ID
	req = httptest.NewRequest(http.MethodGet, contract.RouteUploadsPrefix+"/"+dlID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "alpha" {
		t.Fatalf("download mismatch: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// 6. GET /api/uploads/archive ZIP
	req = httptest.NewRequest(http.MethodGet, contract.RouteUploadsArchive, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET archive failed: %d", rec.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("invalid zip archive: %v", err)
	}
	if len(zr.File) != 3 {
		t.Fatalf("expected 3 files in zip, got %d", len(zr.File))
	}

	// 7. DELETE /api/uploads/{id}
	req = httptest.NewRequest(http.MethodDelete, contract.RouteUploadsPrefix+"/"+dlID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE upload failed: %d", rec.Code)
	}
}

func TestWinAgentCollectDispatchAndUpload(t *testing.T) {
	root := t.TempDir()
	token := "agent-secret-token"
	cfgStore := NewConfigStore(contract.DHCPModeProxy, contract.DeployConfig{AgentToken: token}, nil)
	q := NewQueueManager(QueueOptions{ConfigStore: cfgStore, ServerIP: "127.0.0.1", InterfaceName: "eth0"})
	scanner := NewScanner(root)
	h := NewHTTPHandler(q, scanner, HTTPOptions{ServerIP: "127.0.0.1", HTTPPort: 8080})
	defer h.Close()

	// Register agent
	regBody, _ := json.Marshal(contract.WinAgentRegistration{
		ID:       "aa:bb:cc:dd:ee:01",
		Hostname: "LAB-PC-01",
		IP:       "192.168.1.101",
	})
	req := httptest.NewRequest(http.MethodPost, contract.RouteWinAgentsRegister, bytes.NewReader(regBody))
	req.Header.Set(contract.HeaderAgentToken, token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("register failed: %d %s", rec.Code, rec.Body.String())
	}

	// Dispatch collect_files
	dispBody, _ := json.Marshal(contract.WinAgentDispatchRequest{
		AgentIDs: []string{"aa:bb:cc:dd:ee:01"},
		Action:   contract.WinAgentActionCollectFiles,
		Collect: &contract.WinAgentCollectPayload{
			Paths:     []string{`C:\Users\*\Desktop\BaiThi\*`},
			Label:     "CaThi-1",
			MaxSizeMB: 128,
		},
	})
	req = httptest.NewRequest(http.MethodPost, contract.RouteWinAgentsDispatch, bytes.NewReader(dispBody))
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dispatch failed: %d %s", rec.Code, rec.Body.String())
	}

	// Poll job
	req = httptest.NewRequest(http.MethodGet, contract.RouteWinAgentsPrefix+"/aa:bb:cc:dd:ee:01/poll", nil)
	req.Header.Set(contract.HeaderAgentToken, token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("poll failed: %d %s", rec.Code, rec.Body.String())
	}
	var poll contract.WinAgentPollResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &poll); err != nil {
		t.Fatalf("decode poll: %v", err)
	}
	if poll.Job == nil || poll.Job.Action != contract.WinAgentActionCollectFiles || poll.Job.Collect == nil {
		t.Fatalf("expected collect_files job, got %+v", poll.Job)
	}

	// Unauthorized upload must fail with 401
	req = httptest.NewRequest(http.MethodPost, contract.RouteWinAgentsPrefix+"/aa:bb:cc:dd:ee:01/uploads?filename=test.zip", strings.NewReader("data"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Authorized agent upload succeeds
	req = httptest.NewRequest(http.MethodPost, contract.RouteWinAgentsPrefix+"/aa:bb:cc:dd:ee:01/uploads?filename=LAB-PC-01_CaThi-1.zip&note=CaThi-1", strings.NewReader("zipbytes"))
	req.Header.Set(contract.HeaderAgentToken, token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("agent upload failed: %d %s", rec.Code, rec.Body.String())
	}

	// Verify upload recorded with winagent source and hostname
	items, _ := h.uploads.List()
	if len(items) != 1 {
		t.Fatalf("expected 1 upload, got %d", len(items))
	}
	if items[0].Source != contract.UploadSourceWinAgent || items[0].Hostname != "LAB-PC-01" {
		t.Fatalf("unexpected upload metadata: %+v", items[0])
	}
	_, p, ok := h.uploads.Get(items[0].ID)
	if !ok {
		t.Fatal("expected Get to succeed")
	}
	_ = io.Discard
	_ = p
}
