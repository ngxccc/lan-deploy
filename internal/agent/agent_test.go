package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
	"lan-deploy/internal/mcast"
)

func buildTestREGFHive(body []byte) []byte {
	hive := make([]byte, 4096+len(body))
	copy(hive[0:4], "regf")
	binary.LittleEndian.PutUint32(hive[4:8], 1)
	binary.LittleEndian.PutUint32(hive[8:12], 1)
	binary.LittleEndian.PutUint32(hive[20:24], 1)
	binary.LittleEndian.PutUint32(hive[24:28], 3)
	binary.LittleEndian.PutUint32(hive[36:40], 0x20)
	copy(hive[4096:], body)
	if err := deploy.UpdateREGFChecksum(hive); err != nil {
		panic(err)
	}
	return hive
}

func buildTestUEFIBCDTemplate() []byte {
	phDisk, _ := deploy.EncodeWindowsGUID(deploy.PlaceholderUEFIDiskGUID)
	phPart, _ := deploy.EncodeWindowsGUID(deploy.PlaceholderUEFIPartGUID)
	var body bytes.Buffer
	body.WriteString("hbin")
	body.Write(make([]byte, 32))
	body.Write(phPart[:])
	body.Write(make([]byte, 16))
	body.Write(phDisk[:])
	return buildTestREGFHive(body.Bytes())
}

func buildTestLegacyBCDTemplate() []byte {
	elem := make([]byte, 88)
	binary.LittleEndian.PutUint32(elem[0x10:0x14], 0x00000006)
	binary.LittleEndian.PutUint32(elem[0x18:0x1C], 0x00000048)
	binary.LittleEndian.PutUint64(elem[0x20:0x28], deploy.PlaceholderMBROffset)
	binary.LittleEndian.PutUint32(elem[0x30:0x34], 0x00000001)
	binary.LittleEndian.PutUint32(elem[0x38:0x3C], deploy.PlaceholderMBRSignature)

	var body bytes.Buffer
	body.WriteString("hbin")
	body.Write(make([]byte, 28))
	body.Write(elem)
	return buildTestREGFHive(body.Bytes())
}

type testControlServer struct {
	srv      *httptest.Server
	mu       sync.Mutex
	updates  []contract.ProgressUpdate
	task     *contract.DeployTask
	unixTime int64
	bcdData  []byte
	bcdCode  int
}

func newTestControlServer(t *testing.T, task *contract.DeployTask, unixTime int64, bcdCode int, bcdData []byte) *testControlServer {
	t.Helper()
	ts := &testControlServer{
		task:     task,
		unixTime: unixTime,
		bcdCode:  bcdCode,
		bcdData:  bcdData,
	}
	mux := http.NewServeMux()
	mux.HandleFunc(contract.RouteClientsRegister, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "02:00:00:00:00:11"})
	})
	mux.HandleFunc(contract.RouteClientsPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/poll") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(contract.PollResponse{
				State:          contract.StateDeploying,
				Task:           ts.task,
				ServerUnixTime: ts.unixTime,
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/progress") {
			var upd contract.ProgressUpdate
			if err := json.NewDecoder(r.Body).Decode(&upd); err == nil {
				ts.mu.Lock()
				ts.updates = append(ts.updates, upd)
				ts.mu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	})
	peStub := make([]byte, 0x48)
	peStub[0], peStub[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(peStub[0x3C:0x40], 0x40)
	copy(peStub[0x40:0x44], []byte{'P', 'E', 0, 0})
	copy(peStub[0x44:], []byte("TEST"))
	peSum := sha256.Sum256(peStub)
	peHex := hex.EncodeToString(peSum[:])

	mux.HandleFunc(contract.RouteWinRunnerMeta, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(contract.RunnerArtifactMeta{
			OS:           "windows",
			Arch:         "amd64",
			Version:      "test",
			Available:    true,
			SizeBytes:    int64(len(peStub)),
			SHA256:       peHex,
			DownloadPath: contract.RouteWinRunnerBinary,
			Source:       "test",
		})
	})
	mux.HandleFunc(contract.RouteWinRunnerBinary, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(contract.HeaderRunnerSHA256, peHex)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(peStub)
	})
	mux.HandleFunc(contract.RouteBootBCDPrefix, func(w http.ResponseWriter, r *http.Request) {
		if ts.bcdCode != http.StatusOK {
			http.Error(w, "bcd error", ts.bcdCode)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(ts.bcdData)
	})
	ts.srv = httptest.NewServer(mux)
	t.Cleanup(ts.srv.Close)
	return ts
}

func (ts *testControlServer) lastState() contract.ClientState {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if len(ts.updates) == 0 {
		return ""
	}
	return ts.updates[len(ts.updates)-1].State
}

// recordingHost wraps DryRunHost to observe command specs, mounts, and lifecycle ordering.
type recordingHost struct {
	*DryRunHost
	mu                sync.Mutex
	events            []string
	runCommands       []deploy.CommandSpec
	streamCommands    []deploy.CommandSpec
	mountedSMB        string
	mountedSMBUser    string
	mountedSMBPass    string
	mountedNTFS       []string
	lastRestoreSpec   deploy.CommandSpec
	onRestoreTick     func()
	onBeforeUmountWin func(winMount string)
}

func (r *recordingHost) record(ev string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *recordingHost) Run(ctx context.Context, spec deploy.CommandSpec) ([]byte, error) {
	r.mu.Lock()
	r.runCommands = append(r.runCommands, spec)
	r.mu.Unlock()
	r.record("run:" + spec.Name)
	return r.DryRunHost.Run(ctx, spec)
}

func (r *recordingHost) RunStream(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
	r.mu.Lock()
	r.streamCommands = append(r.streamCommands, spec)
	r.lastRestoreSpec = spec
	r.mu.Unlock()
	r.record("restore")
	if r.onRestoreTick != nil {
		r.onRestoreTick()
	}
	return r.DryRunHost.RunStream(ctx, spec, onLine)
}

func (r *recordingHost) MountSMB(ctx context.Context, shareURL, username, password, mountPoint string) (func(), error) {
	r.mu.Lock()
	r.mountedSMB = shareURL
	r.mountedSMBUser = username
	r.mountedSMBPass = password
	r.mu.Unlock()
	r.record("mount-smb:" + shareURL)
	unmount, err := r.DryRunHost.MountSMB(ctx, shareURL, username, password, mountPoint)
	return func() {
		r.record("umount-smb")
		if unmount != nil {
			unmount()
		}
	}, err
}

func (r *recordingHost) MountNTFS(ctx context.Context, device, mountPoint string) (func(), error) {
	r.mu.Lock()
	r.mountedNTFS = append(r.mountedNTFS, device)
	r.mu.Unlock()
	r.record("mount-ntfs:" + device)
	unmount, err := r.DryRunHost.MountNTFS(ctx, device, mountPoint)
	return func() {
		if r.onBeforeUmountWin != nil && filepath.Base(mountPoint) == "mnt-win" {
			r.onBeforeUmountWin(mountPoint)
		}
		r.record("umount-ntfs:" + device)
		if unmount != nil {
			unmount()
		}
	}, err
}

func (r *recordingHost) MountFAT(ctx context.Context, device, mountPoint string) (func(), error) {
	r.record("mount-fat:" + device)
	unmount, err := r.DryRunHost.MountFAT(ctx, device, mountPoint)
	return func() {
		r.record("umount-fat:" + device)
		if unmount != nil {
			unmount()
		}
	}, err
}

type recordingTransport struct {
	*DryRunTransport
	mu                  sync.Mutex
	downloadedImage     string
	streamedURL         string
	multicastStreamWave string
	multicastRecvDest   string
	openStreamErr       error
}

func (r *recordingTransport) DownloadFile(ctx context.Context, rawURL, destPath string, mode os.FileMode, onProgress func(written, total int64, mbps float64)) error {
	if strings.Contains(rawURL, "/images/") {
		r.mu.Lock()
		r.downloadedImage = destPath
		r.mu.Unlock()
	}
	return r.DryRunTransport.DownloadFile(ctx, rawURL, destPath, mode, onProgress)
}

func (r *recordingTransport) OpenStream(ctx context.Context, rawURL string) (io.ReadCloser, int64, error) {
	r.mu.Lock()
	r.streamedURL = rawURL
	err := r.openStreamErr
	r.mu.Unlock()
	if err != nil {
		return nil, 0, err
	}
	return r.DryRunTransport.OpenStream(ctx, rawURL)
}

