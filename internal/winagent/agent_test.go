package winagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestCheckAndSelfUpdateVerifiesSHA256AndSwapsBinary(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "lan-deploy-agent.exe")
	if err := os.WriteFile(exePath, []byte("old-binary-v1"), 0o755); err != nil {
		t.Fatalf("write old binary: %v", err)
	}

	newBytes := []byte("new-binary-v2-payload")
	sum := sha256.Sum256(newBytes)
	newSHA := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case contract.RouteWinRunnerMeta:
			_ = json.NewEncoder(w).Encode(contract.RunnerArtifactMeta{
				Available: true,
				Version:   "v2.0.0",
				SHA256:    newSHA,
			})
		case contract.RouteWinRunnerBinary:
			_, _ = w.Write(newBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	updated, err := CheckAndSelfUpdate(context.Background(), srv.Client(), srv.URL, "tok", exePath)
	if err != nil {
		t.Fatalf("CheckAndSelfUpdate: %v", err)
	}
	if !updated {
		t.Fatalf("expected updated=true when SHA256 differs")
	}

	got, err := os.ReadFile(exePath)
	if err != nil || string(got) != string(newBytes) {
		t.Fatalf("expected exePath to contain new binary, got %q (err=%v)", string(got), err)
	}
	oldGot, err := os.ReadFile(exePath + ".old")
	if err != nil || string(oldGot) != "old-binary-v1" {
		t.Fatalf("expected .old backup to preserve previous binary, got %q (err=%v)", string(oldGot), err)
	}

	// Running CheckAndSelfUpdate again when hashes match should be a no-op.
	updated2, err := CheckAndSelfUpdate(context.Background(), srv.Client(), srv.URL, "tok", exePath)
	if err != nil || updated2 {
		t.Fatalf("expected no-op on matching SHA256, got updated=%v err=%v", updated2, err)
	}
}

func TestCheckAndSelfUpdateRejectsCorruptSHA256(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "lan-deploy-agent.exe")
	if err := os.WriteFile(exePath, []byte("original-binary"), 0o755); err != nil {
		t.Fatalf("write original: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case contract.RouteWinRunnerMeta:
			_ = json.NewEncoder(w).Encode(contract.RunnerArtifactMeta{
				Available: true,
				Version:   "v2.0.0",
				SHA256:    "0000000000000000000000000000000000000000000000000000000000000000",
			})
		case contract.RouteWinRunnerBinary:
			_, _ = w.Write([]byte("tampered-bytes"))
		}
	}))
	defer srv.Close()

	updated, err := CheckAndSelfUpdate(context.Background(), srv.Client(), srv.URL, "tok", exePath)
	if err == nil || updated {
		t.Fatalf("expected SHA256 mismatch error, got updated=%v err=%v", updated, err)
	}
	got, _ := os.ReadFile(exePath)
	if string(got) != "original-binary" {
		t.Fatalf("expected original binary to remain untouched, got %q", string(got))
	}
}

func TestShouldAutoUpdateOnIdle(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	if shouldAutoUpdateOnIdle("", "aaa", "bbb", time.Time{}, now) {
		t.Fatal("expected false when exePath is empty")
	}
	if shouldAutoUpdateOnIdle("/bin/agent.exe", "aaa", "", time.Time{}, now) {
		t.Fatal("expected false when serverSHA is empty (e.g. Linux server without Windows binary)")
	}
	if shouldAutoUpdateOnIdle("/bin/agent.exe", "abc123", "ABC123", time.Time{}, now) {
		t.Fatal("expected false when SHA256 matches case-insensitively")
	}
	if !shouldAutoUpdateOnIdle("/bin/agent.exe", "aaa", "bbb", time.Time{}, now) {
		t.Fatal("expected true when SHA256 differs and no recent failure")
	}
	if shouldAutoUpdateOnIdle("/bin/agent.exe", "aaa", "bbb", now.Add(-2*time.Minute), now) {
		t.Fatal("expected false during 5-minute retry backoff")
	}
	if !shouldAutoUpdateOnIdle("/bin/agent.exe", "aaa", "bbb", now.Add(-6*time.Minute), now) {
		t.Fatal("expected true after 5-minute retry backoff expires")
	}
}
