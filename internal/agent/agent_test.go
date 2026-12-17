package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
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

	"lan-deploy/internal/deploy"
	"lan-deploy/internal/protocol"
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
	updates  []protocol.ProgressUpdate
	task     *protocol.DeployTask
	unixTime int64
	bcdData  []byte
	bcdCode  int
}

func newTestControlServer(t *testing.T, task *protocol.DeployTask, unixTime int64, bcdCode int, bcdData []byte) *testControlServer {
	t.Helper()
	ts := &testControlServer{
		task:     task,
		unixTime: unixTime,
		bcdCode:  bcdCode,
		bcdData:  bcdData,
	}
	mux := http.NewServeMux()
	mux.HandleFunc(protocol.RouteClientsRegister, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "02:00:00:00:00:11"})
	})
	mux.HandleFunc(protocol.RouteClientsPrefix+"/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/poll") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.PollResponse{
				State:          protocol.StateDeploying,
				Task:           ts.task,
				ServerUnixTime: ts.unixTime,
			})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/progress") {
			var upd protocol.ProgressUpdate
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
	mux.HandleFunc(protocol.RouteBootBCDPrefix, func(w http.ResponseWriter, r *http.Request) {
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

func (ts *testControlServer) lastState() protocol.ClientState {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if len(ts.updates) == 0 {
		return ""
	}
	return ts.updates[len(ts.updates)-1].State
}

// recordingAdapter wraps DryRunAdapter to observe lifecycle ordering, mounts, and RTC timestamps.
type recordingAdapter struct {
	*DryRunAdapter
	mu                 sync.Mutex
	events             []string
	syncedUnix         int64
	mountedSMB         string
	mountedSMBUser     string
	mountedSMBPass     string
	mountedNTFS        []string
	downloadedImage    string
	streamedURL        string
	multicastRecvDest  string
	lastRestoreSpec    deploy.CommandSpec
	onRestoreTick      func()
	pendingPostInstall bool
}

func (r *recordingAdapter) record(ev string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
}

func (r *recordingAdapter) MountSMB(ctx context.Context, shareURL, username, password, mountPoint string) (func(), error) {
	r.mu.Lock()
	r.mountedSMB = shareURL
	r.mountedSMBUser = username
	r.mountedSMBPass = password
	r.mu.Unlock()
	r.record("mount-smb:" + shareURL)
	unmount, err := r.DryRunAdapter.MountSMB(ctx, shareURL, username, password, mountPoint)
	return func() {
		r.record("umount-smb")
		if unmount != nil {
			unmount()
		}
	}, err
}

func (r *recordingAdapter) OpenImageStream(ctx context.Context, rawURL string) (io.ReadCloser, int64, error) {
	r.mu.Lock()
	r.streamedURL = rawURL
	r.mu.Unlock()
	r.record("open-stream:" + rawURL)
	return r.DryRunAdapter.OpenImageStream(ctx, rawURL)
}

func (r *recordingAdapter) ReceiveMulticastFile(ctx context.Context, portBase int, serverIP, destPath string, totalBytes int64, onProgress func(written, total int64, mbps float64)) error {
	r.mu.Lock()
	r.multicastRecvDest = destPath
	r.mu.Unlock()
	r.record("multicast-recv:" + destPath)
	return r.DryRunAdapter.ReceiveMulticastFile(ctx, portBase, serverIP, destPath, totalBytes, onProgress)
}

func (r *recordingAdapter) MountNTFS(ctx context.Context, device, mountPoint string) (func(), error) {
	r.mu.Lock()
	r.mountedNTFS = append(r.mountedNTFS, device)
	r.mu.Unlock()
	r.record("mount-ntfs:" + device)
	unmount, err := r.DryRunAdapter.MountNTFS(ctx, device, mountPoint)
	return func() {
		r.record("umount-ntfs:" + device)
		if unmount != nil {
			unmount()
		}
	}, err
}

func (r *recordingAdapter) MountFAT(ctx context.Context, device, mountPoint string) (func(), error) {
	r.record("mount-fat:" + device)
	unmount, err := r.DryRunAdapter.MountFAT(ctx, device, mountPoint)
	return func() {
		r.record("umount-fat:" + device)
		if unmount != nil {
			unmount()
		}
	}, err
}

func (r *recordingAdapter) DownloadImage(ctx context.Context, rawURL, destPath string, onProgress func(written, total int64, mbps float64)) error {
	r.mu.Lock()
	r.downloadedImage = destPath
	r.mu.Unlock()
	r.record("download-image:" + destPath)
	return r.DryRunAdapter.DownloadImage(ctx, rawURL, destPath, onProgress)
}

func (r *recordingAdapter) RunRestore(ctx context.Context, spec deploy.CommandSpec, onLine func(string)) error {
	r.mu.Lock()
	r.lastRestoreSpec = spec
	r.mu.Unlock()
	r.record("restore")
	if r.onRestoreTick != nil {
		r.onRestoreTick()
	}
	return r.DryRunAdapter.RunRestore(ctx, spec, onLine)
}

func (r *recordingAdapter) SyncRTC(ctx context.Context, unixTime int64) error {
	r.mu.Lock()
	r.syncedUnix = unixTime
	r.mu.Unlock()
	r.record("sync-rtc")
	return r.DryRunAdapter.SyncRTC(ctx, unixTime)
}

func (r *recordingAdapter) ApplyPostInstall(ctx context.Context, winMount string, req deploy.PostInstallStageRequest) (bool, error) {
	r.record("post-install")
	pending, err := r.DryRunAdapter.ApplyPostInstall(ctx, winMount, req)
	if err != nil {
		return false, err
	}
	if r.pendingPostInstall {
		pending = true
	}
	return pending, nil
}

func (r *recordingAdapter) SyncFilesystems(ctx context.Context) error {
	r.record("sync-fs")
	return r.DryRunAdapter.SyncFilesystems(ctx)
}

func TestAgentRunnerDryRunUEFIAndLegacyWithRealBCD(t *testing.T) {
	cases := []struct {
		name     string
		firmware protocol.FirmwareMode
		bcdURL   string
		bcdData  []byte
		disk     protocol.DiskInfo
	}{
		{
			name:     "UEFI_GPT",
			firmware: protocol.FirmwareUEFI,
			bcdURL:   protocol.RouteBootBCDUEFI,
			bcdData:  buildTestUEFIBCDTemplate(),
			disk:     protocol.DiskInfo{Path: "/dev/nvme0n1", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "nvme"},
		},
		{
			name:     "Legacy_MBR",
			firmware: protocol.FirmwareLegacy,
			bcdURL:   protocol.RouteBootBCDLegacy,
			bcdData:  buildTestLegacyBCDTemplate(),
			disk:     protocol.DiskInfo{Path: "/dev/sda", SizeBytes: 250 * 1000 * 1000 * 1000, Transport: "sata"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := &protocol.DeployTask{
				TaskID:           "task-" + tc.name,
				ImageName:        "win10.tbi",
				ImageURL:         "/images/win10.tbi",
				ImageSizeBytes:   2 * 1024 * 1024 * 1024,
				Engine:           protocol.EngineTeraByte,
				TBIImagePartID:   "0x1",
				PluginURL:        "/plugins/terabyte/imagel",
				TargetDisk:       tc.disk.Path,
				Firmware:         tc.firmware,
				LayoutMode:       protocol.LayoutSplitCD,
				CSizeGB:          100,
				AllowScaleDown:   true,
				BCDTemplateURL:   tc.bcdURL,
				AssignedHostname: "LAB-PC01",
				SyncRTC:          true,
				PostAction:       protocol.PostActionIdle,
			}
			ctrl := newTestControlServer(t, task, 1734300000, http.StatusOK, tc.bcdData)

			fakeClock := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
			var clockMu sync.Mutex
			nowFn := func() time.Time {
				clockMu.Lock()
				defer clockMu.Unlock()
				return fakeClock
			}

			rec := &recordingAdapter{
				DryRunAdapter: &DryRunAdapter{
					HTTPClient: ctrl.srv.Client(),
					MockMAC:    "02:00:00:00:00:11",
					MockDisks:  []protocol.DiskInfo{tc.disk},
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
				PollInterval: 10 * time.Millisecond,
				HTTPClient:   ctrl.srv.Client(),
				Now:          nowFn,
			}, rec)
			if err != nil {
				t.Fatalf("NewRunner: %v", err)
			}

			if err := runner.Run(context.Background()); err != nil {
				t.Fatalf("runner.Run(%s) failed: %v", tc.name, err)
			}
			if got := ctrl.lastState(); got != protocol.StateCompleted {
				t.Fatalf("final server state = %s, want completed", got)
			}
			if rec.syncedUnix != 1734300095 {
				t.Errorf("synced RTC unix = %d, want 1734300095 (+95s elapsed)", rec.syncedUnix)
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
				if ev == "sync-fs" {
					syncIdx = i
				}
			}
			if syncIdx < 0 || lastUmountIdx < 0 || lastUmountIdx > syncIdx {
				t.Errorf("expected unmounts before sync-fs; events=%v", rec.events)
			}
		})
	}
}

func TestDryRunBCDErrorHandlingSemantics(t *testing.T) {
	baseTask := func() *protocol.DeployTask {
		return &protocol.DeployTask{
			TaskID:           "task-bcd",
			ImageName:        "win10.img.zst",
			ImageURL:         "/images/win10.img.zst",
			Engine:           protocol.EnginePartclone,
			Firmware:         protocol.FirmwareUEFI,
			LayoutMode:       protocol.LayoutFullC,
			CSizeGB:          100,
			AllowScaleDown:   true,
			BCDTemplateURL:   protocol.RouteBootBCDUEFI,
			AssignedHostname: "PC-02",
			PostAction:       protocol.PostActionIdle,
		}
	}

	ctrl404 := newTestControlServer(t, baseTask(), 1734300000, http.StatusNotFound, nil)
	r404, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrl404.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		HTTPClient:   ctrl404.srv.Client(),
	}, &DryRunAdapter{HTTPClient: ctrl404.srv.Client(), MockMAC: "02:00:00:00:00:11"})
	if err := r404.Run(context.Background()); err != nil {
		t.Fatalf("expected 404 BCD template to skip cleanly in dry-run, got: %v", err)
	}
	if ctrl404.lastState() != protocol.StateCompleted {
		t.Fatalf("expected completed on 404 skip, got %s", ctrl404.lastState())
	}

	ctrl500 := newTestControlServer(t, baseTask(), 1734300000, http.StatusInternalServerError, nil)
	r500, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrl500.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		HTTPClient:   ctrl500.srv.Client(),
	}, &DryRunAdapter{HTTPClient: ctrl500.srv.Client(), MockMAC: "02:00:00:00:00:11"})
	if err := r500.Run(context.Background()); err == nil {
		t.Fatalf("expected HTTP 500 BCD error to fail in dry-run")
	}
	if ctrl500.lastState() != protocol.StateFailed {
		t.Fatalf("expected failed state on HTTP 500 BCD, got %s", ctrl500.lastState())
	}

	ctrlBad := newTestControlServer(t, baseTask(), 1734300000, http.StatusOK, []byte("corrupt-not-regf"))
	rBad, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlBad.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		HTTPClient:   ctrlBad.srv.Client(),
	}, &DryRunAdapter{HTTPClient: ctrlBad.srv.Client(), MockMAC: "02:00:00:00:00:11"})
	if err := rBad.Run(context.Background()); err == nil {
		t.Fatalf("expected corrupt BCD hive to fail in dry-run")
	}
	if ctrlBad.lastState() != protocol.StateFailed {
		t.Fatalf("expected failed state on corrupt BCD hive, got %s", ctrlBad.lastState())
	}

	deadSrv := httptest.NewServer(http.NewServeMux())
	deadURL := deadSrv.URL + protocol.RouteBootBCDUEFI
	deadSrv.Close()
	dry := &DryRunAdapter{HTTPClient: &http.Client{Timeout: 2 * time.Second}}
	if _, skipped, err := dry.FetchBCDTemplate(context.Background(), deadURL); err == nil || skipped {
		t.Fatalf("expected transport error on unreachable BCD server, got skipped=%v err=%v", skipped, err)
	}
}