func (r *recordingTransport) OpenMulticastStream(ctx context.Context, clientID string, task *contract.MulticastTask) (io.ReadCloser, error) {
	r.mu.Lock()
	if task != nil {
		r.multicastStreamWave = task.SessionID
	}
	r.mu.Unlock()
	return r.DryRunTransport.OpenMulticastStream(ctx, clientID, task)
}

func (r *recordingTransport) ReceiveMulticastFile(ctx context.Context, clientID string, task *contract.MulticastTask, destPath string, onProgress func(written, total int64, mbps float64)) error {
	r.mu.Lock()
	r.multicastRecvDest = destPath
	r.mu.Unlock()
	return r.DryRunTransport.ReceiveMulticastFile(ctx, clientID, task, destPath, onProgress)
}

func TestAgentRunnerDryRunUEFIAndLegacyWithRealBCD(t *testing.T) {
	cases := []struct {
		name         string
		firmware     contract.FirmwareMode
		bcdURL       string
		bcdData      []byte
		disk         contract.DiskInfo
		wantBootTool string
	}{
		{
			name:         "UEFI_GPT",
			firmware:     contract.FirmwareUEFI,
			bcdURL:       contract.RouteBootBCDUEFI,
			bcdData:      buildTestUEFIBCDTemplate(),
			disk:         contract.DiskInfo{Path: "/dev/nvme0n1", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "nvme"},
			wantBootTool: "efibootmgr",
		},
		{
			name:         "Legacy_MBR",
			firmware:     contract.FirmwareLegacy,
			bcdURL:       contract.RouteBootBCDLegacy,
			bcdData:      buildTestLegacyBCDTemplate(),
			disk:         contract.DiskInfo{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"},
			wantBootTool: "ms-sys",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := &contract.DeployTask{
				TaskID:           "task-" + tc.name,
				ImageName:        "win10.tbi",
				ImageURL:         "/images/win10.tbi",
				ImageSizeBytes:   2 * 1024 * 1024 * 1024,
				Engine:           contract.EngineTeraByte,
				TBIImagePartID:   "0x1",
				PluginURL:        "/plugins/imagel",
				TargetDisk:       tc.disk.Path,
				Firmware:         tc.firmware,
				LayoutMode:       contract.LayoutSplitCD,
				CSizeGB:          100,
				AllowScaleDown:   true,
				BCDTemplateURL:   tc.bcdURL,
				AssignedHostname: "LAB-PC01",
				SyncRTC:          true,
				PostAction:       contract.PostActionIdle,
			}
			ctrl := newTestControlServer(t, task, 1734300000, http.StatusOK, tc.bcdData)

			fakeClock := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
			var clockMu sync.Mutex
			nowFn := func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return fakeClock
			}

			rec := &recordingHost{
				DryRunHost: &DryRunHost{
					MockMAC:   "02:00:00:00:00:11",
					MockDisks: []contract.DiskInfo{tc.disk},
				},
				onRestoreTick: func() {
					clockMu.Lock()
					fakeClock = fakeClock.Add(95 * time.Second)
					clockMu.Unlock()
				},
			}

			runner, err := NewRunner(RunnerConfig{
				ServerURL:    ctrl.srv.URL,
				WorkDir:      t.TempDir(),
				MockFirmware: string(tc.firmware),
				DryRun:       true,
				PollInterval: 10 * time.Millisecond,
				HTTPClient:   ctrl.srv.Client(),
				Now:          nowFn,
			}, rec, &DryRunTransport{HTTPClient: ctrl.srv.Client()})
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}

			if err := runner.Run(context.Background()); err != nil {
				t.Fatalf("runner.Run(%s) failed: %v", tc.name, err)
			}
			if got := ctrl.lastState(); got != contract.StateCompleted {
				t.Fatalf("final server state = %s, want completed", got)
			}

			var sawDate, sawHWClock, sawBootTool, sawHivex bool
			for _, spec := range rec.runCommands {
				switch spec.String() {
				case "date -s @1734300095":
					sawDate = true
				case "hwclock --systohc --utc":
					sawHWClock = true
				}
				if spec.Name == tc.wantBootTool {
					sawBootTool = true
				}
				if spec.Name == "hivexregedit" {
					sawHivex = true
				}
			}
			if !sawDate || !sawHWClock {
				t.Errorf("expected RTC commands date -s @1734300095 and hwclock --systohc --utc; runs=%v", rec.runCommands)
			}
			if !sawBootTool {
				t.Errorf("expected %s to run through CommandRunner; runs=%v", tc.wantBootTool, rec.runCommands)
			}
			if !sawHivex {
				t.Errorf("expected hivexregedit to run through CommandRunner; runs=%v", rec.runCommands)
			}

			ctrl.mu.Lock()
			prevPct := -1.0
			for _, upd := range ctrl.updates {
				if upd.ProgressPercent < prevPct {
					t.Errorf("progress regressed from %.1f to %.1f at step %q", prevPct, upd.ProgressPercent, upd.CurrentStep)
				}
				prevPct = upd.ProgressPercent
			}
			ctrl.mu.Unlock()

			syncIdx := -1
			lastUmountIdx := -1
			for i, ev := range rec.events {
				if strings.HasPrefix(ev, "umount-ntfs:") || strings.HasPrefix(ev, "umount-fat:") {
					lastUmountIdx = i
				}
				if ev == "run:sync" {
					syncIdx = i
				}
			}
			if syncIdx < 0 || lastUmountIdx < 0 || lastUmountIdx > syncIdx {
				t.Errorf("expected unmounts before run:sync; events=%v", rec.events)
			}
		})
	}
}

func TestDryRunBCDErrorHandlingSemantics(t *testing.T) {
	baseTask := func() *contract.DeployTask {
		return &contract.DeployTask{
			TaskID:           "task-bcd",
			ImageName:        "win10.img.zst",
			ImageURL:         "/images/win10.img.zst",
			Engine:           contract.EnginePartclone,
			Firmware:         contract.FirmwareUEFI,
			LayoutMode:       contract.LayoutFullC,
			CSizeGB:          100,
			AllowScaleDown:   true,
			BCDTemplateURL:   contract.RouteBootBCDUEFI,
			AssignedHostname: "PC-02",
			PostAction:       contract.PostActionIdle,
		}
	}

	ctrl404 := newTestControlServer(t, baseTask(), 1734300000, http.StatusNotFound, nil)
	r404, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrl404.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		DryRun:       true,
		HTTPClient:   ctrl404.srv.Client(),
	}, &DryRunHost{MockMAC: "02:00:00:00:00:11"}, nil)
	if err := r404.Run(context.Background()); err != nil {
		t.Fatalf("expected 404 BCD template to skip cleanly in dry-run, got: %v", err)
	}
	if ctrl404.lastState() != contract.StateCompleted {
		t.Fatalf("expected completed on 404 skip, got %s", ctrl404.lastState())
	}

	ctrl500 := newTestControlServer(t, baseTask(), 1734300000, http.StatusInternalServerError, nil)
	r500, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrl500.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		DryRun:       true,
		HTTPClient:   ctrl500.srv.Client(),
	}, &DryRunHost{MockMAC: "02:00:00:00:00:11"}, nil)
	if err := r500.Run(context.Background()); err == nil {
		t.Fatalf("expected HTTP 500 BCD error to fail in dry-run")
	}
	if ctrl500.lastState() != contract.StateFailed {
		t.Fatalf("expected failed state on HTTP 500 BCD, got %s", ctrl500.lastState())
	}

	ctrlBad := newTestControlServer(t, baseTask(), 1734300000, http.StatusOK, []byte("corrupt-not-regf"))
	rBad, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlBad.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		DryRun:       true,
		HTTPClient:   ctrlBad.srv.Client(),
	}, &DryRunHost{MockMAC: "02:00:00:00:00:11"}, nil)
	if err := rBad.Run(context.Background()); err == nil {
		t.Fatalf("expected corrupt BCD hive to fail in dry-run")
	}
	if ctrlBad.lastState() != contract.StateFailed {
		t.Fatalf("expected failed state on corrupt BCD hive, got %s", ctrlBad.lastState())
	}

	deadSrv := httptest.NewServer(http.NewServeMux())
	deadURL := deadSrv.URL + contract.RouteBootBCDUEFI
	deadSrv.Close()
	rDead, _ := NewRunner(RunnerConfig{
		ServerURL:  deadSrv.URL,
		DryRun:     true,
		HTTPClient: &http.Client{Timeout: 2 * time.Second},
	}, &DryRunHost{}, nil)
	if _, skipped, err := rDead.fetchBCDTemplate(context.Background(), deadURL); err == nil || skipped {
		t.Fatalf("expected transport error on unreachable BCD server, got skipped=%v err=%v", skipped, err)
	}
}

