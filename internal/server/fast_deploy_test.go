package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
)

func TestScannerRecognizesESDImages(t *testing.T) {
	root := t.TempDir()
	imgDir := filepath.Join(root, "images")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "win11_pro.esd"), []byte("ESD-DATA"), 0o644); err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(root)
	imgs := scanner.ScanImages()
	if len(imgs) != 1 {
		t.Fatalf("expected 1 scanned image, got %d", len(imgs))
	}
	if imgs[0].Engine != protocol.EngineWimlib || !imgs[0].EngineReady {
		t.Fatalf("expected .esd -> wimlib ready=true, got %+v", imgs[0])
	}
}

func TestSMBDetectionParsersAndPathMatching(t *testing.T) {
	// Single-object PowerShell JSON (no array brackets)
	singleJSON := []byte(`{"Name":"images","Path":"D:\\lan-deploy\\images"}`)
	shares := ParseWindowsSMBSharesJSON(singleJSON)
	if len(shares) != 1 || shares[0].Name != "images" {
		t.Fatalf("ParseWindowsSMBSharesJSON single object = %+v", shares)
	}

	// Array PowerShell JSON with admin shares filtered out
	arrayJSON := []byte(`[
		{"Name":"C$","Path":"C:\\"},
		{"Name":"LanDeploy","Path":"D:\\lan-deploy"},
		{"Name":"IPC$","Path":""}
	]`)
	arrShares := ParseWindowsSMBSharesJSON(arrayJSON)
	if len(arrShares) != 1 || arrShares[0].Name != "LanDeploy" {
		t.Fatalf("ParseWindowsSMBSharesJSON array = %+v", arrShares)
	}

	// Parent share subpath match (case-insensitive Windows paths)
	urlSub, nameSub := MatchImagesDirToShares(`d:\LAN-DEPLOY\images`, "172.168.2.207", arrShares)
	if urlSub != "//172.168.2.207/LanDeploy/images" || nameSub != "LanDeploy" {
		t.Fatalf("parent share match = (%q, %q), want (//172.168.2.207/LanDeploy/images, LanDeploy)", urlSub, nameSub)
	}

	// Exact share match preferred over parent share
	combined := append(arrShares, LocalSMBShare{Name: "images", Path: `D:\lan-deploy\images`})
	urlExact, nameExact := MatchImagesDirToShares(`D:\lan-deploy\images`, "172.168.2.207", combined)
	if urlExact != "//172.168.2.207/images" || nameExact != "images" {
		t.Fatalf("exact share match = (%q, %q), want (//172.168.2.207/images, images)", urlExact, nameExact)
	}

	// Linux smb.conf & net usershare parsers
	smbConf := `
[global]
  workgroup = WORKGROUP
[printers]
  path = /var/spool/samba
[lan_images]
  path = /srv/lan-deploy/images
  read only = yes
`
	linuxShares := ParseSambaConfShares(smbConf)
	if len(linuxShares) != 1 || linuxShares[0].Name != "lan_images" || linuxShares[0].Path != "/srv/lan-deploy/images" {
		t.Fatalf("ParseSambaConfShares = %+v", linuxShares)
	}

	usershareOut := `
[images]
path=/srv/lan-deploy/images
comment=LAN Deploy Images
`
	usShares := ParseNetUsershareInfo(usershareOut)
	if len(usShares) != 1 || usShares[0].Name != "images" {
		t.Fatalf("ParseNetUsershareInfo = %+v", usShares)
	}

	if cmd := BuildSMBSetupCommand("windows", `C:\lan-deploy\images`); !strings.Contains(cmd, "New-SmbShare") {
		t.Fatalf("expected Windows New-SmbShare command, got %q", cmd)
	}
	if cmd := BuildSMBSetupCommand("linux", "/srv/lan-deploy/images"); !strings.Contains(cmd, "net usershare") {
		t.Fatalf("expected Linux net usershare command, got %q", cmd)
	}
}