func TestLiveAdapterFreeBytesAtMissingSubdirAndDryRunNilCtx(t *testing.T) {
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		missingSubdir := filepath.Join(t.TempDir(), "images", "nested")
		free := (&LiveAdapter{}).FreeBytesAt(missingSubdir)
		if free == 0 {
			t.Fatalf("LiveAdapter.FreeBytesAt(%s) = 0, want > 0 via existing parent statfs", missingSubdir)
		}
	}

	dry := &DryRunAdapter{StepDelay: time.Millisecond}
	if err := dry.RunRestore(nil, deploy.CommandSpec{Name: "wimapply"}, nil); err != nil {
		t.Fatalf("DryRunAdapter.RunRestore(nil ctx, StepDelay>0) failed: %v", err)
	}
}

func TestDryRunValidationAndStagingPaths(t *testing.T) {
	// 1. Disk too small (<32 GiB) fails identically in dry-run
	taskSmall := &protocol.DeployTask{
		TaskID:         "task-small",
		ImageName:      "win10.wim",
		ImageURL:       "/images/win10.wim",
		Engine:         protocol.EngineWimlib,
		Firmware:       protocol.FirmwareUEFI,
		LayoutMode:     protocol.LayoutFullC,
		AllowScaleDown: true,
	}
	ctrlSmall := newTestControlServer(t, taskSmall, 1734300000, http.StatusNotFound, nil)
	rSmall, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlSmall.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		HTTPClient:   ctrlSmall.srv.Client(),
	}, &DryRunAdapter{
		HTTPClient: ctrlSmall.srv.Client(),
		MockDisks: []protocol.DiskInfo{{
			Path: "/dev/sda", SizeBytes: 16 * 1024 * 1024 * 1024, Transport: "sata",
		}},
	})
	if err := rSmall.Run(context.Background()); err == nil {
		t.Fatalf("expected error for 16 GiB disk in dry-run")
	}

	// 2. Invalid hostname fails identically in dry-run
	taskBadHost := &protocol.DeployTask{
		TaskID:           "task-badhost",
		ImageName:        "win10.wim",
		ImageURL:         "/images/win10.wim",
		Engine:           protocol.EngineWimlib,
		Firmware:         protocol.FirmwareLegacy,
		LayoutMode:       protocol.LayoutFullC,
		AllowScaleDown:   true,
		AssignedHostname: "INVALID_NAME_123456!",
	}
	ctrlHost := newTestControlServer(t, taskBadHost, 1734300000, http.StatusNotFound, nil)
	rHost, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlHost.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		HTTPClient:   ctrlHost.srv.Client(),
	}, &DryRunAdapter{HTTPClient: ctrlHost.srv.Client()})
	if err := rHost.Run(context.Background()); err == nil {
		t.Fatalf("expected error for invalid hostname in dry-run")
	}

	// 3. Low RAM + Split C:+D: stages image on D: partition
	taskLowRAM := &protocol.DeployTask{
		TaskID:         "task-lowram",
		ImageName:      "big.tbi",
		ImageURL:       "/images/big.tbi",
		ImageSizeBytes: 8 * 1024 * 1024 * 1024, // 8 GiB
		Engine:         protocol.EngineTeraByte,
		Firmware:       protocol.FirmwareLegacy,
		LayoutMode:     protocol.LayoutSplitCD,
		CSizeGB:        100,
		AllowScaleDown: true,
	}
	ctrlLowRAM := newTestControlServer(t, taskLowRAM, 1734300000, http.StatusNotFound, nil)
	recLowRAM := &recordingAdapter{
		DryRunAdapter: &DryRunAdapter{
			HTTPClient: ctrlLowRAM.srv.Client(),
			FreeBytes:  512 * 1024 * 1024, // only 512 MiB tmpfs free
		},
	}
	rLowRAM, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlLowRAM.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		HTTPClient:   ctrlLowRAM.srv.Client(),
	}, recLowRAM)
	if err := rLowRAM.Run(context.Background()); err != nil {
		t.Fatalf("low-RAM D: staging failed: %v", err)
	}
	if !strings.Contains(recLowRAM.downloadedImage, "mnt-stage-d") {
		t.Errorf("expected image staged under mnt-stage-d, got %q", recLowRAM.downloadedImage)
	}

	// 4. Low RAM + Full C: (no D: partition) fails with clear message
	taskLowRAMFullC := *taskLowRAM
	taskLowRAMFullC.LayoutMode = protocol.LayoutFullC
	ctrlLowRAMFullC := newTestControlServer(t, &taskLowRAMFullC, 1734300000, http.StatusNotFound, nil)
	rLowRAMFullC, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlLowRAMFullC.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		HTTPClient:   ctrlLowRAMFullC.srv.Client(),
	}, &DryRunAdapter{
		HTTPClient: ctrlLowRAMFullC.srv.Client(),
		FreeBytes:  512 * 1024 * 1024,
	})
	if err := rLowRAMFullC.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "insufficient RAM/tmpfs") {
		t.Fatalf("expected insufficient RAM/tmpfs error for Full C:, got: %v", err)
	}

	// 5. SMB share path mounts SMB and skips HTTP image download
	taskSMB := &protocol.DeployTask{
		TaskID:         "task-smb",
		ImageName:      "win10.tbi",
		SMBShareURL:    "//192.168.10.1/images",
		SMBUsername:    "LAB\\deploy",
		SMBPassword:    "s3cr3t",
		Engine:         protocol.EngineTeraByte,
		Firmware:       protocol.FirmwareLegacy,
		LayoutMode:     protocol.LayoutFullC,
		AllowScaleDown: true,
	}
	ctrlSMB := newTestControlServer(t, taskSMB, 1734300000, http.StatusNotFound, nil)
	recSMB := &recordingAdapter{
		DryRunAdapter: &DryRunAdapter{HTTPClient: ctrlSMB.srv.Client()},
	}
	rSMB, _ := NewRunner(RunnerConfig{
		ServerURL:    ctrlSMB.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "legacy",
		HTTPClient:   ctrlSMB.srv.Client(),
	}, recSMB)
	if err := rSMB.Run(context.Background()); err != nil {
		t.Fatalf("SMB path failed: %v", err)
	}
	if recSMB.mountedSMB != "//192.168.10.1/images" || recSMB.mountedSMBUser != "LAB\\deploy" || recSMB.mountedSMBPass != "s3cr3t" || recSMB.downloadedImage != "" {
		t.Errorf("expected SMB mount with credentials and no HTTP download; smb=%q user=%q dl=%q", recSMB.mountedSMB, recSMB.mountedSMBUser, recSMB.downloadedImage)
	}
}

