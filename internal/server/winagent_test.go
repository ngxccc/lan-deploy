package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"lan-deploy/internal/contract"
)

func TestWinAgentLifecycleTokenAuthAndFilteredDispatch(t *testing.T) {
	cfg := contract.DefaultDeployConfig()
	cfg.PostInstall.DriverModelRules = []contract.ModelDriverRule{
		{ModelPattern: "OptiPlex 7010", DriverPack: "dell-7010.zip"},
	}
	cfg.PostInstall.WingetPackages = []string{"Google.Chrome"}
	cfg.PostInstall.BuiltinTasks = []string{contract.BuiltinTaskEnableRDP}
	cfgStore := NewConfigStore(contract.DHCPModeProxy, cfg, nil)
	token := cfgStore.AgentToken()
	if token == "" {
		t.Fatalf("expected auto-generated cluster AgentToken")
	}

	q := NewQueueManager(QueueOptions{
		ConfigStore:   cfgStore,
		ServerIP:      "192.168.50.1",
		InterfaceName: "eth0",
	})
	h := NewHTTPHandler(q, nil, HTTPOptions{
		ServerIP:      "192.168.50.1",
		InterfaceName: "eth0",
		HTTPPort:      8080,
	})
	defer h.Close()

	// 1. Register without token -> 401 Unauthorized
	regBody, _ := json.Marshal(contract.WinAgentRegistration{
		ID:               "AA:BB:CC:DD:EE:01",
		Hostname:         "LAB-PC01",
		IP:               "192.168.50.101",
		Model:            "Dell OptiPlex 7010",
		RunningAsService: true,
	})
	reqUnauth := newAdminTestRequest(http.MethodPost, contract.RouteWinAgentsRegister, bytes.NewReader(regBody))
	recUnauth := httptest.NewRecorder()
	h.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for missing token, got %d", recUnauth.Code)
	}

	// 2. Register with valid token -> 200 OK
	reqReg := newAdminTestRequest(http.MethodPost, contract.RouteWinAgentsRegister, bytes.NewReader(regBody))
	reqReg.Header.Set(contract.HeaderAgentToken, token)
	recReg := httptest.NewRecorder()
	h.ServeHTTP(recReg, reqReg)
	if recReg.Code != http.StatusOK {
		t.Fatalf("expected 200 on register, got %d: %s", recReg.Code, recReg.Body.String())
	}

	// 3. Dispatch ONLY "drivers" group -> manifest must contain matched dell-7010.zip and NO winget/builtin tasks.
	dispBody, _ := json.Marshal(contract.WinAgentDispatchRequest{
		AgentIDs: []string{"aa:bb:cc:dd:ee:01"},
		Action:   contract.WinAgentActionRunManifest,
		Groups:   []string{contract.WinAgentGroupDrivers},
	})
	reqDisp := newAdminTestRequest(http.MethodPost, contract.RouteWinAgentsDispatch, bytes.NewReader(dispBody))
	recDisp := httptest.NewRecorder()
	h.ServeHTTP(recDisp, reqDisp)
	if recDisp.Code != http.StatusOK {
		t.Fatalf("expected 200 on dispatch, got %d: %s", recDisp.Code, recDisp.Body.String())
	}

	// 4. Poll -> receives job with filtered manifest
	reqPoll := newAdminTestRequest(http.MethodGet, contract.RouteWinAgentsPrefix+"/aa:bb:cc:dd:ee:01/poll", nil)
	reqPoll.Header.Set(contract.HeaderAgentToken, token)
	recPoll := httptest.NewRecorder()
	h.ServeHTTP(recPoll, reqPoll)
	if recPoll.Code != http.StatusOK {
		t.Fatalf("expected 200 on poll, got %d: %s", recPoll.Code, recPoll.Body.String())
	}
	var pollResp contract.WinAgentPollResponse
	if err := json.Unmarshal(recPoll.Body.Bytes(), &pollResp); err != nil {
		t.Fatalf("unmarshal poll: %v", err)
	}
	if pollResp.Job == nil || pollResp.Job.Manifest == nil {
		t.Fatalf("expected dispatched job with manifest, got %+v", pollResp)
	}
	if pollResp.Job.Manifest.DriverPack != "dell-7010.zip" {
		t.Fatalf("expected model-matched DriverPack dell-7010.zip, got %q", pollResp.Job.Manifest.DriverPack)
	}
	if len(pollResp.Job.Manifest.WingetPackages) != 0 || len(pollResp.Job.Manifest.BuiltinTasks) != 0 {
		t.Fatalf("expected drivers-only manifest to exclude apps & utilities, got %+v", pollResp.Job.Manifest)
	}

	// 5. Report completion + verify 1-click scripts embed token
	progBody, _ := json.Marshal(contract.WinAgentProgressUpdate{
		JobID:           pollResp.Job.JobID,
		State:           "completed",
		ProgressPercent: 100,
		CurrentStep:     "Hoàn tất cài driver",
	})
	reqProg := newAdminTestRequest(http.MethodPost, contract.RouteWinAgentsPrefix+"/aa:bb:cc:dd:ee:01/progress", bytes.NewReader(progBody))
	reqProg.Header.Set(contract.HeaderAgentToken, token)
	recProg := httptest.NewRecorder()
	h.ServeHTTP(recProg, reqProg)
	if recProg.Code != http.StatusOK {
		t.Fatalf("expected 200 on progress, got %d", recProg.Code)
	}

	reqCmd := newAdminTestRequest(http.MethodGet, contract.RouteWinRunCmd, nil)
	recCmd := httptest.NewRecorder()
	h.ServeHTTP(recCmd, reqCmd)
	if recCmd.Code != http.StatusOK || !strings.Contains(recCmd.Body.String(), token) || !strings.Contains(recCmd.Body.String(), "-oneshot") {
		t.Fatalf("expected /win/run.cmd to contain cluster token and -oneshot, got code=%d", recCmd.Code)
	}
}

