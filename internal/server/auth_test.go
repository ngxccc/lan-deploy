package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/protocol"
)

func newAdminTestRequest(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.RemoteAddr = "127.0.0.1:12345"
	return req
}

func TestAdminAuthLoopbackVsLANAndSessionLifecycle(t *testing.T) {
	tmp := t.TempDir()
	cfgStore, _, err := OpenConfigStore(filepath.Join(tmp, "config.json"), protocol.DHCPModeProxy)
	if err != nil {
		t.Fatalf("OpenConfigStore failed: %v", err)
	}
	initPIN := cfgStore.InitialAdminPIN()
	if len(initPIN) != 6 {
		t.Fatalf("expected 6-digit initial Admin PIN, got %q", initPIN)
	}
	qm := NewQueueManager(QueueOptions{ConfigStore: cfgStore})
	h := NewHTTPHandler(qm, nil, HTTPOptions{ServerIP: "192.168.1.182", HTTPPort: 8080})
	defer h.Close()

	// 1. Loopback is automatically authenticated as Admin.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newAdminTestRequest(http.MethodGet, "/api/auth/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("loopback auth status = %d", rec.Code)
	}
	var st struct {
		Authenticated bool `json:"authenticated"`
		IsLoopback    bool `json:"is_loopback"`
		HasAdminPIN   bool `json:"has_admin_pin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Authenticated || !st.IsLoopback || !st.HasAdminPIN {
		t.Fatalf("unexpected loopback status: %+v", st)
	}

	// 2. LAN client without cookie gets 401 on admin endpoints.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/snapshot"},
		{http.MethodGet, "/api/events"},
		{http.MethodGet, "/api/console/logs"},
		{http.MethodPost, "/api/config"},
		{http.MethodGet, contract.RouteWinAgents},
		{http.MethodPost, contract.RouteWinAgentsDispatch},
		{http.MethodPost, "/api/clients/approve-all"},
		{http.MethodGet, "/api/server/update"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.RemoteAddr = "192.168.1.101:54321"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("LAN %s %s expected 401, got %d", tc.method, tc.path, w.Code)
		}
	}

	// 3. Public bootstrap scripts remain accessible from LAN without login.
	for _, pubPath := range []string{
		protocol.RouteLANFixCmd,
		contract.RouteWinInstallAgentCmd,
		contract.RouteWinUninstallAgentCmd,
		contract.RouteWinRunCmd,
	} {
		req := httptest.NewRequest(http.MethodGet, pubPath, nil)
		req.RemoteAddr = "192.168.1.101:54321"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("LAN public script %s expected 200, got %d", pubPath, w.Code)
		}
	}

	// 4. Wrong PIN triggers 401 and 5 consecutive failures trigger 429 lockout.
	for i := 0; i < adminLoginMaxFailures; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"pin":"000000"}`))
		req.RemoteAddr = "192.168.1.200:40000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong PIN attempt %d expected 401, got %d", i+1, w.Code)
		}
	}
	lockedReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"pin":"`+initPIN+`"}`))
	lockedReq.RemoteAddr = "192.168.1.200:40000"
	lockedW := httptest.NewRecorder()
	h.ServeHTTP(lockedW, lockedReq)
	if lockedW.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after lockout, got %d", lockedW.Code)
	}

	// 5. Valid PIN from another LAN IP issues HttpOnly cookie and unlocks Admin APIs.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"pin":"`+initPIN+`"}`))
	loginReq.RemoteAddr = "192.168.1.101:54322"
	loginW := httptest.NewRecorder()
	h.ServeHTTP(loginW, loginReq)
	if loginW.Code != http.StatusOK {
		t.Fatalf("valid PIN login expected 200, got %d: %s", loginW.Code, loginW.Body.String())
	}
	cookies := loginW.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != adminSessionCookieName || !cookies[0].HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", cookies)
	}
	sessionCookie := cookies[0]

	snapReq := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	snapReq.RemoteAddr = "192.168.1.101:54323"
	snapReq.AddCookie(sessionCookie)
	snapW := httptest.NewRecorder()
	h.ServeHTTP(snapW, snapReq)
	if snapW.Code != http.StatusOK {
		t.Fatalf("authenticated LAN /api/snapshot expected 200, got %d", snapW.Code)
	}

	// 6. Updating AdminPIN via /api/config invalidates existing LAN sessions and masks hash.
	nextCfg := qm.MaskedConfig()
	nextCfg.AdminPIN = "987654"
	cfgBody, _ := json.Marshal(nextCfg)
	cfgReq := newAdminTestRequest(http.MethodPost, "/api/config", bytes.NewReader(cfgBody))
	cfgW := httptest.NewRecorder()
	h.ServeHTTP(cfgW, cfgReq)
	if cfgW.Code != http.StatusOK {
		t.Fatalf("update AdminPIN expected 200, got %d: %s", cfgW.Code, cfgW.Body.String())
	}
	if strings.Contains(cfgW.Body.String(), "987654") || strings.Contains(cfgW.Body.String(), "admin_pin_hash") {
		t.Fatalf("AdminPIN leaked in config response: %s", cfgW.Body.String())
	}

	// Old session cookie must now be rejected.
	staleReq := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	staleReq.RemoteAddr = "192.168.1.101:54324"
	staleReq.AddCookie(sessionCookie)
	staleW := httptest.NewRecorder()
	h.ServeHTTP(staleW, staleReq)
	if staleW.Code != http.StatusUnauthorized {
		t.Fatalf("expected old session invalidated after PIN change, got %d", staleW.Code)
	}

	// New PIN works, and logout revokes it.
	login2Req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"pin":"987654"}`))
	login2Req.RemoteAddr = "192.168.1.101:54325"
	login2W := httptest.NewRecorder()
	h.ServeHTTP(login2W, login2Req)
	if login2W.Code != http.StatusOK {
		t.Fatalf("login with new PIN expected 200, got %d", login2W.Code)
	}
	c2 := login2W.Result().Cookies()[0]

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	logoutReq.RemoteAddr = "192.168.1.101:54326"
	logoutReq.AddCookie(c2)
	logoutW := httptest.NewRecorder()
	h.ServeHTTP(logoutW, logoutReq)
	if logoutW.Code != http.StatusOK {
		t.Fatalf("logout expected 200, got %d", logoutW.Code)
	}

	afterLogoutReq := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	afterLogoutReq.RemoteAddr = "192.168.1.101:54327"
	afterLogoutReq.AddCookie(c2)
	afterLogoutW := httptest.NewRecorder()
	h.ServeHTTP(afterLogoutW, afterLogoutReq)
	if afterLogoutW.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterLogoutW.Code)
	}
}
