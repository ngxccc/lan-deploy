package imager

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

const samplePNPUtilOutput = `Microsoft PnP Utility

Published Name:     oem1.inf
Original Name:      nv_dispig.inf
Provider Name:      NVIDIA
Class Name:         Display
Class GUID:         {4d36e968-e325-11ce-bfc1-08002be10318}
Driver Version:     05/12/2025 32.0.15.7652
Signer Name:        Microsoft Windows Hardware Compatibility Publisher

Published Name:     oem2.inf
Original Name:      viostor.inf
Provider Name:      Red Hat, Inc.
Class Name:         SCSIAdapter
Class GUID:         {4d36e97b-e325-11ce-bfc1-08002be10318}
Driver Version:     01/15/2025 100.95.104.24800
Signer Name:        Red Hat, Inc.

Published Name:     oem3.inf
Original Name:      netkvm.inf
Provider Name:      Red Hat, Inc.
Class Name:         Net
Class GUID:         {4d36e972-e325-11ce-bfc1-08002be10318}
Driver Version:     01/15/2025 100.95.104.24800
Signer Name:        Red Hat, Inc.

Published Name:     oem4.inf
Original Name:      rtkvhd64.inf
Provider Name:      Realtek Semiconductor Corp.
Class Name:         MEDIA
Class GUID:         {4d36e96c-e325-11ce-bfc1-08002be10318}
Driver Version:     02/01/2025 6.0.9700.1
Signer Name:        Microsoft Windows Hardware Compatibility Publisher

Published Name:     oem5.inf
Original Name:      iastorvd.inf
Provider Name:      Intel Corporation
Class Name:         HDC
Class GUID:         {4d36e96a-e325-11ce-bfc1-08002be10318}
Driver Version:     03/10/2025 19.5.1.1040
Signer Name:        Microsoft Windows Hardware Compatibility Publisher

Published Name:     oem6.inf
Original Name:      chipset.inf
Provider Name:      Intel Corporation
Class Name:         System
Class GUID:         {4d36e97d-e325-11ce-bfc1-08002be10318}
Driver Version:     03/10/2025 10.1.19600.8418
Signer Name:        Microsoft Windows Hardware Compatibility Publisher
`

func TestParseAndSelectDriversSafeDefault(t *testing.T) {
	drivers := ParsePNPUtilEnumDrivers(samplePNPUtilOutput)
	if len(drivers) != 6 {
		t.Fatalf("expected 6 parsed drivers, got %d", len(drivers))
	}

	toRemove, kept := SelectDriversToRemove(drivers, DriverCleanOptions{
		KeepNet:     true,
		PurgeAllOEM: false,
	})

	// Safe default removes Display (oem1) and MEDIA (oem4); keeps SCSIAdapter, Net, HDC, System.
	if len(toRemove) != 2 {
		t.Fatalf("expected 2 removable drivers, got %d (%+v)", len(toRemove), toRemove)
	}
	if toRemove[0].PublishedName != "oem1.inf" || toRemove[1].PublishedName != "oem4.inf" {
		t.Fatalf("unexpected removable drivers: %+v", toRemove)
	}
	if len(kept) != 4 {
		t.Fatalf("expected 4 kept drivers, got %d", len(kept))
	}

	// PurgeAllOEM with KeepNet=false still hard-protects SCSIAdapter (oem2) and HDC (oem5).
	purgeRemove, purgeKept := SelectDriversToRemove(drivers, DriverCleanOptions{
		KeepNet:     false,
		PurgeAllOEM: true,
	})
	if len(purgeRemove) != 4 || len(purgeKept) != 2 {
		t.Fatalf("expected 4 removed / 2 hard-protected kept, got %d / %d", len(purgeRemove), len(purgeKept))
	}
	for _, k := range purgeKept {
		if k.PublishedName != "oem2.inf" && k.PublishedName != "oem5.inf" {
			t.Fatalf("unexpected kept driver under purge: %+v", k)
		}
	}

	// KeepPatterns preserves matching driver.
	patRemove, _ := SelectDriversToRemove(drivers, DriverCleanOptions{
		KeepNet:      true,
		KeepPatterns: []string{"nvidia"},
	})
	if len(patRemove) != 1 || patRemove[0].PublishedName != "oem4.inf" {
		t.Fatalf("expected nvidia driver preserved by KeepPatterns, got %+v", patRemove)
	}
}