func TestWinAgentDiscoveryUDPAuthRoundtrip(t *testing.T) {
	token := "secret-lab-token-123456"
	srv := NewWinAgentDiscoveryServer(WinAgentDiscoveryOptions{
		Port:            0, // ephemeral port for test
		GetServerIP:     func() string { return "192.168.50.1" },
		HTTPPort:        8080,
		Version:         "v1.2.3",
		GetClusterToken: func() string { return token },
	})
	// Override Port=0 directly on struct since constructor defaults <=0 to 18088.
	srv.opts.Port = 0

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start discovery server: %v", err)
	}
	defer srv.Stop()

	addr := srv.Addr().(*net.UDPAddr)
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: addr.Port})
	if err != nil {
		t.Fatalf("DialUDP: %v", err)
	}
	defer conn.Close()

	// 1. Wrong token hash -> no reply (timeout)
	badPayload, _ := json.Marshal(contract.WinAgentDiscoveryRequest{
		Magic:     contract.WinAgentDiscoveryMagic,
		TokenHash: contract.HashAgentToken("wrong-token"),
	})
	_, _ = conn.Write(badPayload)
	_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	buf := make([]byte, 1024)
	if n, err := conn.Read(buf); err == nil && n > 0 {
		t.Fatalf("expected no reply for wrong token hash, got %q", string(buf[:n]))
	}

	// 2. Valid token hash -> returns ServerURL
	goodPayload, _ := json.Marshal(contract.WinAgentDiscoveryRequest{
		Magic:     contract.WinAgentDiscoveryMagic,
		TokenHash: contract.HashAgentToken(token),
	})
	_, _ = conn.Write(goodPayload)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("expected discovery reply, got error: %v", err)
	}
	var resp contract.WinAgentDiscoveryResponse
	if err := json.Unmarshal(buf[:n], &resp); err != nil {
		t.Fatalf("unmarshal discovery reply: %v", err)
	}
	if resp.ServerURL != "http://192.168.50.1:8080" || resp.Version != "v1.2.3" {
		t.Fatalf("unexpected discovery reply: %+v", resp)
	}
}