func TestLiveHostFreeBytesAtMissingSubdirAndDryRunNilCtx(t *testing.T) {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		missingSubdir := filepath.Join(t.TempDir(), "images", "nested")
		free := (&LiveHost{}).FreeBytesAt(missingSubdir)
		if free == 0 {
			t.Fatalf("LiveHost.FreeBytesAt(%s) = 0, want > 0 via existing parent statfs", missingSubdir)
		}
	}

	dry := &DryRunHost{StepDelay: time.Millisecond}
	if err := dry.RunStream(context.TODO(), deploy.CommandSpec{Name: "wimapply"}, nil); err != nil {
		t.Fatalf("DryRunHost.RunStream(nil ctx, StepDelay>0) failed: %v", err)
	}
}

func TestDryRunValidationAndStagingPaths(t *testing.T) {
	// 1. Disk too small (<32 GiB) fails identically in dry-run
	taskSmall := &contract.DeployTask{
		TaskID:         "task-small",
		ImageName:      "win10.wim",
		ImageURL:       "/images/win10.wim",
		Engine:         contract.EngineWimlib,
		Firmware:       contract.FirmwareUEFI,
		LayoutMode:     contract.LayoutFullC,
		AllowScaleDown: true,
	}
	ctrlSmall := newTestControlServer(t, taskSmall, 1734300000, http.StatusNotFound, nil)
	rSmall, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlSmall.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		DryRun:       true,
		HTTPClient:   ctrlSmall.srv.Client(),
	}, &DryRunHost{
		MockDisks: []contract.DiskInfo{{
			Path: "/dev/sda", SizeBytes: 16 * 1024 * 1024 * 1024, Transport: "sata",
		}},
	}, nil)
	if err := rSmall.Run(context.Background()); err == nil {
		t.Fatalf("expected error for 16 GiB disk in dry-run")
	}

	// 2. Invalid hostname fails identically in dry-run
	taskBadHost := &contract.DeployTask{
		TaskID:           "task-badhost",
		ImageName:        "win10.wim",
		ImageURL:         "/images/win10.wim",
		Engine:           contract.EngineWimlib,
		Firmware:         contract.FirmwareLegacy,
		LayoutMode:       contract.LayoutFullC,
		AllowScaleDown:   true,
		AssignedHostname: "INVALID_NAME_123456!",
	}
	ctrlHost := newTestControlServer(t, taskBadHost, 1734300000, http.StatusNotFound, nil)
	rHost, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlHost.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		DryRun:       true,
		HTTPClient:   ctrlHost.srv.Client(),
	}, &DryRunHost{}, nil)
	if err := rHost.Run(context.Background()); err == nil {
		t.Fatalf("expected error for invalid hostname in dry-run")
	}

	// 3. Low RAM + Split C:+D: stages image on D: partition
	taskLowRAM := &contract.DeployTask{
		TaskID:         "task-lowram",
		ImageName:      "big.tbi",
		ImageURL:       "/images/big.tbi",
		ImageSizeBytes: 8 * 1024 * 1024 * 1024, // 8 GiB
		Engine:         contract.EngineTeraByte,
		Firmware:       contract.FirmwareLegacy,
		LayoutMode:     contract.LayoutSplitCD,
		CSizeGB:        100,
		AllowScaleDown: true,
	}
	ctrlLowRAM := newTestControlServer(t, taskLowRAM, 1734300000, http.StatusNotFound, nil)
	recLowRAMHost := &recordingHost{
		DryRunHost: &DryRunHost{
			FreeBytes: 512 * 1024 * 1024, // only 512 MiB tmpfs free
		},
	}
	recLowRAMTransport := &recordingTransport{
		DryRunTransport: &DryRunTransport{HTTPClient: ctrlLowRAM.srv.Client()},
	}
	rLowRAM, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlLowRAM.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		DryRun:       true,
		HTTPClient:   ctrlLowRAM.srv.Client(),
	}, recLowRAMHost, recLowRAMTransport)
	if err := rLowRAM.Run(context.Background()); err != nil {
		t.Fatalf("low-RAM D: staging failed: %v", err)
	}
	if !strings.Contains(recLowRAMTransport.downloadedImage, "mnt-stage-d") {
		t.Errorf("expected image staged under mnt-stage-d, got %q", recLowRAMTransport.downloadedImage)
	}

	// 4. Low RAM + Full C: (no D: partition) fails with clear message
	taskLowRAMFullC := *taskLowRAM
	taskLowRAMFullC.LayoutMode = contract.LayoutFullC
	ctrlLowRAMFullC := newTestControlServer(t, &taskLowRAMFullC, 1734300000, http.StatusNotFound, nil)
	rLowRAMFullC, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlLowRAMFullC.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		DryRun:       true,
		HTTPClient:   ctrlLowRAMFullC.srv.Client(),
	}, &DryRunHost{FreeBytes: 512 * 1024 * 1024}, nil)
	if err := rLowRAMFullC.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "insufficient RAM/tmpfs") {
		t.Fatalf("expected insufficient RAM/tmpfs error for Full C:, got: %v", err)
	}

	// 5. SMB share path mounts SMB and skips HTTP image download
	taskSMB := &contract.DeployTask{
		TaskID:         "task-smb",
		ImageName:      "win10.tbi",
		SMBShareURL:    "//192.168.10.1/images",
		SMBUsername:    "LAB\\deploy",
		SMBPassword:    "s3cr3t",
		Engine:         contract.EngineTeraByte,
		Firmware:       contract.FirmwareLegacy,
		LayoutMode:     contract.LayoutFullC,
		AllowScaleDown: true,
	}
	ctrlSMB := newTestControlServer(t, taskSMB, 1734300000, http.StatusNotFound, nil)
	recSMBHost := &recordingHost{DryRunHost: &DryRunHost{}}
	recSMBTransport := &recordingTransport{DryRunTransport: &DryRunTransport{HTTPClient: ctrlSMB.srv.Client()}}
	rSMB, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlSMB.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		DryRun:       true,
		HTTPClient:   ctrlSMB.srv.Client(),
	}, recSMBHost, recSMBTransport)
	if err := rSMB.Run(context.Background()); err != nil {
		t.Fatalf("SMB path failed: %v", err)
	}
	if recSMBHost.mountedSMB != "//192.168.10.1/images" || recSMBHost.mountedSMBUser != "LAB\\deploy" || recSMBHost.mountedSMBPass != "s3cr3t" || recSMBTransport.downloadedImage != "" {
		t.Errorf("expected SMB mount with credentials and no HTTP download; smb=%q user=%q dl=%q",
			recSMBHost.mountedSMB, recSMBHost.mountedSMBUser, recSMBTransport.downloadedImage)
	}
}