func TestAgentRunnerPostInstallDryRunAndPendingHandoff(t *testing.T) {
	baseTask := func() *protocol.DeployTask {
		return &protocol.DeployTask{
			TaskID:           "task-postinstall",
			ImageName:        "win10.wim",
			ImageURL:         "/images/win10.wim",
			Engine:           protocol.EngineWimlib,
			Firmware:         protocol.FirmwareUEFI,
			LayoutMode:       protocol.LayoutFullC,
			AllowScaleDown:   true,
			AssignedHostname: "PC-10",
			SyncRTC:          true,
			PostAction:       protocol.PostActionReboot,
			PostInstall: protocol.PostInstallConfig{
				Enabled:       true,
				Hook:          protocol.PostInstallHookRunOnce,
				NICDriverPack: "nic.zip",
				DriverPack:    "all-drivers.zip",
				DriverTool:    "SDIO_R752",
				Scripts:       []string{"01-apps.ps1"},
				RebootAfter:   true,
			},
		}
	}

	t.Run("dry-run validates post-install and completes at 100%", func(t *testing.T) {
		ctrl := newTestControlServer(t, baseTask(), 1734300000, http.StatusNotFound, nil)
		rec := &recordingAdapter{
			DryRunAdapter: &DryRunAdapter{HTTPClient: ctrl.srv.Client()},
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			HTTPClient:   ctrl.srv.Client(),
		}, rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatalf("runner.Run failed: %v", err)
		}
		if got := ctrl.lastState(); got != protocol.StateCompleted {
			t.Fatalf("expected StateCompleted in dry-run, got %s", got)
		}
		postIdx, umountIdx := -1, -1
		for i, ev := range rec.events {
			if ev == "post-install" {
				postIdx = i
			}
			if strings.HasPrefix(ev, "umount-ntfs:") {
				umountIdx = i
			}
		}
		if postIdx < 0 || umountIdx < 0 || postIdx > umountIdx {
			t.Fatalf("expected post-install before umount-ntfs; events=%v", rec.events)
		}
	})

	t.Run("live pending handoff finishes at StatePostInstall 99%", func(t *testing.T) {
		ctrl := newTestControlServer(t, baseTask(), 1734300000, http.StatusNotFound, nil)
		rec := &recordingAdapter{
			DryRunAdapter:      &DryRunAdapter{HTTPClient: ctrl.srv.Client()},
			pendingPostInstall: true,
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			HTTPClient:   ctrl.srv.Client(),
		}, rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatalf("runner.Run failed: %v", err)
		}
		ctrl.mu.Lock()
		last := ctrl.updates[len(ctrl.updates)-1]
		ctrl.mu.Unlock()
		if last.State != protocol.StatePostInstall || last.ProgressPercent != 99 {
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
			HTTPClient:   ctrl.srv.Client(),
		}, &DryRunAdapter{HTTPClient: ctrl.srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err == nil {
			t.Fatalf("expected invalid post-install config to fail")
		}
		ctrl.mu.Lock()
		last := ctrl.updates[len(ctrl.updates)-1]
		ctrl.mu.Unlock()
		if last.State != protocol.StateFailed || last.ProgressPercent != -1 {
			t.Fatalf("expected StateFailed with ProgressPercent=-1, got state=%s pct=%.1f", last.State, last.ProgressPercent)
		}
	})
}