func TestPXEOptInWinAgentTokenPropagation(t *testing.T) {
	cfgStore := NewConfigStore(contract.DHCPModeProxy, contract.DefaultDeployConfig(), nil)
	token := cfgStore.AgentToken()

	cfg := cfgStore.Get()
	cfg.PostInstall = contract.PostInstallConfig{
		Enabled:         true,
		Hook:            contract.PostInstallHookRunOnce,
		InstallWinAgent: true,
		WinAgentToken:   "should-not-be-persisted",
	}
	if !cfg.PostInstall.HasItems() {
		t.Fatalf("expected InstallWinAgent=true to count as a PostInstall item")
	}
	_, saved, err := cfgStore.Update(cfg, nil)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if saved.PostInstall.WinAgentToken != "" {
		t.Fatalf("expected ConfigStore to strip PostInstall.WinAgentToken, got %q", saved.PostInstall.WinAgentToken)
	}

	qm := NewQueueManager(QueueOptions{
		ConfigStore:   cfgStore,
		ServerIP:      "10.0.0.1",
		InterfaceName: "eth0",
	})
	resolvedOn := qm.resolveClientPostInstallLocked("OptiPlex 7010", "http://10.0.0.1:8080", saved)
	if !resolvedOn.InstallWinAgent || resolvedOn.WinAgentToken != token {
		t.Fatalf("expected active cluster token injected when InstallWinAgent=true, got %+v", resolvedOn)
	}

	savedOff := saved
	savedOff.PostInstall.InstallWinAgent = false
	resolvedOff := qm.resolveClientPostInstallLocked("OptiPlex 7010", "http://10.0.0.1:8080", savedOff)
	if resolvedOff.WinAgentToken != "" {
		t.Fatalf("expected empty WinAgentToken when InstallWinAgent=false, got %q", resolvedOff.WinAgentToken)
	}
}

func TestGeneratedCmdScriptsEscapeAmpersand(t *testing.T) {
	officeCmd, err := RenderOffice365InstallCmd("http", "http://192.168.1.182:8080", "", "", "", nil)
	if err != nil {
		t.Fatalf("RenderOffice365InstallCmd: %v", err)
	}
	scripts := map[string]string{
		"RenderInstallAgentCmd":     RenderInstallAgentCmd("http://192.168.1.182:8080", "tok"),
		"RenderUninstallAgentCmd":   RenderUninstallAgentCmd(),
		"RenderOneShotCmd":          RenderOneShotCmd("http://192.168.1.182:8080", "tok"),
		"RenderLANFixCmd":           RenderLANFixCmd("http://192.168.1.182:8080"),
		"RenderOffice365InstallCmd": officeCmd,
	}
	for name, body := range scripts {
		for lineNo, raw := range strings.Split(body, "\n") {
			line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
			lower := strings.ToLower(line)
			if !strings.HasPrefix(lower, "echo ") && !strings.HasPrefix(lower, "title ") {
				continue
			}
			for i := 0; i < len(line); i++ {
				if line[i] != '&' {
					continue
				}
				escaped := i > 0 && (line[i-1] == '^' || line[i-1] == '>')
				chained := (i > 0 && line[i-1] == '&') || (i+1 < len(line) && line[i+1] == '&')
				if !escaped && !chained {
					t.Errorf("%s line %d has unescaped '&' in cmd.exe echo/title: %q", name, lineNo+1, line)
				}
			}
		}
	}
}