func TestAgentRunnerPostInstallDryRunAndPendingHandoff(t *testing.T) {
	baseTask := func() *contract.DeployTask {
		return &contract.DeployTask{
			TaskID:           "task-postinstall",
			ImageName:        "win10.wim",
			ImageURL:         "/images/win10.wim",
			Engine:           contract.EngineWimlib,
			Firmware:         contract.FirmwareUEFI,
			LayoutMode:       contract.LayoutFullC,
			AllowScaleDown:   true,
			AssignedHostname: "PC-10",
			SyncRTC:          true,
			PostAction:       contract.PostActionReboot,
			PostInstall: contract.PostInstallConfig{
				Enabled:       true,
				Hook:          contract.PostInstallHookRunOnce,
				NICDriverPack: "nic.zip",
				DriverPack:    "all-drivers.zip",
				DriverTool:    "SDIO_R752",
				Scripts:       []string{"01-apps.ps1"},
				RebootAfter:   true,
			},
		}
	}

	t.Run("dry-run stages real manifest/lan-deploy-agent.exe/hook in temp winMount and completes at 100%", func(t *testing.T) {
		ctrl := newTestControlServer(t, baseTask(), 1734300000, http.StatusNotFound, nil)
		var stagedManifest deploy.PostInstallManifest
		var stagedFilesOK bool
		rec := &recordingHost{
			DryRunHost: &DryRunHost{},
			onBeforeUmountWin: func(winMount string) {
				stageDir := filepath.Join(winMount, "ProgramData", deploy.PostInstallDirName)
				raw, err := os.ReadFile(filepath.Join(stageDir, "manifest.json"))
				if err != nil {
					return
				}
				if err := json.Unmarshal(raw, &stagedManifest); err != nil {
					return
				}
				if _, err := os.Stat(filepath.Join(stageDir, deploy.PostInstallWindowsExeName)); err != nil {
					return
				}
				if _, err := os.Stat(filepath.Join(stageDir, "postinstall.ps1")); !os.IsNotExist(err) {
					return
				}
				if _, err := os.Stat(filepath.Join(stageDir, "postinstall.cmd")); !os.IsNotExist(err) {
					return
				}
				stagedFilesOK = true
			},
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			DryRun:       true,
			HTTPClient:   ctrl.srv.Client(),
		}, rec, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatalf("runner.Run failed: %v", err)
		}
		if got := ctrl.lastState(); got != contract.StateCompleted {
			t.Fatalf("expected StateCompleted in dry-run, got %s", got)
		}
		if !stagedFilesOK || stagedManifest.DriverPack != "all-drivers.zip" || stagedManifest.DriverTool != "SDIO_R752" {
			t.Fatalf("expected real Post-Install staging files in temp winMount; ok=%v manifest=%+v", stagedFilesOK, stagedManifest)
		}
		hivexIdx, umountIdx := -1, -1
		for i, ev := range rec.events {
			if ev == "run:hivexregedit" {
				hivexIdx = i
			}
			if strings.HasPrefix(ev, "umount-ntfs:") {
				umountIdx = i
			}
		}
		if hivexIdx < 0 || umountIdx < 0 || hivexIdx > umountIdx {
			t.Fatalf("expected hivexregedit (post-install RunOnce) before umount-ntfs; events=%v", rec.events)
		}
	})

	t.Run("live mode handoff finishes at StatePostInstall 99%", func(t *testing.T) {
		ctrl := newTestControlServer(t, baseTask(), 1734300000, http.StatusNotFound, nil)
		rec := &recordingHost{DryRunHost: &DryRunHost{}}
		// Download the real PE runner over HTTP while keeping the dummy image restore dry-run.
		transport := &liveRunnerHybridTransport{
			dry:  &DryRunTransport{HTTPClient: ctrl.srv.Client()},
			live: &HTTPArtifactTransport{HTTPClient: ctrl.srv.Client()},
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			DryRun:       false, // live Post-Install handoff policy exercised directly via host seam
			HTTPClient:   ctrl.srv.Client(),
		}, rec, transport)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatalf("runner.Run failed: %v", err)
		}
		ctrl.mu.Lock()
		last := ctrl.updates[len(ctrl.updates)-1]
		ctrl.mu.Unlock()
		if last.State != contract.StatePostInstall || last.ProgressPercent != 99 {
			t.Fatalf("expected final StatePostInstall at 99%%, got state=%s pct=%.1f", last.State, last.ProgressPercent)
		}
	})

	t.Run("invalid post-install config fails and sends ProgressPercent=-1", func(t *testing.T) {
		badTask := baseTask()
		badTask.PostInstall.DriverPack = "../escape.zip"
		ctrl := newTestControlServer(t, badTask, 1734300000, http.StatusNotFound, nil)
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			DryRun:       true,
			HTTPClient:   ctrl.srv.Client(),
		}, &DryRunHost{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err == nil {
			t.Fatalf("expected invalid post-install config to fail")
		}
		ctrl.mu.Lock()
		last := ctrl.updates[len(ctrl.updates)-1]
		ctrl.mu.Unlock()
		if last.State != contract.StateFailed || last.ProgressPercent != -1 {
			t.Fatalf("expected StateFailed with ProgressPercent=-1, got state=%s pct=%.1f", last.State, last.ProgressPercent)
		}
	})
}

type liveRunnerHybridTransport struct {
	dry  *DryRunTransport
	live *HTTPArtifactTransport
}

func (t *liveRunnerHybridTransport) ReceiveMulticastProbe(ctx context.Context, clientID string, task *contract.MulticastTask) (mcast.ReceiverStats, error) {
	return t.dry.ReceiveMulticastProbe(ctx, clientID, task)
}

func (t *liveRunnerHybridTransport) FetchBytes(ctx context.Context, rawURL string) ([]byte, error) {
	return t.dry.FetchBytes(ctx, rawURL)
}

func (t *liveRunnerHybridTransport) OpenStream(ctx context.Context, rawURL string) (io.ReadCloser, int64, error) {
	return t.dry.OpenStream(ctx, rawURL)
}

func (t *liveRunnerHybridTransport) OpenMulticastStream(ctx context.Context, clientID string, task *contract.MulticastTask) (io.ReadCloser, error) {
	return t.dry.OpenMulticastStream(ctx, clientID, task)
}

func (t *liveRunnerHybridTransport) ReceiveMulticastFile(ctx context.Context, clientID string, task *contract.MulticastTask, destPath string, onProgress func(written, total int64, mbps float64)) error {
	return t.dry.ReceiveMulticastFile(ctx, clientID, task, destPath, onProgress)
}

func (t *liveRunnerHybridTransport) DownloadFile(ctx context.Context, rawURL, destPath string, mode os.FileMode, onProgress func(written, total int64, mbps float64)) error {
	if strings.Contains(rawURL, contract.RouteWinRunnerBinary) {
		return t.live.DownloadFile(ctx, rawURL, destPath, mode, onProgress)
	}
	return t.dry.DownloadFile(ctx, rawURL, destPath, mode, onProgress)
}

