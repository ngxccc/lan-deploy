package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"lan-deploy/internal/contract"
)

func TestWinAgentManagerSaveLogPreservesUTF8AndGetStatusClones(t *testing.T) {
	mgr := NewWinAgentManager(nil)
	mgr.Register(contract.WinAgentRegistration{
		ID:       "aa:bb:cc:dd:ee:01",
		Hostname: "LAB-01",
		IP:       "10.0.0.10",
	})

	// Build a multi-byte Vietnamese UTF-8 payload larger than MaxPostInstallLogBytes.
	unit := "Đang cài đặt phần mềm tiếng Việt 1234567890\n"
	repeats := (contract.MaxPostInstallLogBytes / len(unit)) + 10
	bigLog := strings.Repeat(unit, repeats)

	if ok := mgr.SaveLog("aa:bb:cc:dd:ee:01", bigLog); !ok {
		t.Fatalf("SaveLog returned false for registered agent")
	}
	gotLog, ok := mgr.GetLog("aa:bb:cc:dd:ee:01")
	if !ok {
		t.Fatalf("GetLog returned false")
	}
	if len(gotLog) > contract.MaxPostInstallLogBytes {
		t.Fatalf("log length %d exceeded cap %d", len(gotLog), contract.MaxPostInstallLogBytes)
	}
	if !utf8.ValidString(gotLog) {
		t.Fatalf("truncated log is not valid UTF-8")
	}

	// Inject a warning slice and verify GetStatus returns a deep copy of Warnings.
	mgr.mu.Lock()
	mgr.agents[normalizeClientID("aa:bb:cc:dd:ee:01")].status.Warnings = []string{"orig-warning"}
	mgr.mu.Unlock()

	st1, ok := mgr.GetStatus("aa:bb:cc:dd:ee:01")
	if !ok || len(st1.Warnings) != 1 {
		t.Fatalf("GetStatus returned ok=%v warnings=%v", ok, st1.Warnings)
	}
	st1.Warnings[0] = "MUTATED"
	st2, ok := mgr.GetStatus("aa:bb:cc:dd:ee:01")
	if !ok {
		t.Fatalf("second GetStatus returned false")
	}
	if len(st2.Warnings) != 1 || st2.Warnings[0] != "orig-warning" {
		t.Fatalf("expected unmutated Warnings [orig-warning], got %v", st2.Warnings)
	}
}

func TestHandleSMBAutoShareCapturesNilGuards(t *testing.T) {
	h := &HTTPHandler{}
	req := httptest.NewRequest(http.MethodPost, "/api/smb/auto-share-captures", nil)
	rr := httptest.NewRecorder()

	h.handleSMBAutoShareCaptures(rr, req)

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 when dependencies are nil, got %d", rr.Code)
	}
}

func TestVerifyAgentTokenConstantTime(t *testing.T) {
	cfgStore := NewConfigStore(contract.DHCPModeProxy, contract.DeployConfig{AgentToken: "super-secret-token"}, nil)
	q := NewQueueManager(QueueOptions{ConfigStore: cfgStore})
	h := &HTTPHandler{queue: q}

	reqOK := httptest.NewRequest(http.MethodGet, "/api/win-agents/a/poll", nil)
	reqOK.Header.Set(contract.HeaderAgentToken, "super-secret-token")
	if !h.verifyAgentToken(reqOK) {
		t.Fatalf("expected valid header token to pass")
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/api/win-agents/a/poll", nil)
	reqBad.Header.Set(contract.HeaderAgentToken, "wrong-token")
	if h.verifyAgentToken(reqBad) {
		t.Fatalf("expected mismatched token to fail")
	}

	reqEmpty := httptest.NewRequest(http.MethodGet, "/api/win-agents/a/poll", nil)
	if h.verifyAgentToken(reqEmpty) {
		t.Fatalf("expected empty token to fail when AgentToken is configured")
	}
}