func TestSMBCredentialsPreserveMaskClearAndPollDelivery(t *testing.T) {
	root := t.TempDir()
	imgDir := filepath.Join(root, "images")
	_ = os.MkdirAll(imgDir, 0o755)
	_ = os.WriteFile(filepath.Join(imgDir, "win11.wim"), []byte("WIM"), 0o644)

	scanner := NewScanner(root)
	det := &SMBDetector{
		ttl:   time.Minute,
		nowFn: time.Now,
		goos:  "windows",
		listSharesFn: func() []LocalSMBShare {
			return []LocalSMBShare{{Name: "images", Path: imgDir}}
		},
	}
	qm := NewQueueManager(QueueOptions{
		ConfigStore: NewConfigStore(protocol.DHCPModeProxy, protocol.DefaultDeployConfig(), nil),
		Scanner:     scanner,
		SMBDetector: det,
	})

	handler := NewHTTPHandler(qm, scanner, HTTPOptions{
		ServerIP: "172.168.2.207",
		HTTPPort: 8080,
	})
	defer handler.Close()

	// 1. Save config with Windows UNC path + username + password
	cfg := protocol.DefaultDeployConfig()
	cfg.ImageName = "win11.wim"
	cfg.SMBShareURL = `\\172.168.2.207\images\`
	cfg.SMBUsername = `LAB\deploy`
	cfg.SMBPassword = "TopSecretPassword!"

	body, _ := json.Marshal(cfg)
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/config status=%d body=%s", rec.Code, rec.Body.String())
	}

	var savedResp protocol.DeployConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &savedResp); err != nil {
		t.Fatal(err)
	}
	if savedResp.SMBShareURL != "//172.168.2.207/images" {
		t.Fatalf("normalized SMBShareURL = %q", savedResp.SMBShareURL)
	}
	if savedResp.SMBPassword != "" || !savedResp.HasSMBPassword {
		t.Fatalf("expected masked SMBPassword with HasSMBPassword=true, got pass=%q has=%v", savedResp.SMBPassword, savedResp.HasSMBPassword)
	}

	// 2. Snapshot also masks password and surfaces SMBDetection
	snapRec := httptest.NewRecorder()
	handler.ServeHTTP(snapRec, httptest.NewRequest(http.MethodGet, "/api/snapshot", nil))
	var snap protocol.ServerSnapshot
	if err := json.Unmarshal(snapRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Config.SMBPassword != "" || !snap.Config.HasSMBPassword {
		t.Fatalf("snapshot leaked or lost SMBPassword indicator: pass=%q has=%v", snap.Config.SMBPassword, snap.Config.HasSMBPassword)
	}
	if snap.SMBDetection.DetectedURL != "//172.168.2.207/images" {
		t.Fatalf("SMBDetection.DetectedURL = %q", snap.SMBDetection.DetectedURL)
	}

	// 3. Subsequent config update omitting SMBPassword preserves the saved secret
	cfg2 := savedResp
	cfg2.CSizeGB = 120
	body2, _ := json.Marshal(cfg2)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body2)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("second POST /api/config status=%d body=%s", rec2.Code, rec2.Body.String())
	}

	// Register + approve a client and verify PollClient receives the raw SMB password
	st := qm.RegisterClient(protocol.ClientRegistration{
		MAC:      "aa:bb:cc:dd:ee:01",
		IP:       "172.168.2.101",
		Firmware: protocol.FirmwareUEFI,
		Disks:    []protocol.DiskInfo{{Path: "/dev/sda", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "sata"}},
	})
	if err := qm.ApproveClient(st.ID, "/dev/sda", ""); err != nil {
		t.Fatal(err)
	}
	poll, err := qm.PollClient(st.ID, "http://172.168.2.207:8080")
	if err != nil {
		t.Fatal(err)
	}
	if poll.Task == nil || poll.Task.SMBPassword != "TopSecretPassword!" || poll.Task.SMBUsername != `LAB\deploy` {
		t.Fatalf("expected PollClient to deliver preserved SMB credentials, got %+v", poll.Task)
	}

	// 4. ClearSMBPassword explicitly wipes saved secret
	cfg3 := savedResp
	cfg3.ClearSMBPassword = true
	body3, _ := json.Marshal(cfg3)
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(body3)))
	if rec3.Code != http.StatusOK {
		t.Fatalf("clear password POST /api/config status=%d body=%s", rec3.Code, rec3.Body.String())
	}
	if qm.Config().SMBPassword != "" || qm.MaskedConfig().HasSMBPassword {
		t.Fatalf("expected SMBPassword cleared after ClearSMBPassword=true")
	}

	// 5. Invalid SMB URL rejected
	badCfg := protocol.DefaultDeployConfig()
	badCfg.SMBShareURL = "not-a-share"
	badBody, _ := json.Marshal(badCfg)
	badRec := httptest.NewRecorder()
	handler.ServeHTTP(badRec, httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewReader(badBody)))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid SMBShareURL, got %d", badRec.Code)
	}
}

func TestMulticastWaveAutoStartForceStartAndCancel(t *testing.T) {
	root := t.TempDir()
	imgDir := filepath.Join(root, "images")
	mcDir := filepath.Join(root, "plugins", "multicast")
	_ = os.MkdirAll(imgDir, 0o755)
	_ = os.MkdirAll(mcDir, 0o755)
	_ = os.WriteFile(filepath.Join(imgDir, "lab.img.zst"), []byte("ZST-DATA"), 0o644)
	_ = os.WriteFile(filepath.Join(mcDir, "udp-sender"), []byte("fake-bin"), 0o755)

	scanner := NewScanner(root)
	var mu sync.Mutex
	var launchedSpecs []deploy.CommandSpec
	releaseWave := make(chan struct{})
	waveStarted := make(chan struct{}, 4)

	mcAdapter := NewMulticastProcessAdapter(scanner, func(ctx context.Context, spec deploy.CommandSpec, _ func(string)) error {
		mu.Lock()
		launchedSpecs = append(launchedSpecs, spec)
		mu.Unlock()
		waveStarted <- struct{}{}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-releaseWave:
			return nil
		}
	}, nil)
	qm := NewQueueManager(QueueOptions{
		ConfigStore:   NewConfigStore(protocol.DHCPModeProxy, protocol.DefaultDeployConfig(), nil),
		Scanner:       scanner,
		Multicast:     mcAdapter,
		ServerIP:      "172.168.2.207",
		InterfaceName: "eth0",
	})

	handler := NewHTTPHandler(qm, scanner, HTTPOptions{
		ServerIP:      "172.168.2.207",
		InterfaceName: "eth0",
		HTTPPort:      8080,
	})
	defer handler.Close()

	// Reject invalid multicast bitrate and odd port
	badMC := protocol.DefaultDeployConfig()
	badMC.MulticastEnabled = true
	badMC.MulticastPortBase = 9001
	if err := qm.UpdateConfig(badMC); err == nil {
		t.Fatalf("expected odd MulticastPortBase to fail validation")
	}
	badMC.MulticastPortBase = 9000
	badMC.MulticastMaxBitrate = "fast!!"
	if err := qm.UpdateConfig(badMC); err == nil {
		t.Fatalf("expected invalid MulticastMaxBitrate to fail validation")
	}

	// Enable Multicast with MinClients = 2
	cfg := protocol.DefaultDeployConfig()
	cfg.ImageName = "lab.img.zst"
	cfg.MulticastEnabled = true
	cfg.MulticastMinClients = 2
	cfg.MulticastWaitSec = 25
	cfg.MulticastPortBase = 9000
	cfg.MulticastMaxBitrate = "800m"
	if err := qm.UpdateConfig(cfg); err != nil {
		t.Fatalf("UpdateConfig multicast failed: %v", err)
	}

	regClient := func(mac, ip string) string {
		st := qm.RegisterClient(protocol.ClientRegistration{
			MAC:      mac,
			IP:       ip,
			Firmware: protocol.FirmwareUEFI,
			Disks:    []protocol.DiskInfo{{Path: "/dev/sda", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "sata"}},
		})
		return st.ID
	}

	c1 := regClient("aa:bb:cc:00:00:01", "172.168.2.11")
	c2 := regClient("aa:bb:cc:00:00:02", "172.168.2.12")
	c3 := regClient("aa:bb:cc:00:00:03", "172.168.2.13")

	// Approving 1st client keeps it queued waiting for 2nd client
	if err := qm.ApproveClient(c1, "/dev/sda", ""); err != nil {
		t.Fatal(err)
	}
	st1, _ := qm.GetClient(c1)
	if st1.State != protocol.StateQueued {
		t.Fatalf("client 1 state = %s, want queued (waiting for min_clients=2)", st1.State)
	}

	// Approving 2nd client auto-starts wave-1 for both!
	if err := qm.ApproveClient(c2, "/dev/sda", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waveStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for wave-1 udp-sender to start")
	}

	poll1, err := qm.PollClient(c1, "http://172.168.2.207:8080")
	if err != nil || poll1.Task == nil || poll1.Task.Multicast == nil {
		t.Fatalf("expected client 1 to receive Multicast task, got poll=%+v err=%v", poll1, err)
	}
	if !poll1.Task.Multicast.StreamToEngine || poll1.Task.Multicast.PortBase != 9000 || poll1.Task.Multicast.ServerIP != "172.168.2.207" {
		t.Fatalf("unexpected multicast task: %+v", poll1.Task.Multicast)
	}

	// Approving 3rd client while wave-1 is active holds it in waitQueue
	if err := qm.ApproveClient(c3, "/dev/sda", ""); err != nil {
		t.Fatal(err)
	}
	st3, _ := qm.GetClient(c3)
	if st3.State != protocol.StateQueued {
		t.Fatalf("client 3 should stay queued while wave-1 active, got %s", st3.State)
	}

	// Cancel wave-1 via HTTP API
	cancelRec := httptest.NewRecorder()
	handler.ServeHTTP(cancelRec, httptest.NewRequest(http.MethodPost, protocol.RouteMulticastCancel, nil))
	if cancelRec.Code != http.StatusOK {
		t.Fatalf("POST /api/multicast/cancel status=%d body=%s", cancelRec.Code, cancelRec.Body.String())
	}

	// Force-start wave-2 for the single waiting client (c3) via HTTP API
	startRec := httptest.NewRecorder()
	handler.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, protocol.RouteMulticastStart, nil))
	if startRec.Code != http.StatusOK {
		t.Fatalf("POST /api/multicast/start status=%d body=%s", startRec.Code, startRec.Body.String())
	}
	select {
	case <-waveStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for wave-2 udp-sender to start")
	}

	st3After, _ := qm.GetClient(c3)
	if st3After.State != protocol.StateDeploying {
		t.Fatalf("client 3 state after force-start = %s, want deploying", st3After.State)
	}

	close(releaseWave)
	// Wait briefly for wave-2 goroutine exit
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap := qm.Snapshot("172.168.2.207", "eth0", 8080, true)
		if !snap.Multicast.Active {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if qm.Snapshot("172.168.2.207", "eth0", 8080, true).Multicast.Active {
		t.Fatalf("expected multicast status inactive after wave-2 exited")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(launchedSpecs) != 2 {
		t.Fatalf("expected 2 udp-sender runs, got %d", len(launchedSpecs))
	}
	if !strings.Contains(launchedSpecs[0].String(), "--max-bitrate 800m") || !strings.Contains(launchedSpecs[0].String(), "--min-receivers 2") {
		t.Fatalf("unexpected wave-1 command: %s", launchedSpecs[0].String())
	}
}

func TestMulticastLaunchFailureRollsBackClientsToQueued(t *testing.T) {
	root := t.TempDir()
	imgDir := filepath.Join(root, "images")
	_ = os.MkdirAll(imgDir, 0o755)
	_ = os.WriteFile(filepath.Join(imgDir, "lab.img.zst"), []byte("ZST-DATA"), 0o644)

	// Deliberately provide no udp-sender binary and isolate PATH so BinaryStatus fails.
	t.Setenv("PATH", t.TempDir())
	scanner := NewScanner(root)
	mcAdapter := NewMulticastProcessAdapter(scanner, nil, nil)

	cfg := protocol.DefaultDeployConfig()
	cfg.ImageName = "lab.img.zst"
	cfg.MulticastEnabled = true
	cfg.MulticastMinClients = 3

	qm := NewQueueManager(QueueOptions{
		ConfigStore:   NewConfigStore(protocol.DHCPModeProxy, cfg, nil),
		Scanner:       scanner,
		Multicast:     mcAdapter,
		ServerIP:      "172.168.2.207",
		InterfaceName: "eth0",
	})

	st := qm.RegisterClient(protocol.ClientRegistration{
		MAC:      "aa:bb:cc:11:22:33",
		IP:       "172.168.2.50",
		Firmware: protocol.FirmwareUEFI,
		Disks:    []protocol.DiskInfo{{Path: "/dev/sda", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "sata"}},
	})
	if err := qm.ApproveClient(st.ID, "/dev/sda", ""); err != nil {
		t.Fatal(err)
	}

	if _, _, err := qm.ForceStartMulticast(); err == nil {
		t.Fatalf("expected ForceStartMulticast to fail when udp-sender is unavailable")
	}

	after, ok := qm.GetClient(st.ID)
	if !ok {
		t.Fatalf("client disappeared after launch rollback")
	}
	if after.State != protocol.StateQueued || after.QueuePosition != 1 {
		t.Fatalf("expected client rolled back to queued pos 1, got state=%s pos=%d", after.State, after.QueuePosition)
	}
	snap := qm.Snapshot("172.168.2.207", "eth0", 8080, true)
	if snap.Multicast.Active || snap.Multicast.LastError == "" {
		t.Fatalf("expected inactive multicast with LastError recorded, got %+v", snap.Multicast)
	}
}

func encodeTestUTF16MultiSZ(entries []string) []byte {
	var u16 []uint16
	for _, s := range entries {
		u16 = append(u16, utf16.Encode([]rune(s))...)
		u16 = append(u16, 0)
	}
	u16 = append(u16, 0)
	buf := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(buf[i*2:i*2+2], v)
	}
	return buf
}

func TestWindowsLanmanShareRegistryParsers(t *testing.T) {
	raw := encodeTestUTF16MultiSZ([]string{
		"CSCFlags=0",
		"MaxUses=4294967295",
		`Path=D:\Dự án\lan-deploy\images`,
		"Permissions=0",
		"ShareName=images",
		"Type=0",
	})
	entries := DecodeUTF16MultiSZ(raw)
	sh, ok := ParseWindowsLanmanShareMultiSZ("images", entries)
	if !ok {
		t.Fatalf("expected disk share parsed from REG_MULTI_SZ, got ok=false (entries=%v)", entries)
	}
	if sh.Name != "images" || sh.Path != `D:\Dự án\lan-deploy\images` {
		t.Fatalf("unexpected share = %+v", sh)
	}

	// Admin share ($), printer share (Type=1), and special share (Type=0x80000000) must be filtered out
	if _, ok := ParseWindowsLanmanShareMultiSZ("C$", []string{`Path=C:\`, "Type=0"}); ok {
		t.Fatal("expected C$ admin share to be skipped")
	}
	if _, ok := ParseWindowsLanmanShareMultiSZ("Printer1", []string{`Path=C:\spool`, "Type=1"}); ok {
		t.Fatal("expected printer share (Type=1) to be skipped")
	}
	if _, ok := ParseWindowsLanmanShareMultiSZ("IPC", []string{`Path=C:\ipc`, "Type=2147483648"}); ok {
		t.Fatal("expected special share (Type=0x80000000) to be skipped")
	}
}

func TestSMBDetectorDoesNotPoisonCacheOnTransientErrorAndResolvesSymlinks(t *testing.T) {
	now := time.Date(2026, 12, 18, 6, 45, 0, 0, time.UTC)
	calls := 0
	var nextShares []LocalSMBShare
	var nextErr error

	det := &SMBDetector{
		ttl:   15 * time.Second,
		nowFn: func() time.Time { return now },
		goos:  "windows",
		listSharesErrFn: func() ([]LocalSMBShare, error) {
			calls++
			return nextShares, nextErr
		},
	}

	imgDir := filepath.Join(t.TempDir(), "images")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Cold-start timeout must NOT be cached for 15 seconds.
	nextErr = context.DeadlineExceeded
	info1 := det.Detect("192.168.50.1", imgDir)
	if info1.DetectedURL != "" || calls != 1 {
		t.Fatalf("first call got url=%q calls=%d", info1.DetectedURL, calls)
	}

	// 2. Immediate retry succeeds and caches the share.
	nextErr = nil
	nextShares = []LocalSMBShare{{Name: "images", Path: imgDir}}
	info2 := det.Detect("192.168.50.1", imgDir)
	if info2.DetectedURL != "//192.168.50.1/images" || calls != 2 {
		t.Fatalf("second call got url=%q calls=%d, want //192.168.50.1/images and 2 calls", info2.DetectedURL, calls)
	}

	// 3. After TTL expires, transient failure retains last known good shares instead of flipping to unshared.
	now = now.Add(20 * time.Second)
	nextErr = errors.New("temporary WMI error")
	nextShares = nil
	info3 := det.Detect("192.168.50.1", imgDir)
	if info3.DetectedURL != "//192.168.50.1/images" || calls != 3 {
		t.Fatalf("stale-fallback call got url=%q calls=%d, want preserved //192.168.50.1/images", info3.DetectedURL, calls)
	}

	// 4. Symlinked imagesDir still matches the real shared directory path.
	realRoot := t.TempDir()
	realImg := filepath.Join(realRoot, "real-images")
	if err := os.MkdirAll(realImg, 0o755); err != nil {
		t.Fatal(err)
	}
	linkImg := filepath.Join(realRoot, "images-link")
	if err := os.Symlink(realImg, linkImg); err == nil {
		symDet := &SMBDetector{
			ttl:   time.Minute,
			nowFn: func() time.Time { return now },
			goos:  "linux",
			listSharesErrFn: func() ([]LocalSMBShare, error) {
				return []LocalSMBShare{{Name: "images", Path: realImg}}, nil
			},
		}
		got := symDet.Detect("192.168.50.1", linkImg)
		if got.DetectedURL != "//192.168.50.1/images" {
			t.Fatalf("symlink imagesDir match = %q, want //192.168.50.1/images", got.DetectedURL)
		}
	}
}