func TestLiveApplyPostInstallDownloadsNICZipOntoWindowsPartition(t *testing.T) {
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("intel/e1d68x64.inf")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("[Version]\r\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	peStub := make([]byte, 0x48)
	peStub[0], peStub[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(peStub[0x3C:0x40], 0x40)
	copy(peStub[0x40:0x44], []byte{'P', 'E', 0, 0})
	copy(peStub[0x44:], []byte("LIVE"))
	peSum := sha256.Sum256(peStub)
	peHex := hex.EncodeToString(peSum[:])

	mux := http.NewServeMux()
	mux.HandleFunc(contract.RouteWinRunnerMeta, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(contract.RunnerArtifactMeta{
			OS:           "windows",
			Arch:         "amd64",
			Version:      "test",
			Available:    true,
			SizeBytes:    int64(len(peStub)),
			SHA256:       peHex,
			DownloadPath: contract.RouteWinRunnerBinary,
		})
	})
	mux.HandleFunc(contract.RouteWinRunnerBinary, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(contract.HeaderRunnerSHA256, peHex)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(peStub)
	})
	mux.HandleFunc(contract.RoutePostInstallPrefix+"drivers/nic-intel.zip", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(zipBuf.Bytes())
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	winMount := t.TempDir()
	if err := os.MkdirAll(filepath.Join(winMount, "Windows", "Setup", "Scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(winMount, "ProgramData"), 0o755); err != nil {
		t.Fatal(err)
	}

	runner, err := NewRunner(RunnerConfig{
		ServerURL:  srv.URL,
		DryRun:     false,
		HTTPClient: srv.Client(),
	}, &LiveHost{}, &HTTPArtifactTransport{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}

	pending, err := runner.applyPostInstall(context.Background(), winMount, deploy.PostInstallStageRequest{
		ClientID:  "c-live",
		ServerURL: srv.URL,
		Config: contract.PostInstallConfig{
			Enabled:       true,
			Hook:          contract.PostInstallHookSetupComplete,
			NICDriverPack: "nic-intel.zip",
			DriverPack:    "all-drivers.zip",
		},
	})
	if err != nil {
		t.Fatalf("applyPostInstall failed: %v", err)
	}
	if !pending {
		t.Fatalf("expected pending=true")
	}

	stageDir := filepath.Join(winMount, "ProgramData", deploy.PostInstallDirName)
	if _, err := os.Stat(filepath.Join(stageDir, deploy.PostInstallWindowsExeName)); err != nil {
		t.Fatalf("expected staged lan-deploy-agent.exe: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stageDir, ".lan-deploy-agent.exe.tmp")); !os.IsNotExist(err) {
		t.Fatalf("expected temporary .lan-deploy-agent.exe.tmp to be removed")
	}
	for _, legacy := range []string{"postinstall.ps1", "postinstall.cmd"} {
		if _, err := os.Stat(filepath.Join(stageDir, legacy)); !os.IsNotExist(err) {
			t.Fatalf("legacy file %q must not be staged", legacy)
		}
	}
	if _, err := os.Stat(filepath.Join(stageDir, "nic-drivers", "intel", "e1d68x64.inf")); err != nil {
		t.Fatalf("expected extracted NIC driver inf: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stageDir, ".nic-pack.zip")); !os.IsNotExist(err) {
		t.Fatalf("expected temporary .nic-pack.zip to be removed after extraction")
	}
	if _, err := os.Stat(filepath.Join(winMount, "Windows", "Setup", "Scripts", "SetupComplete.cmd")); err != nil {
		t.Fatalf("expected SetupComplete.cmd hook: %v", err)
	}
}

func TestLiveApplyPostInstallFailsStrictlyWhenRunnerMissingOrCorrupt(t *testing.T) {
	t.Run("fails when server reports runner unavailable", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc(contract.RouteWinRunnerMeta, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(contract.RunnerArtifactMeta{
				OS: "windows", Arch: "amd64", Available: false, DownloadPath: contract.RouteWinRunnerBinary,
			})
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		winMount := t.TempDir()
		_ = os.MkdirAll(filepath.Join(winMount, "ProgramData"), 0o755)
		runner, err := NewRunner(RunnerConfig{ServerURL: srv.URL, DryRun: false, HTTPClient: srv.Client()}, &LiveHost{}, &HTTPArtifactTransport{HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		_, err = runner.applyPostInstall(context.Background(), winMount, deploy.PostInstallStageRequest{
			ClientID:  "c-missing",
			ServerURL: srv.URL,
			Config:    contract.PostInstallConfig{Enabled: true, Hook: contract.PostInstallHookSetupComplete, DriverPack: "all.zip"},
		})
		if err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("expected strict unavailable error, got %v", err)
		}
	})

	t.Run("fails when runner SHA-256 mismatches metadata", func(t *testing.T) {
		peStub := make([]byte, 0x48)
		peStub[0], peStub[1] = 'M', 'Z'
		binary.LittleEndian.PutUint32(peStub[0x3C:0x40], 0x40)
		copy(peStub[0x40:0x44], []byte{'P', 'E', 0, 0})

		mux := http.NewServeMux()
		mux.HandleFunc(contract.RouteWinRunnerMeta, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(contract.RunnerArtifactMeta{
				OS: "windows", Arch: "amd64", Available: true, SizeBytes: int64(len(peStub)),
				SHA256: strings.Repeat("a", 64), DownloadPath: contract.RouteWinRunnerBinary,
			})
		})
		mux.HandleFunc(contract.RouteWinRunnerBinary, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(peStub)
		})
		srv := httptest.NewServer(mux)
		defer srv.Close()

		winMount := t.TempDir()
		_ = os.MkdirAll(filepath.Join(winMount, "ProgramData"), 0o755)
		runner, err := NewRunner(RunnerConfig{ServerURL: srv.URL, DryRun: false, HTTPClient: srv.Client()}, &LiveHost{}, &HTTPArtifactTransport{HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		_, err = runner.applyPostInstall(context.Background(), winMount, deploy.PostInstallStageRequest{
			ClientID:  "c-corrupt",
			ServerURL: srv.URL,
			Config:    contract.PostInstallConfig{Enabled: true, Hook: contract.PostInstallHookSetupComplete, DriverPack: "all.zip"},
		})
		if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
			t.Fatalf("expected SHA-256 mismatch error, got %v", err)
		}
	})
}

func TestPollForTaskStopsCleanlyOnStatePostInstall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(contract.PollResponse{
			State:          contract.StatePostInstall,
			ServerUnixTime: 1734300000,
		})
	}))
	defer srv.Close()

	runner, err := NewRunner(RunnerConfig{
		ServerURL:    srv.URL,
		DryRun:       true,
		PollInterval: 5 * time.Millisecond,
		HTTPClient:   srv.Client(),
	}, &DryRunHost{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = runner.PollForTask(context.Background(), "aa-bb-cc-dd-ee-01")
	if err == nil || !strings.Contains(err.Error(), "Windows post-install") {
		t.Fatalf("expected PollForTask to exit cleanly on StatePostInstall, got err=%v", err)
	}
}

func TestLiveApplyPostInstallCleansPartialNICDownloadOnError(t *testing.T) {
	peStub := make([]byte, 0x48)
	peStub[0], peStub[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(peStub[0x3C:0x40], 0x40)
	copy(peStub[0x40:0x44], []byte{'P', 'E', 0, 0})
	peSum := sha256.Sum256(peStub)
	peHex := hex.EncodeToString(peSum[:])

	mux := http.NewServeMux()
	mux.HandleFunc(contract.RouteWinRunnerMeta, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(contract.RunnerArtifactMeta{
			OS: "windows", Arch: "amd64", Version: "test", Available: true,
			SizeBytes: int64(len(peStub)), SHA256: peHex, DownloadPath: contract.RouteWinRunnerBinary,
		})
	})
	mux.HandleFunc(contract.RouteWinRunnerBinary, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(peStub)
	})
	mux.HandleFunc(contract.RoutePostInstallPrefix, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial-zip-bytes"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	winMount := t.TempDir()
	if err := os.MkdirAll(filepath.Join(winMount, "ProgramData"), 0o755); err != nil {
		t.Fatal(err)
	}
	runner, err := NewRunner(RunnerConfig{
		ServerURL:  srv.URL,
		DryRun:     false,
		HTTPClient: srv.Client(),
	}, &LiveHost{}, &HTTPArtifactTransport{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner.applyPostInstall(context.Background(), winMount, deploy.PostInstallStageRequest{
		ClientID:  "c-interrupted",
		ServerURL: srv.URL,
		Config: contract.PostInstallConfig{
			Enabled:       true,
			Hook:          contract.PostInstallHookSetupComplete,
			NICDriverPack: "nic-broken.zip",
		},
	})
	if err == nil {
		t.Fatalf("expected error on truncated NIC download")
	}
	tmpZip := filepath.Join(winMount, "ProgramData", deploy.PostInstallDirName, ".nic-pack.zip")
	if _, statErr := os.Stat(tmpZip); !os.IsNotExist(statErr) {
		t.Fatalf("expected partial .nic-pack.zip to be removed on download failure")
	}
}

type failOncePartitionHost struct {
	*DryRunHost
	mu    sync.Mutex
	calls int
}

func (a *failOncePartitionHost) Run(ctx context.Context, spec deploy.CommandSpec) ([]byte, error) {
	if spec.Name == "sgdisk" {
		a.mu.Lock()
		a.calls++
		c := a.calls
		a.mu.Unlock()
		if c == 1 {
			return nil, fmt.Errorf("command %q failed: exec: \"sgdisk\": executable file not found in $PATH", spec.String())
		}
	}
	return a.DryRunHost.Run(ctx, spec)
}

func TestAgentRunnerLoopPreservesFailedAndRetriesOnApprove(t *testing.T) {
	var mu sync.Mutex
	registerCalls := 0
	pollCalls := 0
	state := contract.StateDeploying
	lastErr := ""
	attempt := 0
	return404Once := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == contract.RouteClientsRegister:
			registerCalls++
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "aa-bb-cc-dd-ee-99"})
		case strings.HasSuffix(r.URL.Path, "/poll"):
			pollCalls++
			if return404Once {
				return404Once = false
				w.WriteHeader(http.StatusNotFound)
				return
			}
			resp := contract.PollResponse{State: state, ServerUnixTime: 1700000000}
			if state == contract.StateDeploying {
				attempt++
				imgPath := "/images/fail.wim"
				if attempt >= 2 {
					imgPath = "/images/ok.wim"
				}
				resp.Task = &contract.DeployTask{
					TaskID:         fmt.Sprintf("task-%d", attempt),
					ImageURL:       imgPath,
					ImageName:      filepath.Base(imgPath),
					Engine:         contract.EngineWimlib,
					TargetDisk:     "/dev/sda",
					Firmware:       contract.FirmwareUEFI,
					LayoutMode:     contract.LayoutSplitCD,
					CSizeGB:        100,
					AllowScaleDown: true,
					PostAction:     contract.PostActionIdle,
				}
			} else if state == contract.StateFailed && pollCalls >= 3 {
				// Simulate operator clicking Approve after observing failed state across polls.
				state = contract.StateDeploying
			}
			_ = json.NewEncoder(w).Encode(resp)
		case strings.HasSuffix(r.URL.Path, "/progress"):
			var upd contract.ProgressUpdate
			_ = json.NewDecoder(r.Body).Decode(&upd)
			if upd.State != "" {
				state = upd.State
			}
			if upd.ErrorMessage != "" {
				lastErr = upd.ErrorMessage
			}
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/images/fail.wim":
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/images/ok.wim":
			_, _ = w.Write([]byte("WIM-OK"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	workDir := t.TempDir()
	dry := &DryRunHost{
		MockMAC: "aa:bb:cc:dd:ee:99",
		MockDisks: []contract.DiskInfo{
			{Path: "/dev/sda", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "sata", Removable: false},
		},
		StepDelay: time.Millisecond,
	}
	runner, err := NewRunner(RunnerConfig{
		ServerURL:     srv.URL,
		WorkDir:       workDir,
		MockFirmware:  "uefi",
		DryRun:        true,
		PollInterval:  10 * time.Millisecond,
		RetryInterval: 10 * time.Millisecond,
		HTTPClient:    srv.Client(),
	}, &failOncePartitionHost{DryRunHost: dry}, nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := runner.RunLoop(ctx); err != nil {
		t.Fatalf("RunLoop failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if registerCalls != 1 {
		t.Fatalf("expected exactly 1 Register call (no re-register after deploy failure), got %d", registerCalls)
	}
	if attempt != 2 {
		t.Fatalf("expected 2 deploy attempts (1 fail + 1 retry), got %d", attempt)
	}
	if lastErr == "" {
		t.Fatalf("expected initial failure error to be reported")
	}
	if state != contract.StateCompleted {
		t.Fatalf("final state = %s, want completed", state)
	}
}

func TestSMBHelpersNormalizeAndCredentials(t *testing.T) {
	if got := contract.NormalizeSMBShareURL(`\\172.168.2.207\images\`); got != "//172.168.2.207/images" {
		t.Fatalf("NormalizeSMBShareURL UNC = %q", got)
	}
	if got := contract.NormalizeSMBShareURL("SMB://172.168.2.207/images/"); got != "//172.168.2.207/images" {
		t.Fatalf("NormalizeSMBShareURL smb:// = %q", got)
	}

	cred, err := BuildSMBCredentialsContent(`WORKGROUP\deploy`, "pass#123")
	if err != nil {
		t.Fatalf("BuildSMBCredentialsContent domain user: %v", err)
	}
	want := "domain=WORKGROUP\nusername=deploy\npassword=pass#123\n"
	if cred != want {
		t.Fatalf("cred = %q, want %q", cred, want)
	}

	plainCred, err := BuildSMBCredentialsContent("admin", "secret")
	if err != nil {
		t.Fatalf("BuildSMBCredentialsContent plain user: %v", err)
	}
	if plainCred != "username=admin\npassword=secret\n" {
		t.Fatalf("plainCred = %q", plainCred)
	}

	if _, err := BuildSMBCredentialsContent("bad\nuser", "x"); err == nil {
		t.Fatalf("expected newline in username to be rejected")
	}
	if _, err := BuildSMBCredentialsContent("user", "bad\npass"); err == nil {
		t.Fatalf("expected newline in password to be rejected")
	}
}

func TestAgentRunnerPartcloneDirectHTTPStreamingZeroStaging(t *testing.T) {
	task := &contract.DeployTask{
		TaskID:         "task-stream",
		ImageName:      "win11.img.zst",
		ImageURL:       "/images/win11.img.zst",
		ImageSizeBytes: 12 * 1024 * 1024 * 1024, // 12 GiB > tiny tmpfs below, proving zero staging!
		Engine:         contract.EnginePartclone,
		Firmware:       contract.FirmwareUEFI,
		LayoutMode:     contract.LayoutFullC,
		AllowScaleDown: true,
		PostAction:     contract.PostActionIdle,
	}
	ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
	recHost := &recordingHost{
		DryRunHost: &DryRunHost{
			FreeBytes: 128 * 1024 * 1024, // only 128 MiB RAM free, yet Full C: succeeds via streaming
		},
	}
	recTransport := &recordingTransport{
		DryRunTransport: &DryRunTransport{HTTPClient: ctrl.srv.Client()},
	}
	runner, err := NewRunner(RunnerConfig{
		ServerURL:    ctrl.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		DryRun:       true,
		HTTPClient:   ctrl.srv.Client(),
	}, recHost, recTransport)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("direct HTTP streaming failed: %v", err)
	}
	if recTransport.downloadedImage != "" {
		t.Fatalf("expected zero-staging streaming without DownloadFile, got %q", recTransport.downloadedImage)
	}
	if !strings.HasSuffix(recTransport.streamedURL, "/images/win11.img.zst") {
		t.Fatalf("expected OpenStream on /images/win11.img.zst, got %q", recTransport.streamedURL)
	}
	if recHost.lastRestoreSpec.Name != "partclone.ntfs" || recHost.lastRestoreSpec.PipeFrom == nil || recHost.lastRestoreSpec.PipeFrom.Name != "zstd" || recHost.lastRestoreSpec.PipeFrom.StdinReader == nil {
		t.Fatalf("unexpected streaming restore spec: %#v", recHost.lastRestoreSpec)
	}
	if ctrl.lastState() != contract.StateCompleted {
		t.Fatalf("final state = %s, want completed", ctrl.lastState())
	}
}

func TestAgentRunnerMulticastStreamAndSeekableWave(t *testing.T) {
	t.Run("partclone native Go multicast direct stream", func(t *testing.T) {
		task := &contract.DeployTask{
			TaskID:         "task-mcast-pc",
			ImageName:      "lab.img.zst",
			ImageURL:       "/images/lab.img.zst",
			ImageSizeBytes: 10 * 1024 * 1024 * 1024,
			Engine:         contract.EnginePartclone,
			Firmware:       contract.FirmwareUEFI,
			LayoutMode:     contract.LayoutFullC,
			AllowScaleDown: true,
			PostAction:     contract.PostActionIdle,
			Multicast: &contract.MulticastTask{
				SessionID:      "wave-1",
				ServerIP:       "172.168.2.207",
				GroupAddr:      "239.255.100.1",
				PortBase:       9000,
				StreamToEngine: true,
			},
		}
		ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
		recHost := &recordingHost{
			DryRunHost: &DryRunHost{
				FreeBytes: 128 * 1024 * 1024,
			},
		}
		recTransport := &recordingTransport{
			DryRunTransport: &DryRunTransport{HTTPClient: ctrl.srv.Client()},
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			DryRun:       true,
			HTTPClient:   ctrl.srv.Client(),
		}, recHost, recTransport)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatalf("multicast partclone stream failed: %v", err)
		}
		if recTransport.downloadedImage != "" || recTransport.multicastRecvDest != "" || recTransport.streamedURL != "" {
			t.Fatalf("expected native Go multicast stream without download/staging; dl=%q recv=%q httpStream=%q",
				recTransport.downloadedImage, recTransport.multicastRecvDest, recTransport.streamedURL)
		}
		if recTransport.multicastStreamWave != "wave-1" {
			t.Fatalf("expected OpenMulticastStream for wave-1, got %q", recTransport.multicastStreamWave)
		}
		if recHost.lastRestoreSpec.Name != "partclone.ntfs" || recHost.lastRestoreSpec.PipeFrom == nil || recHost.lastRestoreSpec.PipeFrom.Name != "zstd" || recHost.lastRestoreSpec.PipeFrom.StdinReader == nil {
			t.Fatalf("expected native Go stream -> zstd | partclone.ntfs, got %#v", recHost.lastRestoreSpec)
		}
	})

	t.Run("terabyte seekable multicast wave stages on D when RAM is low", func(t *testing.T) {
		task := &contract.DeployTask{
			TaskID:         "task-mcast-tbi",
			ImageName:      "NVT.TBI",
			ImageURL:       "/images/NVT.TBI",
			ImageSizeBytes: 13 * 1024 * 1024 * 1024,
			Engine:         contract.EngineTeraByte,
			Firmware:       contract.FirmwareLegacy,
			LayoutMode:     contract.LayoutSplitCD,
			CSizeGB:        100,
			AllowScaleDown: true,
			PostAction:     contract.PostActionIdle,
			Multicast: &contract.MulticastTask{
				SessionID:      "wave-2",
				ServerIP:       "172.168.2.207",
				PortBase:       9000,
				StreamToEngine: false,
			},
		}
		ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
		recHost := &recordingHost{
			DryRunHost: &DryRunHost{
				FreeBytes: 512 * 1024 * 1024,
			},
		}
		recTransport := &recordingTransport{
			DryRunTransport: &DryRunTransport{HTTPClient: ctrl.srv.Client()},
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "legacy",
			DryRun:       true,
			HTTPClient:   ctrl.srv.Client(),
		}, recHost, recTransport)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatalf("multicast seekable wave failed: %v", err)
		}
		if !strings.Contains(recTransport.multicastRecvDest, "mnt-stage-d") {
			t.Fatalf("expected multicast file staged on D:, got %q", recTransport.multicastRecvDest)
		}
		if recTransport.downloadedImage != "" {
			t.Fatalf("expected multicast receive without HTTP download, got %q", recTransport.downloadedImage)
		}
		if ctrl.lastState() != contract.StateCompleted {
			t.Fatalf("final state = %s, want completed", ctrl.lastState())
		}
	})
}

func TestHasKernelFilesystem(t *testing.T) {
	sample := "nodev\tsysfs\nnodev\ttmpfs\n\text4\nnodev\tcifs\n"
	if !deploy.HasKernelFilesystem(sample, "cifs") {
		t.Fatal("expected cifs to be detected")
	}
	if !deploy.HasKernelFilesystem(sample, "ext4") {
		t.Fatal("expected ext4 to be detected")
	}
	if deploy.HasKernelFilesystem(sample, "smb3") {
		t.Fatal("did not expect smb3 to be detected")
	}
	if deploy.HasKernelFilesystem("nodev\tsysfs\nnodev\ttmpfs\n", "cifs") {
		t.Fatal("did not expect cifs when absent")
	}
}

type smbFailPartitionGuardHost struct {
	*DryRunHost
	partitioned bool
	smbErr      error
}

func (a *smbFailPartitionGuardHost) Run(ctx context.Context, spec deploy.CommandSpec) ([]byte, error) {
	if spec.Name == "wipefs" || spec.Name == "sgdisk" || spec.Name == "sfdisk" {
		a.partitioned = true
	}
	return a.DryRunHost.Run(ctx, spec)
}

func (a *smbFailPartitionGuardHost) MountSMB(context.Context, string, string, string, string) (func(), error) {
	return nil, a.smbErr
}

func TestExecuteDeployment_DoesNotWipeDiskWhenSMBMountOrHTTPStreamFails(t *testing.T) {
	t.Run("SMB mount failure leaves disk untouched", func(t *testing.T) {
		task := &contract.DeployTask{
			TaskID:         "task-smb-fail-guard",
			ImageName:      "NVT.TBI",
			ImageURL:       "/images/NVT.TBI",
			ImageSizeBytes: 13 * 1024 * 1024 * 1024,
			Engine:         contract.EngineTeraByte,
			Firmware:       contract.FirmwareUEFI,
			LayoutMode:     contract.LayoutSplitCD,
			CSizeGB:        100,
			AllowScaleDown: true,
			PostAction:     contract.PostActionIdle,
			SMBShareURL:    "//172.168.2.203/images",
		}
		ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
		guard := &smbFailPartitionGuardHost{
			DryRunHost: &DryRunHost{},
			smbErr:     fmt.Errorf("cifs kernel module unavailable"),
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			DryRun:       true,
			HTTPClient:   ctrl.srv.Client(),
		}, guard, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err == nil {
			t.Fatal("expected deployment to fail when SMB mount fails")
		}
		if guard.partitioned {
			t.Fatal("ExecutePlan must NOT wipe the target disk when SMB mount fails")
		}
	})

	t.Run("Partclone HTTP stream open failure leaves disk untouched", func(t *testing.T) {
		task := &contract.DeployTask{
			TaskID:         "task-stream-fail-guard",
			ImageName:      "win11.img.zst",
			ImageURL:       "/images/missing.img.zst",
			Engine:         contract.EnginePartclone,
			Firmware:       contract.FirmwareUEFI,
			LayoutMode:     contract.LayoutFullC,
			AllowScaleDown: true,
			PostAction:     contract.PostActionIdle,
		}
		ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
		guard := &smbFailPartitionGuardHost{DryRunHost: &DryRunHost{}}
		transport := &recordingTransport{
			DryRunTransport: &DryRunTransport{HTTPClient: ctrl.srv.Client()},
			openStreamErr:   errors.New("GET /images/missing.img.zst returned HTTP 404"),
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			DryRun:       true,
			HTTPClient:   ctrl.srv.Client(),
		}, guard, transport)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err == nil {
			t.Fatal("expected deployment to fail when HTTP stream open fails")
		}
		if guard.partitioned {
			t.Fatal("ExecutePlan must NOT wipe the target disk when HTTP image stream fails to open")
		}
	})
}

func TestLiveMountSMBRealSamba(t *testing.T) {
	shareURL := strings.TrimSpace(os.Getenv("LAN_DEPLOY_SMB_TEST_URL"))
	if shareURL == "" {
		t.Skip("set LAN_DEPLOY_SMB_TEST_URL to run real smbd MountSMB integration test")
	}
	user := os.Getenv("LAN_DEPLOY_SMB_TEST_USER")
	pass := os.Getenv("LAN_DEPLOY_SMB_TEST_PASS")
	expectedFile := strings.TrimSpace(os.Getenv("LAN_DEPLOY_SMB_TEST_FILE"))
	expectedContent := os.Getenv("LAN_DEPLOY_SMB_TEST_CONTENT")

	host := &LiveHost{Logf: t.Logf}
	mntDir := filepath.Join(t.TempDir(), "mnt-smb")
	unmount, err := host.MountSMB(context.Background(), shareURL, user, pass, mntDir)
	if err != nil {
		t.Fatalf("LiveHost.MountSMB(%q) failed: %v", shareURL, err)
	}
	defer unmount()

	if expectedFile != "" {
		got, err := os.ReadFile(filepath.Join(mntDir, expectedFile))
		if err != nil {
			t.Fatalf("read %s from mounted SMB share: %v", expectedFile, err)
		}
		if expectedContent != "" && string(got) != expectedContent {
			t.Fatalf("SMB file content = %q, want %q", string(got), expectedContent)
		}
	}

	// Verify wrong password fails cleanly with a non-nil error.
	badMnt := filepath.Join(t.TempDir(), "mnt-smb-bad")
	if badUnmount, err := host.MountSMB(context.Background(), shareURL, user, pass+"-wrong", badMnt); err == nil {
		if badUnmount != nil {
			badUnmount()
		}
		t.Fatal("expected MountSMB with wrong password to fail")
	}
}

func TestStartDeployHeartbeatSendsKeepaliveProgress(t *testing.T) {
	var hits int
	var lastUpdate contract.ProgressUpdate
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/progress") {
			var upd contract.ProgressUpdate
			if err := json.NewDecoder(r.Body).Decode(&upd); err == nil {
				mu.Lock()
				lastUpdate = upd
				hits++
				mu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	rec := &recordingHost{}
	runner, err := NewRunner(RunnerConfig{
		ServerURL:         srv.URL,
		HeartbeatInterval: 15 * time.Millisecond,
		HTTPClient:        srv.Client(),
	}, rec, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	stop := runner.startDeployHeartbeat(context.Background(), "client-hb-1", nil)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := hits
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()

	mu.Lock()
	n := hits
	got := lastUpdate
	mu.Unlock()
	if n == 0 {
		t.Fatalf("expected at least one keepalive heartbeat POST to /progress")
	}
	if got.ClientID != "client-hb-1" || got.State != "" || got.ProgressPercent != -1 || got.SpeedMBps != -1 {
		t.Fatalf("unexpected heartbeat payload: %+v", got)
	}
}

func TestStartDeployHeartbeat_CancelsOnHTTP409(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()

	runner, err := NewRunner(RunnerConfig{
		ServerURL:         srv.URL,
		HeartbeatInterval: 10 * time.Millisecond,
		HTTPClient:        srv.Client(),
	}, &recordingHost{}, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	taskCtx, cancelTask := context.WithCancel(context.Background())
	defer cancelTask()
	stop := runner.startDeployHeartbeat(taskCtx, "client-cancel-1", cancelTask)
	defer stop()

	select {
	case <-taskCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("expected HTTP 409 heartbeat response to cancel active task context")
	}
}

type sgdiskStubHost struct {
	*DryRunHost
	handler func(spec deploy.CommandSpec) ([]byte, error)
}

func (h *sgdiskStubHost) Run(ctx context.Context, spec deploy.CommandSpec) ([]byte, error) {
	if spec.Name == "sgdisk" && h.handler != nil {
		return h.handler(spec)
	}
	return h.DryRunHost.Run(ctx, spec)
}

func TestResolveOnDiskUEFIGUIDs_IsolatesWindowsAndESPPartitions(t *testing.T) {
	const (
		planDisk = "11111111-1111-4111-8111-111111111111"
		planWin  = "22222222-2222-4222-8222-222222222222"
		planESP  = "33333333-3333-4333-8333-333333333333"
		diskReal = "aaaa1111-2222-4333-8444-555555555555"
		winReal  = "bbbb1111-2222-4333-8444-555555555555"
		espReal  = "cccc1111-2222-4333-8444-555555555555"
	)

	plan := &deploy.PartitionPlan{
		Firmware:         contract.FirmwareUEFI,
		DiskPath:         "/dev/sda",
		DiskGUID:         planDisk,
		WindowsPartIndex: 3,
		WindowsPartGUID:  planWin,
		ESPPartPath:      "/dev/sda1",
		ESPPartGUID:      planESP,
	}

	t.Run("distinct on-disk GUIDs queried per partition", func(t *testing.T) {
		host := &sgdiskStubHost{
			DryRunHost: &DryRunHost{},
			handler: func(spec deploy.CommandSpec) ([]byte, error) {
				joined := strings.Join(spec.Args, " ")
				switch joined {
				case "-p -i 3 /dev/sda":
					return []byte("Disk identifier (GUID): " + diskReal + "\nPartition unique GUID: " + winReal + "\n"), nil
				case "-i 1 /dev/sda":
					return []byte("Partition unique GUID: " + espReal + "\n"), nil
				default:
					return nil, fmt.Errorf("unexpected sgdisk args: %s", joined)
				}
			},
		}
		r, err := NewRunner(RunnerConfig{ServerURL: "http://127.0.0.1:8080"}, host, nil)
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		gotDisk, gotWin, gotESP := r.resolveOnDiskUEFIGUIDs(context.Background(), plan)
		if gotDisk != diskReal || gotWin != winReal || gotESP != espReal {
			t.Fatalf("got (%s, %s, %s), want (%s, %s, %s)", gotDisk, gotWin, gotESP, diskReal, winReal, espReal)
		}
	})

	t.Run("failed Windows partition read never overwrites winPartGUID with ESP GUID", func(t *testing.T) {
		host := &sgdiskStubHost{
			DryRunHost: &DryRunHost{},
			handler: func(spec deploy.CommandSpec) ([]byte, error) {
				joined := strings.Join(spec.Args, " ")
				switch joined {
				case "-p -i 3 /dev/sda":
					return nil, fmt.Errorf("partition 3 missing")
				case "-i 1 /dev/sda":
					return []byte("Partition unique GUID: " + espReal + "\n"), nil
				default:
					return nil, fmt.Errorf("unexpected sgdisk args: %s", joined)
				}
			},
		}
		r, err := NewRunner(RunnerConfig{ServerURL: "http://127.0.0.1:8080"}, host, nil)
		if err != nil {
			t.Fatalf("NewRunner: %v", err)
		}
		gotDisk, gotWin, gotESP := r.resolveOnDiskUEFIGUIDs(context.Background(), plan)
		if gotDisk != planDisk || gotWin != planWin || gotESP != espReal {
			t.Fatalf("got (%s, %s, %s), want (%s, %s, %s)", gotDisk, gotWin, gotESP, planDisk, planWin, espReal)
		}
	})
}

func TestCountingReaderWindowedSpeedReflectsDropImmediately(t *testing.T) {
	cur := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	cr := &countingReader{
		r:       strings.NewReader(""),
		started: cur,
		now:     func() time.Time { return cur },
	}

	// First 5 seconds: 250 MiB received -> 50 MB/s instant and avg.
	cr.bytes = 250 * 1024 * 1024
	cur = cur.Add(5 * time.Second)
	w1, inst1, avg1 := cr.Sample()
	if w1 != 250*1024*1024 || inst1 < 49.5 || inst1 > 50.5 || avg1 < 49.5 || avg1 > 50.5 {
		t.Fatalf("window 1 got written=%d inst=%.2f avg=%.2f, want 250MiB / 50.0 / 50.0", w1, inst1, avg1)
	}

	// Next 5 seconds: only 10 MiB received -> instant drops to 2 MB/s while cumulative avg is 26 MB/s.
	cr.bytes += 10 * 1024 * 1024
	cur = cur.Add(5 * time.Second)
	w2, inst2, avg2 := cr.Sample()
	if w2 != 260*1024*1024 || inst2 < 1.9 || inst2 > 2.1 || avg2 < 25.5 || avg2 > 26.5 {
		t.Fatalf("window 2 got written=%d inst=%.2f avg=%.2f, want 260MiB / 2.0 / 26.0", w2, inst2, avg2)
	}
}

type streamLinesHost struct {
	*DryRunHost
	lines  []string
	onLine func(i int)
}

func (h *streamLinesHost) RunStream(_ context.Context, _ deploy.CommandSpec, onLine func(string)) error {
	for i, ln := range h.lines {
		if h.onLine != nil {
			h.onLine(i)
		}
		onLine(ln)
	}
	return nil
}

func TestRunEngineWithProgressPrefersPerClientNetSpeedAndLogsNetAndDisk(t *testing.T) {
	var mu sync.Mutex
	var updates []contract.ProgressUpdate
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upd contract.ProgressUpdate
		if err := json.NewDecoder(r.Body).Decode(&upd); err == nil {
			mu.Lock()
			updates = append(updates, upd)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cur := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	netCounter := &countingReader{
		r:       strings.NewReader(""),
		started: cur,
		now:     func() time.Time { return cur },
	}

	host := &streamLinesHost{
		DryRunHost: &DryRunHost{},
		lines: []string{
			"Elapsed: 00:00:05, Remaining: 00:00:05, Completed: 50.0%, Rate: 95.0MB/s",
			"Elapsed: 00:00:10, Remaining: 00:00:00, Completed: 100.0%, Rate: 90.0MB/s",
		},
		onLine: func(i int) {
			cur = cur.Add(5 * time.Second)
			if i == 0 {
				netCounter.bytes = 50 * 1024 * 1024 // 10 MB/s net
			} else {
				netCounter.bytes += 15 * 1024 * 1024 // 3 MB/s net
			}
		},
	}

	var logs []string
	r, err := NewRunner(RunnerConfig{
		ServerURL:  srv.URL,
		HTTPClient: srv.Client(),
		Logf: func(format string, args ...interface{}) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	}, host, nil)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	r.now = func() time.Time { return cur }

	if err := r.runEngineWithProgress(context.Background(), "client-speed", deploy.CommandSpec{Name: "partclone.ntfs"}, 8, "Streaming & restoring", netCounter, nil); err != nil {
		t.Fatalf("runEngineWithProgress: %v", err)
	}

	joinedLogs := strings.Join(logs, "\n")
	if !strings.Contains(joinedLogs, "net 10.0 MB/s") || !strings.Contains(joinedLogs, "disk 95.0 MB/s") {
		t.Fatalf("expected net 10.0 MB/s and disk 95.0 MB/s in logs, got:\n%s", joinedLogs)
	}
	if !strings.Contains(joinedLogs, "net 3.0 MB/s") || !strings.Contains(joinedLogs, "finished:") {
		t.Fatalf("expected instant net drop to 3.0 MB/s and completion summary in logs, got:\n%s", joinedLogs)
	}

	mu.Lock()
	gotUpdates := append([]contract.ProgressUpdate(nil), updates...)
	mu.Unlock()
	if len(gotUpdates) == 0 {
		t.Fatalf("expected at least one ProgressUpdate")
	}
	for _, u := range gotUpdates {
		if u.SpeedMBps > 15.0 {
			t.Fatalf("expected ProgressUpdate SpeedMBps to report per-client net speed (<=15 MB/s), not inflated disk speed: %+v", u)
		}
	}
}

func TestExecuteDeploymentLogsStartMountsAndTimings(t *testing.T) {
	task := &contract.DeployTask{
		TaskID:         "task-trace-legacy",
		ImageName:      "win10.img.zst",
		ImageURL:       "/images/win10.img.zst",
		ImageSizeBytes: 2 * 1024 * 1024 * 1024,
		Engine:         contract.EnginePartclone,
		Firmware:       contract.FirmwareLegacy,
		LayoutMode:     contract.LayoutFullC,
		PostAction:     contract.PostActionIdle,
	}
	ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
	recHost := &recordingHost{
		DryRunHost: &DryRunHost{
			FreeBytes: 8 * 1024 * 1024 * 1024,
		},
	}
	recTransport := &recordingTransport{
		DryRunTransport: &DryRunTransport{HTTPClient: ctrl.srv.Client()},
	}
	var logMu sync.Mutex
	var logs []string
	runner, err := NewRunner(RunnerConfig{
		ServerURL:    ctrl.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		DryRun:       true,
		HTTPClient:   ctrl.srv.Client(),
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	}, recHost, recTransport)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("runner.Run failed: %v", err)
	}
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, want := range []string{
		"[AGENT] Deploy start: transport=http_stream | nic_link=",
		"[POST] Mounting NTFS Windows partition ",
		"[POST] Mounted NTFS Windows partition ",
		"[AGENT] Deploy timings: partition=",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected agent logs to contain %q, got:\n%s", want, joined)
		}
	}
}