func TestWinUninstallAgentCmdEndpoint(t *testing.T) {
	handler := NewHTTPHandler(nil, nil, HTTPOptions{
		ServerIP: "192.168.1.182",
		HTTPPort: 8080,
	})
	req := newAdminTestRequest(http.MethodGet, contract.RouteWinUninstallAgentCmd, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "lan-deploy-uninstall-agent.cmd") {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"winagent -uninstall",
		"sc stop " + contract.WinAgentServiceName,
		"sc delete " + contract.WinAgentServiceName,
		"taskkill /F /IM lan-deploy-agent.exe",
		contract.PostInstallWindowsBaseDir,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("uninstall script missing %q", want)
		}
	}
}

func TestDispatchCustomSelection(t *testing.T) {
	mgr := NewWinAgentManager(nil)
	_, err := mgr.Register(contract.WinAgentRegistration{
		ID:       "18:60:24:ef:3b:20",
		Hostname: "PC-05",
		IP:       "192.168.1.106",
		Model:    "HP ProDesk 400 G5",
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Empty custom selection must be rejected
	if _, err := mgr.Dispatch(contract.WinAgentDispatchRequest{
		AgentIDs: []string{"18:60:24:ef:3b:20"},
		Action:   contract.WinAgentActionRunManifest,
		Custom:   &contract.WinAgentCustomSelection{},
	}, contract.DefaultDeployConfig(), "http://192.168.1.182:8080", ""); err == nil {
		t.Fatalf("expected error for empty custom selection")
	}

	// Explicit per-item selection builds exact manifest without touching saved config
	resp, err := mgr.Dispatch(contract.WinAgentDispatchRequest{
		AgentIDs: []string{"18:60:24:ef:3b:20"},
		Action:   contract.WinAgentActionRunManifest,
		Custom: &contract.WinAgentCustomSelection{
			OnlineDrivers:  true,
			WingetPackages: []string{"Google.Chrome", "7zip.7zip", "google.chrome"},
			Scripts:        []string{"setup-lab.ps1"},
			BuiltinTasks:   []string{"disable_windows_update"},
			LANFix:         true,
		},
	}, contract.DefaultDeployConfig(), "http://192.168.1.182:8080", "")
	if err != nil {
		t.Fatalf("Dispatch custom: %v", err)
	}
	if resp.Dispatched != 1 {
		t.Fatalf("expected 1 dispatched, got %+v", resp)
	}

	poll, ok := mgr.Poll("18:60:24:ef:3b:20")
	if !ok || poll.Job == nil || poll.Job.Manifest == nil {
		t.Fatalf("expected polled manifest job, got %+v", poll)
	}
	m := poll.Job.Manifest
	if !m.OnlineDrivers {
		t.Errorf("expected OnlineDrivers=true")
	}
	if len(m.WingetPackages) != 2 || m.WingetPackages[0] != "Google.Chrome" || m.WingetPackages[1] != "7zip.7zip" {
		t.Errorf("unexpected WingetPackages: %+v", m.WingetPackages)
	}
	if len(m.Scripts) != 1 || m.Scripts[0] != "setup-lab.ps1" {
		t.Errorf("unexpected Scripts: %+v", m.Scripts)
	}
	if len(m.BuiltinTasks) != 2 || m.BuiltinTasks[0] != "disable_windows_update" || m.BuiltinTasks[1] != contract.BuiltinTaskLANNetworkFix {
		t.Errorf("unexpected BuiltinTasks: %+v", m.BuiltinTasks)
	}
}

func TestRenderInstallAgentCmdIncludesLANFix(t *testing.T) {
	script := RenderInstallAgentCmd("http://192.168.1.182:8080", "tok123")
	for _, want := range []string{
		"Set-NetConnectionProfile -NetworkCategory Private",
		"LanDeploy-LAN-ICMPv4-In",
		"LanDeploy-LAN-SMB-In",
		"sc config LanmanServer start= auto",
		"winagent -install",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("RenderInstallAgentCmd missing %q", want)
		}
	}
}

func TestDispatchUWFActionsAndProgressUpdate(t *testing.T) {
	mgr := NewWinAgentManager(nil)
	_, err := mgr.Register(contract.WinAgentRegistration{
		ID:        "18:60:24:ef:3b:20",
		Hostname:  "PC-05",
		IP:        "192.168.1.106",
		OSVersion: "Microsoft Windows 10 Enterprise LTSC",
		UWFState:  contract.UWFStateDisabled,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	resp, err := mgr.Dispatch(contract.WinAgentDispatchRequest{
		AgentIDs: []string{"18:60:24:ef:3b:20"},
		Action:   contract.WinAgentActionUWFFreeze,
	}, contract.DefaultDeployConfig(), "http://192.168.1.182:8080", "")
	if err != nil || resp.Dispatched != 1 {
		t.Fatalf("Dispatch uwf_freeze: resp=%+v err=%v", resp, err)
	}
	poll, ok := mgr.Poll("18:60:24:ef:3b:20")
	if !ok || poll.Job == nil || poll.Job.Action != contract.WinAgentActionUWFFreeze {
		t.Fatalf("expected uwf_freeze job, got %+v", poll)
	}
	st, ok := mgr.ReportProgress("18:60:24:ef:3b:20", contract.WinAgentProgressUpdate{
		JobID:           poll.Job.JobID,
		State:           "completed",
		ProgressPercent: 100,
		UWFState:        contract.UWFStatePendingEnable,
	})
	if !ok || st.Registration.UWFState != contract.UWFStatePendingEnable {
		t.Fatalf("expected updated UWFState=%q, got %+v", contract.UWFStatePendingEnable, st.Registration)
	}

	resp2, err := mgr.Dispatch(contract.WinAgentDispatchRequest{
		AgentIDs: []string{"18:60:24:ef:3b:20"},
		Action:   contract.WinAgentActionUWFUnfreeze,
	}, contract.DefaultDeployConfig(), "http://192.168.1.182:8080", "")
	if err != nil || resp2.Dispatched != 1 {
		t.Fatalf("Dispatch uwf_unfreeze: resp=%+v err=%v", resp2, err)
	}
}

func TestDispatchInlineScriptValidationAndPoll(t *testing.T) {
	q := NewQueueManager(QueueOptions{})
	mgr := NewWinAgentManager(q)

	_, err := mgr.Register(contract.WinAgentRegistration{
		ID:       "aa:bb:cc:dd:ee:99",
		Hostname: "LAB-SCRIPT-01",
		IP:       "192.168.10.99",
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Empty script content must be rejected.
	if _, err := mgr.Dispatch(contract.WinAgentDispatchRequest{
		AgentIDs: []string{"aa:bb:cc:dd:ee:99"},
		Action:   contract.WinAgentActionRunScript,
		Script:   &contract.WinAgentScriptPayload{Shell: "powershell", Content: "   "},
	}, contract.DefaultDeployConfig(), "http://192.168.10.1:8080", ""); err == nil {
		t.Fatalf("expected error for empty inline script")
	}

	// Valid inline script dispatches cleanly and is returned on Poll.
	disp, err := mgr.Dispatch(contract.WinAgentDispatchRequest{
		AgentIDs: []string{"aa:bb:cc:dd:ee:99"},
		Action:   contract.WinAgentActionRunScript,
		Script:   &contract.WinAgentScriptPayload{Shell: "powershell", Content: "whoami"},
	}, contract.DefaultDeployConfig(), "http://192.168.10.1:8080", "")
	if err != nil || disp.Dispatched != 1 {
		t.Fatalf("Dispatch run_script: disp=%+v err=%v", disp, err)
	}

	poll, ok := mgr.Poll("aa:bb:cc:dd:ee:99")
	if !ok || poll.Job == nil || poll.Job.Action != contract.WinAgentActionRunScript {
		t.Fatalf("Poll missing run_script job: ok=%v job=%+v", ok, poll.Job)
	}
	if poll.Job.Script == nil || poll.Job.Script.Shell != "powershell" || poll.Job.Script.Content != "whoami" {
		t.Fatalf("unexpected script payload: %+v", poll.Job.Script)
	}
}