type fakePrepDeps struct {
	files     map[string]bool
	regStr    map[string]string
	regDWORD  map[string]uint32
	regKeys   map[string]bool
	cmdOut    map[string]string
	cmdErr    map[string]error
	ranCmds   []string
	removed   []string
	dirLookup map[string][]os.DirEntry
}

func newFakePrepDeps() *fakePrepDeps {
	return &fakePrepDeps{
		files:     map[string]bool{},
		regStr:    map[string]string{},
		regDWORD:  map[string]uint32{},
		regKeys:   map[string]bool{},
		cmdOut:    map[string]string{},
		cmdErr:    map[string]error{},
		dirLookup: map[string][]os.DirEntry{},
	}
}

func (f *fakePrepDeps) FileExists(path string) bool {
	return f.files[strings.ToLower(path)]
}

func (f *fakePrepDeps) ReadRegDWORD(root, subKey, name string) (uint32, bool) {
	v, ok := f.regDWORD[strings.ToLower(root+`\`+subKey+`\`+name)]
	return v, ok
}

func (f *fakePrepDeps) ReadRegString(root, subKey, name string) (string, bool) {
	v, ok := f.regStr[strings.ToLower(root+`\`+subKey+`\`+name)]
	return v, ok
}

func (f *fakePrepDeps) RegKeyExists(root, subKey string) bool {
	return f.regKeys[strings.ToLower(root+`\`+subKey)]
}

func (f *fakePrepDeps) RunCommand(_ context.Context, name string, args ...string) (string, error) {
	full := name + " " + strings.Join(args, " ")
	f.ranCmds = append(f.ranCmds, full)
	key := strings.ToLower(name)
	if err, ok := f.cmdErr[key]; ok {
		return f.cmdOut[key], err
	}
	return f.cmdOut[key], nil
}

func (f *fakePrepDeps) RemoveAll(path string) error {
	f.removed = append(f.removed, path)
	return nil
}

func (f *fakePrepDeps) ReadDir(path string) ([]os.DirEntry, error) {
	if entries, ok := f.dirLookup[path]; ok {
		return entries, nil
	}
	return nil, os.ErrNotExist
}

func TestSysprepPreflightFailFastOnModdedBuildAndBitLocker(t *testing.T) {
	deps := newFakePrepDeps()
	sysRoot := `C:\Windows`
	deps.files[strings.ToLower(sysRoot+`\System32\Sysprep\sysprep.exe`)] = true
	deps.regStr[strings.ToLower(`HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProductName`)] = "Windows 11 Optimum 11 Pro (X-Lite)"
	deps.regKeys[strings.ToLower(`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`)] = true
	deps.cmdOut["manage-bde.exe"] = "Conversion Status: Fully Encrypted\nProtection Status: Protection On"

	var out bytes.Buffer
	_, err := RunPrepImage(context.Background(), PrepOptions{
		SystemRoot: sysRoot,
		NoSysprep:  false,
	}, deps, &out)
	if err == nil {
		t.Fatal("expected fail-fast error on modded build + pending reboot + BitLocker")
	}
	if !strings.Contains(err.Error(), "--no-sysprep") {
		t.Fatalf("expected --no-sysprep hint in error, got: %v", err)
	}
	// Verify zero mutating commands were executed (only read-only manage-bde).
	for _, c := range deps.ranCmds {
		if !strings.HasPrefix(strings.ToLower(c), "manage-bde.exe") {
			t.Fatalf("mutating command %q executed despite pre-flight blocker", c)
		}
	}
}

func TestRunPrepImageNoSysprepExecutesCleanupAndShutdown(t *testing.T) {
	deps := newFakePrepDeps()
	sysRoot := `C:\Windows`
	deps.files[strings.ToLower(`C:\ProgramData\LanDeploy`)] = true
	deps.cmdOut["pnputil.exe"] = samplePNPUtilOutput

	var out bytes.Buffer
	summary, err := RunPrepImage(context.Background(), PrepOptions{
		SystemRoot: sysRoot,
		NoSysprep:  true,
		KeepNet:    true,
	}, deps, &out)
	if err != nil {
		t.Fatalf("RunPrepImage(--no-sysprep) failed: %v", err)
	}
	if summary.RanSysprep {
		t.Fatal("expected RanSysprep=false")
	}
	if !summary.RanShutdown {
		t.Fatal("expected RanShutdown=true")
	}
	if len(summary.RemovedDrivers) != 2 {
		t.Fatalf("expected 2 safe drivers removed, got %d", len(summary.RemovedDrivers))
	}

	joined := strings.Join(deps.ranCmds, "\n")
	for _, want := range []string{
		"dism.exe /Online /Cleanup-Image /StartComponentCleanup /ResetBase",
		"pnputil.exe /delete-driver oem1.inf /uninstall /force",
		"pnputil.exe /delete-driver oem4.inf /uninstall /force",
		"powercfg.exe /h off",
		"shutdown.exe /s /t 0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected command %q in:\n%s", want, joined)
		}
	}
}

func TestSelectWindowsSourceFailFastRules(t *testing.T) {
	winPE := WindowsVolumeCandidate{DriveLetter: "X:", RootPath: `X:\`, FileSystem: "NTFS", IsWinPE: true, HasKernel: true}
	win10 := WindowsVolumeCandidate{DriveLetter: "C:", RootPath: `C:\`, Label: "Windows", FileSystem: "NTFS", HasKernel: true, ProductName: "Windows 10 Pro"}
	win11 := WindowsVolumeCandidate{DriveLetter: "D:", RootPath: `D:\`, Label: "Win11", FileSystem: "NTFS", HasKernel: true, ProductName: "Windows 11 Pro"}
	dirty := WindowsVolumeCandidate{DriveLetter: "C:", RootPath: `C:\`, FileSystem: "NTFS", HasKernel: true, HibernatedDirty: true}
	locked := WindowsVolumeCandidate{DriveLetter: "C:", RootPath: `C:\`, BitLockerLocked: true}

	// Single clean Windows auto-selected (WinPE X:\ ignored).
	got, err := SelectWindowsSource([]WindowsVolumeCandidate{winPE, win10}, "")
	if err != nil || got.RootPath != `C:\` {
		t.Fatalf("expected C:\\ auto-selected, got %+v err=%v", got, err)
	}

	// Ambiguous dual-boot fails fast.
	if _, err := SelectWindowsSource([]WindowsVolumeCandidate{winPE, win10, win11}, ""); err == nil || !strings.Contains(err.Error(), "multiple Windows") {
		t.Fatalf("expected multiple Windows fail-fast error, got: %v", err)
	}

	// Explicit --source resolves dual-boot cleanly.
	got, err = SelectWindowsSource([]WindowsVolumeCandidate{winPE, win10, win11}, "D:")
	if err != nil || got.RootPath != `D:\` {
		t.Fatalf("expected D:\\ selected with explicit --source, got %+v err=%v", got, err)
	}

	// Dirty/hibernated NTFS fails fast.
	if _, err := SelectWindowsSource([]WindowsVolumeCandidate{dirty}, ""); err == nil || !strings.Contains(err.Error(), "hiberfil.sys") {
		t.Fatalf("expected hibernated fail-fast error, got: %v", err)
	}

	// BitLocker locked volume fails fast.
	if _, err := SelectWindowsSource([]WindowsVolumeCandidate{locked}, ""); err == nil || !strings.Contains(err.Error(), "BitLocker") {
		t.Fatalf("expected BitLocker fail-fast error, got: %v", err)
	}
}

type fakeCaptureDeps struct {
	vols        []WindowsVolumeCandidate
	writtenPath string
	writtenData []byte
	removedPath string
	ranName     string
	ranArgs     []string
	runErr      error
}

func (f *fakeCaptureDeps) DiscoverVolumes(_ context.Context) ([]WindowsVolumeCandidate, error) {
	return f.vols, nil
}

func (f *fakeCaptureDeps) WriteFile(path string, data []byte, _ os.FileMode) error {
	f.writtenPath = path
	f.writtenData = append([]byte(nil), data...)
	return nil
}

func (f *fakeCaptureDeps) RemoveFile(path string) error {
	f.removedPath = path
	return nil
}

func (f *fakeCaptureDeps) TempDir() string {
	return "/tmp"
}

func (f *fakeCaptureDeps) RunCommandStreaming(_ context.Context, _, _ io.Writer, name string, args ...string) error {
	f.ranName = name
	f.ranArgs = append([]string(nil), args...)
	return f.runErr
}

func TestRunCaptureWIMGeneratesConfigAndInvokesDISM(t *testing.T) {
	deps := &fakeCaptureDeps{
		vols: []WindowsVolumeCandidate{
			{DriveLetter: "X:", RootPath: `X:\`, IsWinPE: true, HasKernel: true},
			{DriveLetter: "C:", RootPath: `C:\`, FileSystem: "NTFS", HasKernel: true, ProductName: "Windows 11 Pro"},
		},
	}

	var out, errBuf bytes.Buffer
	chosen, err := RunCaptureWIM(context.Background(), CaptureOptions{
		Output:        `D:\golden.wim`,
		Compression:   "lzx",
		ExtraExcludes: []string{`\Users\Public\Cache\*`},
		Verify:        true,
	}, deps, &out, &errBuf)
	if err != nil {
		t.Fatalf("RunCaptureWIM failed: %v", err)
	}
	if chosen.RootPath != `C:\` {
		t.Fatalf("unexpected chosen volume: %+v", chosen)
	}
	if deps.ranName != "dism.exe" {
		t.Fatalf("expected dism.exe, got %q", deps.ranName)
	}
	argLine := strings.Join(deps.ranArgs, " ")
	for _, want := range []string{
		"/Capture-Image",
		`/ImageFile:D:\golden.wim`,
		`/CaptureDir:C:\`,
		"/Name:Windows 11 Pro",
		"/Compress:max",
		"/CheckIntegrity",
		"/Verify",
	} {
		if !strings.Contains(argLine, want) {
			t.Fatalf("missing arg %q in %q", want, argLine)
		}
	}
	iniText := string(deps.writtenData)
	if !strings.Contains(iniText, `\pagefile.sys`) || !strings.Contains(iniText, `\Users\Public\Cache\*`) {
		t.Fatalf("unexpected wimscript.ini:\n%s", iniText)
	}
	if deps.removedPath != deps.writtenPath {
		t.Fatalf("expected temp wimscript.ini to be cleaned up")
	}

	// Compression validation error.
	if _, _, err := NormalizeCompression("bogus"); err == nil {
		t.Fatal("expected unsupported compression error")
	}

	// Command failure propagates cleanly.
	deps.runErr = errors.New("exit status 87")
	if _, err := RunCaptureWIM(context.Background(), CaptureOptions{Output: `D:\out.wim`}, deps, &out, &errBuf); err == nil {
		t.Fatal("expected error when dism fails")
	}
}

func TestSysprepPreflightCleanWindowsPasses(t *testing.T) {
	deps := newFakePrepDeps()
	sysRoot := `C:\Windows`
	deps.files[strings.ToLower(`C:\Windows\System32\Sysprep\sysprep.exe`)] = true
	deps.regStr[strings.ToLower(`HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProductName`)] = "Windows 11 Pro"
	deps.regStr[strings.ToLower(`HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Setup\State\ImageState`)] = "IMAGE_STATE_COMPLETE"
	deps.regDWORD[strings.ToLower(`HKLM\SYSTEM\Setup\Status\SysprepStatus\GeneralizationState`)] = 7
	deps.cmdOut["manage-bde.exe"] = "Conversion Status: Fully Decrypted\nProtection Status: Protection Off"

	rep := CheckSysprepPreflight(context.Background(), deps, sysRoot)
	if !rep.OK {
		t.Fatalf("expected clean Windows to pass Sysprep preflight, got blockers=%v", rep.Blockers)
	}
	if !rep.SysprepExeFound || rep.BitLockerActive || rep.PendingReboot || rep.IsModdedBuild {
		t.Fatalf("unexpected preflight report: %+v", rep)
	}
}
