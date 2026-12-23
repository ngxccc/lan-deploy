package agent

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

func TestBuildPartcloneStreamCaptureCommand(t *testing.T) {
	var sink bytes.Buffer
	spec, err := BuildPartcloneStreamCaptureCommand("/dev/sda3", "lab.img.zst", "fast", 2*1024*1024*1024, &sink)
	if err != nil {
		t.Fatalf("BuildPartcloneStreamCaptureCommand(.img.zst): %v", err)
	}
	if spec.Name != "zstd" || spec.StdoutWriter != &sink {
		t.Fatalf("unexpected zstd stage: %+v", spec)
	}
	if spec.PipeFrom == nil || spec.PipeFrom.Name != "partclone.ntfs" {
		t.Fatalf("expected partclone.ntfs upstream stage, got %+v", spec.PipeFrom)
	}
	joined := strings.Join(spec.Args, " ")
	if !strings.Contains(joined, "-c") || !strings.Contains(joined, "-T1") {
		t.Fatalf("expected -c and RAM-capped -T1 in zstd args, got %q", joined)
	}

	rawSpec, err := BuildPartcloneStreamCaptureCommand("/dev/sda3", "lab.partclone", "fast", 0, &sink)
	if err != nil {
		t.Fatalf("BuildPartcloneStreamCaptureCommand(.partclone): %v", err)
	}
	if rawSpec.Name != "partclone.ntfs" || rawSpec.PipeFrom != nil || rawSpec.StdoutWriter != &sink {
		t.Fatalf("unexpected raw partclone spec: %+v", rawSpec)
	}
}

type streamCaptureMockHost struct {
	smbMountCalled int32
	streamPayload  []byte
}

func (m *streamCaptureMockHost) Run(ctx context.Context, spec deploy.CommandSpec) ([]byte, error) {
	return nil, nil
}

func (m *streamCaptureMockHost) RunStream(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
	if spec.StdoutWriter != nil {
		if _, err := spec.StdoutWriter.Write(m.streamPayload); err != nil {
			return err
		}
	}
	if onLine != nil {
		onLine("Elapsed: 00:00:01, Remaining: 00:00:00, Completed: 100.00%, 250.00MB/min")
	}
	return nil
}

func (m *streamCaptureMockHost) MountSMBRW(ctx context.Context, url, user, pass, mountPoint string) (func(), error) {
	atomic.AddInt32(&m.smbMountCalled, 1)
	return func() {}, nil
}

func (m *streamCaptureMockHost) MountSMB(ctx context.Context, url, user, pass, mountPoint string) (func(), error) {
	return func() {}, nil
}

func (m *streamCaptureMockHost) ProbeHardware(serverHost string) contract.ClientRegistration {
	return contract.ClientRegistration{Mode: contract.AgentModeCapture}
}
func (m *streamCaptureMockHost) FreeBytesAt(path string) uint64 { return 0 }
func (m *streamCaptureMockHost) MountNTFS(ctx context.Context, device, mountPoint string) (func(), error) {
	return func() {}, nil
}

func (m *streamCaptureMockHost) MountFAT(ctx context.Context, device, mountPoint string) (func(), error) {
	return func() {}, nil
}

func (m *streamCaptureMockHost) PowerAction(ctx context.Context, action contract.PostAction) error {
	return nil
}

func TestExecuteCapturePartcloneHTTPStream(t *testing.T) {
	wantBody := []byte("PARTCLONE-ZSTD-STREAM-BYTES")
	var gotBody []byte
	var gotSkipHeader string
	var gotQueryName string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/captures/stream":
			gotSkipHeader = r.Header.Get("X-Checksum-Skip")
			gotQueryName = r.URL.Query().Get("name")
			var err error
			gotBody, err = io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"win10.img.zst","size_bytes":27}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/clients/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ts.Close()

	mockHost := &streamCaptureMockHost{streamPayload: wantBody}
	runner, err := NewRunner(RunnerConfig{
		ServerURL: ts.URL,
		WorkDir:   t.TempDir(),
		Mode:      contract.AgentModeCapture,
	}, mockHost, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	// Provide dryRun-like partition discovery by testing executePartcloneHTTPStream directly.
	err = runner.executePartcloneHTTPStream(
		context.Background(),
		"client-1",
		contract.ClientRegistration{RAMBytes: 2 * 1024 * 1024 * 1024},
		&contract.CaptureTask{
			TaskID:          "cap-stream-1",
			Engine:          contract.EnginePartclone,
			OutputName:      "win10.img.zst",
			Compression:     "fast",
			StreamUploadURL: ts.URL + "/api/captures/stream?name=win10.img.zst",
		},
		LinuxPartitionCandidate{Path: "/dev/sda3", FSType: "ntfs", Label: "Windows", HasKernel: true},
		func(float64, string) {},
	)
	if err != nil {
		t.Fatalf("executePartcloneHTTPStream failed: %v", err)
	}
	if atomic.LoadInt32(&mockHost.smbMountCalled) != 0 {
		t.Fatal("expected HTTP streaming capture to bypass MountSMBRW completely")
	}
	if gotSkipHeader != "1" {
		t.Fatalf("expected X-Checksum-Skip: 1, got %q", gotSkipHeader)
	}
	if gotQueryName != "win10.img.zst" {
		t.Fatalf("expected name=win10.img.zst, got %q", gotQueryName)
	}
	if !bytes.Equal(gotBody, wantBody) {
		t.Fatalf("uploaded body = %q, want %q", string(gotBody), string(wantBody))
	}
}