func TestLiveAdapterApplyPostInstallDownloadsNICZipOntoWindowsPartition(t *testing.T) {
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

	mux := http.NewServeMux()
	mux.HandleFunc(protocol.RoutePostInstallPrefix+"drivers/nic-intel.zip", func(w http.ResponseWriter, r *http.Request) {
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

	live := &LiveAdapter{HTTPClient: srv.Client()}
	pending, err := live.ApplyPostInstall(context.Background(), winMount, deploy.PostInstallStageRequest{
		ClientID:  "c-live",
		ServerURL: srv.URL,
		Config: protocol.PostInstallConfig{
			Enabled:       true,
			Hook:          protocol.PostInstallHookSetupComplete,
			NICDriverPack: "nic-intel.zip",
			DriverPack:    "all-drivers.zip",
		},
	})
	if err != nil {
		t.Fatalf("LiveAdapter.ApplyPostInstall failed: %v", err)
	}
	if !pending {
		t.Fatalf("expected pending=true")
	}

	stageDir := filepath.Join(winMount, "ProgramData", deploy.PostInstallDirName)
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

func TestPollForTaskStopsCleanlyOnStatePostInstall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(protocol.PollResponse{
			State:          protocol.StatePostInstall,
			ServerUnixTime: 1734300000,
		})
	}))
	defer srv.Close()

	runner, err := NewRunner(RunnerConfig{
		ServerURL:    srv.URL,
		PollInterval: 5 * time.Millisecond,
		HTTPClient:   srv.Client(),
	}, &DryRunAdapter{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = runner.PollForTask(context.Background(), "aa-bb-cc-dd-ee-01")
	if err == nil || !strings.Contains(err.Error(), "Windows post-install") {
		t.Fatalf("expected PollForTask to exit cleanly on StatePostInstall, got err=%v", err)
	}
}

func TestLiveAdapterApplyPostInstallCleansPartialNICDownloadOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
	defer srv.Close()

	winMount := t.TempDir()
	if err := os.MkdirAll(filepath.Join(winMount, "ProgramData"), 0o755); err != nil {
		t.Fatal(err)
	}
	live := &LiveAdapter{HTTPClient: srv.Client()}
	_, err := live.ApplyPostInstall(context.Background(), winMount, deploy.PostInstallStageRequest{
		ClientID:  "c-interrupted",
		ServerURL: srv.URL,
		Config: protocol.PostInstallConfig{
			Enabled:       true,
			Hook:          protocol.PostInstallHookSetupComplete,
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

type failOncePartitionAdapter struct {
	*DryRunAdapter
	mu    sync.Mutex
	calls int
}

func (a *failOncePartitionAdapter) RunPartitionPlan(ctx context.Context, plan *deploy.PartitionPlan) error {
	a.mu.Lock()
	a.calls++
	c := a.calls
	a.mu.Unlock()
	if c == 1 {
		return fmt.Errorf("execute partition plan: command \"sgdisk --zap-all /dev/sda\" failed: exec: \"sgdisk\": executable file not found in $PATH")
	}
	return a.DryRunAdapter.RunPartitionPlan(ctx, plan)
}

func TestAgentRunnerLoopPreservesFailedAndRetriesOnApprove(t *testing.T) {
	var mu sync.Mutex
	registerCalls := 0
	pollCalls := 0
	state := protocol.StateDeploying
	lastErr := ""
	attempt := 0
	return404Once := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == protocol.RouteClientsRegister:
			registerCalls++
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "aa-bb-cc-dd-ee-99"})
		case strings.HasSuffix(r.URL.Path, "/poll"):
			pollCalls++
			if return404Once {
				return404Once = false
				w.WriteHeader(http.StatusNotFound)
				return
			}
			resp := protocol.PollResponse{State: state, ServerUnixTime: 1700000000}
			if state == protocol.StateDeploying {
				attempt++
				imgPath := "/images/fail.wim"
				if attempt >= 2 {
					imgPath = "/images/ok.wim"
				}
				resp.Task = &protocol.DeployTask{
					TaskID:         fmt.Sprintf("task-%d", attempt),
					ImageURL:       imgPath,
					ImageName:      filepath.Base(imgPath),
					Engine:         protocol.EngineWimlib,
					TargetDisk:     "/dev/sda",
					Firmware:       protocol.FirmwareUEFI,
					LayoutMode:     protocol.LayoutSplitCD,
					CSizeGB:        100,
					AllowScaleDown: true,
					PostAction:     protocol.PostActionIdle,
				}
			} else if state == protocol.StateFailed && pollCalls >= 3 {
				// Simulate operator clicking Approve after observing failed state across polls.
				state = protocol.StateDeploying
			}
			_ = json.NewEncoder(w).Encode(resp)
		case strings.HasSuffix(r.URL.Path, "/progress"):
			var upd protocol.ProgressUpdate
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
	dry := &DryRunAdapter{
		HTTPClient: srv.Client(),
		MockMAC:    "aa:bb:cc:dd:ee:99",
		MockDisks: []protocol.DiskInfo{
			{Path: "/dev/sda", SizeBytes: 256 * 1024 * 1024 * 1024, Transport: "sata", Removable: false},
		},
		StepDelay: time.Millisecond,
	}
	runner, err := NewRunner(RunnerConfig{
		ServerURL:     srv.URL,
		WorkDir:       workDir,
		MockFirmware:  "uefi",
		PollInterval:  10 * time.Millisecond,
		RetryInterval: 10 * time.Millisecond,
		HTTPClient:    srv.Client(),
	}, &failOncePartitionAdapter{DryRunAdapter: dry})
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
	if state != protocol.StateCompleted {
		t.Fatalf("final state = %s, want completed", state)
	}
}

func TestSMBHelpersNormalizeAndCredentials(t *testing.T) {
	if got := protocol.NormalizeSMBShareURL(`\\172.168.2.207\images\`); got != "//172.168.2.207/images" {
		t.Fatalf("NormalizeSMBShareURL UNC = %q", got)
	}
	if got := protocol.NormalizeSMBShareURL("SMB://172.168.2.207/images/"); got != "//172.168.2.207/images" {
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
	task := &protocol.DeployTask{
		TaskID:         "task-stream",
		ImageName:      "win11.img.zst",
		ImageURL:       "/images/win11.img.zst",
		ImageSizeBytes: 12 * 1024 * 1024 * 1024, // 12 GiB > tiny tmpfs below, proving zero staging!
		Engine:         protocol.EnginePartclone,
		Firmware:       protocol.FirmwareUEFI,
		LayoutMode:     protocol.LayoutFullC,
		AllowScaleDown: true,
		PostAction:     protocol.PostActionIdle,
	}
	ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
	rec := &recordingAdapter{
		DryRunAdapter: &DryRunAdapter{
			HTTPClient: ctrl.srv.Client(),
			FreeBytes:  128 * 1024 * 1024, // only 128 MiB RAM free, yet Full C: succeeds via streaming
		},
	}
	runner, err := NewRunner(RunnerConfig{
		ServerURL:    ctrl.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		HTTPClient:   ctrl.srv.Client(),
	}, rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background()); err != nil {
		t.Fatalf("direct HTTP streaming failed: %v", err)
	}
	if rec.downloadedImage != "" {
		t.Fatalf("expected zero-staging streaming without DownloadImage, got %q", rec.downloadedImage)
	}
	if !strings.HasSuffix(rec.streamedURL, "/images/win11.img.zst") {
		t.Fatalf("expected OpenImageStream on /images/win11.img.zst, got %q", rec.streamedURL)
	}
	if rec.lastRestoreSpec.Name != "partclone.ntfs" || rec.lastRestoreSpec.PipeFrom == nil || rec.lastRestoreSpec.PipeFrom.Name != "zstd" || rec.lastRestoreSpec.PipeFrom.StdinReader == nil {
		t.Fatalf("unexpected streaming restore spec: %#v", rec.lastRestoreSpec)
	}
	if ctrl.lastState() != protocol.StateCompleted {
		t.Fatalf("final state = %s, want completed", ctrl.lastState())
	}
}

func TestAgentRunnerMulticastStreamAndSeekableWave(t *testing.T) {
	t.Run("partclone multicast direct 3-stage stream", func(t *testing.T) {
		task := &protocol.DeployTask{
			TaskID:         "task-mcast-pc",
			ImageName:      "lab.img.zst",
			ImageURL:       "/images/lab.img.zst",
			ImageSizeBytes: 10 * 1024 * 1024 * 1024,
			Engine:         protocol.EnginePartclone,
			Firmware:       protocol.FirmwareUEFI,
			LayoutMode:     protocol.LayoutFullC,
			AllowScaleDown: true,
			PostAction:     protocol.PostActionIdle,
			Multicast: &protocol.MulticastTask{
				SessionID:      "wave-1",
				ServerIP:       "172.168.2.207",
				PortBase:       9000,
				StreamToEngine: true,
			},
		}
		ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
		rec := &recordingAdapter{
			DryRunAdapter: &DryRunAdapter{
				HTTPClient: ctrl.srv.Client(),
				FreeBytes:  128 * 1024 * 1024,
			},
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "uefi",
			HTTPClient:   ctrl.srv.Client(),
		}, rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatalf("multicast partclone stream failed: %v", err)
		}
		if rec.downloadedImage != "" || rec.multicastRecvDest != "" || rec.streamedURL != "" {
			t.Fatalf("expected pure 3-stage multicast stream without download/staging; dl=%q recv=%q stream=%q",
				rec.downloadedImage, rec.multicastRecvDest, rec.streamedURL)
		}
		if rec.lastRestoreSpec.PipeFrom == nil || rec.lastRestoreSpec.PipeFrom.PipeFrom == nil || rec.lastRestoreSpec.PipeFrom.PipeFrom.Name != "udp-receiver" {
			t.Fatalf("expected udp-receiver | zstd | partclone.ntfs, got %s", rec.lastRestoreSpec.String())
		}
	})

	t.Run("terabyte seekable multicast wave stages on D when RAM is low", func(t *testing.T) {
		task := &protocol.DeployTask{
			TaskID:         "task-mcast-tbi",
			ImageName:      "NVT.TBI",
			ImageURL:       "/images/NVT.TBI",
			ImageSizeBytes: 13 * 1024 * 1024 * 1024,
			Engine:         protocol.EngineTeraByte,
			Firmware:       protocol.FirmwareLegacy,
			LayoutMode:     protocol.LayoutSplitCD,
			CSizeGB:        100,
			AllowScaleDown: true,
			PostAction:     protocol.PostActionIdle,
			Multicast: &protocol.MulticastTask{
				SessionID:      "wave-2",
				ServerIP:       "172.168.2.207",
				PortBase:       9000,
				StreamToEngine: false,
			},
		}
		ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
		rec := &recordingAdapter{
			DryRunAdapter: &DryRunAdapter{
				HTTPClient: ctrl.srv.Client(),
				FreeBytes:  512 * 1024 * 1024,
			},
		}
		runner, err := NewRunner(RunnerConfig{
			ServerURL:    ctrl.srv.URL,
			WorkDir:      t.TempDir(),
			MockFirmware: "legacy",
			HTTPClient:   ctrl.srv.Client(),
		}, rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Run(context.Background()); err != nil {
			t.Fatalf("multicast seekable wave failed: %v", err)
		}
		if !strings.Contains(rec.multicastRecvDest, "mnt-stage-d") {
			t.Fatalf("expected multicast file staged on D:, got %q", rec.multicastRecvDest)
		}
		if rec.downloadedImage != "" {
			t.Fatalf("expected multicast receive without HTTP download, got %q", rec.downloadedImage)
		}
		if ctrl.lastState() != protocol.StateCompleted {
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

type smbFailPartitionGuardAdapter struct {
	*DryRunAdapter
	partitioned bool
	smbErr      error
}

func (a *smbFailPartitionGuardAdapter) RunPartitionPlan(ctx context.Context, plan *deploy.PartitionPlan) error {
	a.partitioned = true
	return a.DryRunAdapter.RunPartitionPlan(ctx, plan)
}

func (a *smbFailPartitionGuardAdapter) MountSMB(context.Context, string, string, string, string) (func(), error) {
	return nil, a.smbErr
}

func TestExecuteDeployment_DoesNotWipeDiskWhenSMBMountFails(t *testing.T) {
	task := &protocol.DeployTask{
		TaskID:         "task-smb-fail-guard",
		ImageName:      "NVT.TBI",
		ImageURL:       "/images/NVT.TBI",
		ImageSizeBytes: 13 * 1024 * 1024 * 1024,
		Engine:         protocol.EngineTeraByte,
		Firmware:       protocol.FirmwareUEFI,
		LayoutMode:     protocol.LayoutSplitCD,
		CSizeGB:        100,
		AllowScaleDown: true,
		PostAction:     protocol.PostActionIdle,
		SMBShareURL:    "//172.168.2.203/images",
	}
	ctrl := newTestControlServer(t, task, 1734300000, http.StatusNotFound, nil)
	guard := &smbFailPartitionGuardAdapter{
		DryRunAdapter: &DryRunAdapter{HTTPClient: ctrl.srv.Client()},
		smbErr:        fmt.Errorf("cifs kernel module unavailable"),
	}
	runner, err := NewRunner(RunnerConfig{
		ServerURL:    ctrl.srv.URL,
		WorkDir:      t.TempDir(),
		MockFirmware: "uefi",
		HTTPClient:   ctrl.srv.Client(),
	}, guard)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background()); err == nil {
		t.Fatal("expected deployment to fail when SMB mount fails")
	}
	if guard.partitioned {
		t.Fatal("RunPartitionPlan must NOT wipe the target disk when SMB mount fails")
	}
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

	adapter := &LiveAdapter{Logf: t.Logf}
	mntDir := filepath.Join(t.TempDir(), "mnt-smb")
	unmount, err := adapter.MountSMB(context.Background(), shareURL, user, pass, mntDir)
	if err != nil {
		t.Fatalf("LiveAdapter.MountSMB(%q) failed: %v", shareURL, err)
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
	if badUnmount, err := adapter.MountSMB(context.Background(), shareURL, user, pass+"-wrong", badMnt); err == nil {
		if badUnmount != nil {
			badUnmount()
		}
		t.Fatal("expected MountSMB with wrong password to fail")
	}
}
