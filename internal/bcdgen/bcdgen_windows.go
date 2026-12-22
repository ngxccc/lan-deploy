//go:build windows

package bcdgen

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

const tempMountKey = `HKLM\LANDEPLOY_BCD_TMP`

var bcdMountMu sync.Mutex

func generateTemplates(outDir string) error {
	bcdMountMu.Lock()
	defer bcdMountMu.Unlock()

	absOut, err := filepath.Abs(strings.TrimSpace(outDir))
	if err != nil {
		return fmt.Errorf("resolve output dir %q: %w", outDir, err)
	}
	if err := os.MkdirAll(absOut, 0o755); err != nil {
		return fmt.Errorf("create output dir %s: %w", absOut, err)
	}

	uefiOut := filepath.Join(absOut, "bcd_uefi.template")
	legacyOut := filepath.Join(absOut, "bcd_legacy.template")
	uefiTmp := uefiOut + ".tmp"
	legacyTmp := legacyOut + ".tmp"
	defer func() {
		_ = os.Remove(uefiTmp)
		_ = os.Remove(legacyTmp)
	}()

	if err := generateUEFITemplate(uefiTmp); err != nil {
		return fmt.Errorf("generate UEFI BCD template: %w", err)
	}
	if err := generateLegacyTemplate(legacyTmp); err != nil {
		return fmt.Errorf("generate Legacy BCD template: %w", err)
	}
	if err := os.Rename(uefiTmp, uefiOut); err != nil {
		return fmt.Errorf("commit UEFI BCD template: %w", err)
	}
	if err := os.Rename(legacyTmp, legacyOut); err != nil {
		return fmt.Errorf("commit Legacy BCD template: %w", err)
	}

	fmt.Printf("==> SUCCESS! Generated verified BCD templates in %s:\n", absOut)
	for _, p := range []string{uefiOut, legacyOut} {
		if fi, err := os.Stat(p); err == nil {
			fmt.Printf("    %s (%d bytes)\n", filepath.Base(p), fi.Size())
		}
	}
	return nil
}

func runTool(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		return trimmed, fmt.Errorf("%s %s failed: %w\n%s", name, strings.Join(args, " "), err, trimmed)
	}
	return trimmed, nil
}

func copyFileClean(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func initializeStoreFromMicrosoftTemplate(storePath string) error {
	winDir := strings.TrimSpace(os.Getenv("WINDIR"))
	if winDir == "" {
		winDir = `C:\Windows`
	}
	msTemplate := filepath.Join(winDir, "System32", "Config", "BCD-Template")
	if _, err := os.Stat(msTemplate); err != nil {
		return fmt.Errorf("Microsoft BCD-Template not found at %s: %w", msTemplate, err)
	}
	_ = os.Chmod(storePath, 0o644)
	_ = os.Remove(storePath)
	removeBcdTempArtifacts(storePath)

	if err := copyFileClean(msTemplate, storePath); err != nil {
		return fmt.Errorf("copy BCD-Template to %s: %w", storePath, err)
	}
	// Clear read-only bit if inherited from System32\Config\BCD-Template.
	_ = os.Chmod(storePath, 0o644)
	// Remove any {memdiag} device reference so no unpatched host descriptor remains.
	_, _ = runTool("bcdedit.exe", "/store", storePath, "/delete", "{memdiag}", "/f")
	return nil
}

func ensureBootMgrObject(storePath string) error {
	if _, err := runTool("bcdedit.exe", "/store", storePath, "/enum", "{bootmgr}"); err != nil {
		if _, err := runTool("bcdedit.exe", "/store", storePath, "/create", "{bootmgr}", "/d", "Windows Boot Manager"); err != nil {
			return err
		}
	}
	return nil
}

func setBcdSystemStoreFlags(storePath string) error {
	// Guard against stale mount from an interrupted prior run.
	if _, err := runTool("reg.exe", "query", tempMountKey); err == nil {
		_, _ = runTool("reg.exe", "unload", tempMountKey)
	}

	if _, err := runTool("reg.exe", "load", tempMountKey, storePath); err != nil {
		return err
	}
	unloaded := false
	defer func() {
		if !unloaded {
			_, _ = runTool("reg.exe", "unload", tempMountKey)
		}
	}()

	descKey := tempMountKey + `\Description`
	if _, err := runTool("reg.exe", "add", descKey, "/v", "KeyName", "/t", "REG_SZ", "/d", "BCD00000000", "/f"); err != nil {
		return err
	}
	if _, err := runTool("reg.exe", "add", descKey, "/v", "System", "/t", "REG_DWORD", "/d", "1", "/f"); err != nil {
		return err
	}
	if _, err := runTool("reg.exe", "add", descKey, "/v", "TreatAsSystem", "/t", "REG_DWORD", "/d", "1", "/f"); err != nil {
		return err
	}
	// Delete stale FirmwareModified=1 if present (ignore absent value).
	_, _ = runTool("reg.exe", "delete", descKey, "/v", "FirmwareModified", "/f")

	if _, err := runTool("reg.exe", "unload", tempMountKey); err != nil {
		return err
	}
	unloaded = true
	return nil
}

func assertBcdStoreParsesCleanly(storePath string) error {
	// Always verify on a temporary copy so bcdedit /store cannot overwrite Description\KeyName
	// (e.g. back to BCD00000001) or re-set FirmwareModified=1 in the final template file.
	verifyCopy := storePath + ".verify"
	_ = os.Remove(verifyCopy)
	removeBcdTempArtifacts(verifyCopy)
	if err := copyFileClean(storePath, verifyCopy); err != nil {
		return fmt.Errorf("create verification copy: %w", err)
	}
	defer func() {
		_ = os.Remove(verifyCopy)
		removeBcdTempArtifacts(verifyCopy)
	}()

	if _, err := runTool("bcdedit.exe", "/store", verifyCopy, "/enum", "all"); err != nil {
		return fmt.Errorf("bcdedit /enum verification failed: %w", err)
	}
	return nil
}

func generateUEFITemplate(uefiOut string) error {
	fmt.Printf("==> [1/2] Generating %s via bcdedit.exe...\n", uefiOut)
	if err := initializeStoreFromMicrosoftTemplate(uefiOut); err != nil {
		return err
	}
	if err := ensureBootMgrObject(uefiOut); err != nil {
		return err
	}
	bootMgrCmds := [][]string{
		{"/store", uefiOut, "/set", "{bootmgr}", "device", "partition=C:"},
		{"/store", uefiOut, "/set", "{bootmgr}", "path", `\EFI\Microsoft\Boot\bootmgfw.efi`},
		{"/store", uefiOut, "/set", "{bootmgr}", "locale", "en-US"},
		{"/store", uefiOut, "/set", "{bootmgr}", "inherit", "{globalsettings}"},
		{"/store", uefiOut, "/set", "{bootmgr}", "timeout", "3"},
	}
	for _, args := range bootMgrCmds {
		if _, err := runTool("bcdedit.exe", args...); err != nil {
			return err
		}
	}
	removeBcdTempArtifacts(uefiOut)

	// Extract the exact 72-byte physical descriptor bcdedit just emitted for C: and replace {bootmgr} with ESP placeholder.
	hiveBytes, err := os.ReadFile(uefiOut)
	if err != nil {
		return err
	}
	hostDesc, err := extractPhysicalHostDescriptor(hiveBytes)
	if err != nil {
		return err
	}
	espPlaceholder, err := deploy.BuildPhysicalGPTDescriptor(deploy.PlaceholderUEFIDiskGUID, deploy.PlaceholderUEFIESPGUID)
	if err != nil {
		return err
	}
	espReplaced := deploy.ReplaceAllFixed(hiveBytes, hostDesc, espPlaceholder)
	if espReplaced != 1 {
		return fmt.Errorf("UEFI {bootmgr} replacement matched %d host 72-byte blocks (want 1)", espReplaced)
	}
	if err := deploy.UpdateREGFChecksum(hiveBytes); err != nil {
		return err
	}
	if err := os.WriteFile(uefiOut, hiveBytes, 0o644); err != nil {
		return err
	}

	createOut, err := runTool("bcdedit.exe", "/store", uefiOut, "/create", "/d", "Windows", "/application", "osloader")
	if err != nil {
		return err
	}
	osGUID, err := parseGUIDFromOutput(createOut)
	if err != nil {
		return err
	}

	osCmds := [][]string{
		{"/store", uefiOut, "/set", osGUID, "device", "partition=C:"},
		{"/store", uefiOut, "/set", osGUID, "osdevice", "partition=C:"},
		{"/store", uefiOut, "/set", osGUID, "path", `\Windows\system32\winload.efi`},
		{"/store", uefiOut, "/set", osGUID, "systemroot", `\Windows`},
		{"/store", uefiOut, "/set", osGUID, "locale", "en-US"},
		{"/store", uefiOut, "/set", osGUID, "inherit", "{bootloadersettings}"},
		{"/store", uefiOut, "/set", osGUID, "nx", "OptIn"},
		{"/store", uefiOut, "/set", "{bootmgr}", "default", osGUID},
		{"/store", uefiOut, "/displayorder", osGUID, "/addfirst"},
	}
	for _, args := range osCmds {
		if _, err := runTool("bcdedit.exe", args...); err != nil {
			return err
		}
	}
	removeBcdTempArtifacts(uefiOut)
	if err := setBcdSystemStoreFlags(uefiOut); err != nil {
		return err
	}
	removeBcdTempArtifacts(uefiOut)

	hiveBytes, err = os.ReadFile(uefiOut)
	if err != nil {
		return err
	}
	gptPlaceholder, err := deploy.BuildPhysicalGPTDescriptor(deploy.PlaceholderUEFIDiskGUID, deploy.PlaceholderUEFIPartGUID)
	if err != nil {
		return err
	}
	osReplaced := deploy.ReplaceAllFixed(hiveBytes, hostDesc, gptPlaceholder)
	if osReplaced < 2 {
		return fmt.Errorf("UEFI osloader replacement matched %d host 72-byte blocks (want >=2)", osReplaced)
	}
	if err := deploy.UpdateREGFChecksum(hiveBytes); err != nil {
		return err
	}
	if err := os.WriteFile(uefiOut, hiveBytes, 0o644); err != nil {
		return err
	}

	if err := assertBcdStoreParsesCleanly(uefiOut); err != nil {
		return err
	}
	finalBytes, err := os.ReadFile(uefiOut)
	if err != nil {
		return err
	}
	if bytes.Contains(finalBytes, vhdMarker) {
		return fmt.Errorf("UEFI BCD template unexpectedly contains a .vhd device reference")
	}
	if err := deploy.VerifyBCDSystemStoreDescription(finalBytes); err != nil {
		return err
	}
	if err := deploy.VerifyBCDDeviceDescriptors(finalBytes, contract.FirmwareUEFI); err != nil {
		return err
	}
	bmPath, ok, err := deploy.ReadBCDBootMgrPath(finalBytes)
	if err != nil || !ok || !strings.EqualFold(bmPath, `\EFI\Microsoft\Boot\bootmgfw.efi`) {
		return fmt.Errorf("UEFI BCD {bootmgr} path = %q (present=%v, err=%w)", bmPath, ok, err)
	}
	diskGUID, _ := deploy.EncodeWindowsGUID(deploy.PlaceholderUEFIDiskGUID)
	partGUID, _ := deploy.EncodeWindowsGUID(deploy.PlaceholderUEFIPartGUID)
	espGUID, _ := deploy.EncodeWindowsGUID(deploy.PlaceholderUEFIESPGUID)
	diskHits := bytes.Count(finalBytes, diskGUID[:])
	partHits := bytes.Count(finalBytes, partGUID[:])
	espHits := bytes.Count(finalBytes, espGUID[:])
	if diskHits < 3 || partHits < 2 || espHits < 1 {
		return fmt.Errorf("UEFI BCD placeholder check failed (DiskGUID=%d, PartGUID=%d, ESPGUID=%d)", diskHits, partHits, espHits)
	}
	fmt.Printf("    -> Verified physical GPT UEFI BCD: bootmgr=%d, osloader=%d, DiskGUID=%d, PartGUID=%d, ESPGUID=%d\n",
		espReplaced, osReplaced, diskHits, partHits, espHits)
	return nil
}

func generateLegacyTemplate(legacyOut string) error {
	fmt.Printf("==> [2/2] Generating %s via bcdedit.exe...\n", legacyOut)
	if err := initializeStoreFromMicrosoftTemplate(legacyOut); err != nil {
		return err
	}
	if err := ensureBootMgrObject(legacyOut); err != nil {
		return err
	}
	// BCD-Template carries {bootmgr}\path=\EFI\Microsoft\Boot\bootmgfw.efi on UEFI hosts; clear it for Legacy BIOS.
	_, _ = runTool("bcdedit.exe", "/store", legacyOut, "/deletevalue", "{bootmgr}", "path")

	bootMgrCmds := [][]string{
		{"/store", legacyOut, "/set", "{bootmgr}", "device", "partition=C:"},
		{"/store", legacyOut, "/set", "{bootmgr}", "locale", "en-US"},
		{"/store", legacyOut, "/set", "{bootmgr}", "inherit", "{globalsettings}"},
		{"/store", legacyOut, "/set", "{bootmgr}", "timeout", "3"},
	}
	for _, args := range bootMgrCmds {
		if _, err := runTool("bcdedit.exe", args...); err != nil {
			return err
		}
	}

	createOut, err := runTool("bcdedit.exe", "/store", legacyOut, "/create", "/d", "Windows", "/application", "osloader")
	if err != nil {
		return err
	}
	osGUID, err := parseGUIDFromOutput(createOut)
	if err != nil {
		return err
	}

	osCmds := [][]string{
		{"/store", legacyOut, "/set", osGUID, "device", "partition=C:"},
		{"/store", legacyOut, "/set", osGUID, "osdevice", "partition=C:"},
		{"/store", legacyOut, "/set", osGUID, "path", `\Windows\system32\winload.exe`},
		{"/store", legacyOut, "/set", osGUID, "systemroot", `\Windows`},
		{"/store", legacyOut, "/set", osGUID, "locale", "en-US"},
		{"/store", legacyOut, "/set", osGUID, "inherit", "{bootloadersettings}"},
		{"/store", legacyOut, "/set", osGUID, "nx", "OptIn"},
		{"/store", legacyOut, "/set", "{bootmgr}", "default", osGUID},
		{"/store", legacyOut, "/displayorder", osGUID, "/addfirst"},
	}
	for _, args := range osCmds {
		if _, err := runTool("bcdedit.exe", args...); err != nil {
			return err
		}
	}
	removeBcdTempArtifacts(legacyOut)
	if err := setBcdSystemStoreFlags(legacyOut); err != nil {
		return err
	}
	removeBcdTempArtifacts(legacyOut)

	hiveBytes, err := os.ReadFile(legacyOut)
	if err != nil {
		return err
	}
	hostDesc, err := extractPhysicalHostDescriptor(hiveBytes)
	if err != nil {
		return err
	}
	mbrPlaceholder := deploy.BuildPhysicalMBRDescriptor(deploy.PlaceholderMBRSignature, deploy.PlaceholderMBROffset)
	replaced := deploy.ReplaceAllFixed(hiveBytes, hostDesc, mbrPlaceholder)
	if replaced < 3 {
		return fmt.Errorf("Legacy BCD replacement matched %d host 72-byte blocks (want >=3)", replaced)
	}
	if err := deploy.UpdateREGFChecksum(hiveBytes); err != nil {
		return err
	}
	if err := os.WriteFile(legacyOut, hiveBytes, 0o644); err != nil {
		return err
	}

	if err := assertBcdStoreParsesCleanly(legacyOut); err != nil {
		return err
	}
	finalBytes, err := os.ReadFile(legacyOut)
	if err != nil {
		return err
	}
	if bytes.Contains(finalBytes, vhdMarker) {
		return fmt.Errorf("Legacy BCD template unexpectedly contains a .vhd device reference")
	}
	if err := deploy.VerifyBCDSystemStoreDescription(finalBytes); err != nil {
		return err
	}
	if err := deploy.VerifyBCDDeviceDescriptors(finalBytes, contract.FirmwareLegacy); err != nil {
		return err
	}
	if bmPath, ok, err := deploy.ReadBCDBootMgrPath(finalBytes); err != nil {
		return err
	} else if ok && strings.Contains(strings.ToLower(bmPath), ".efi") {
		return fmt.Errorf("Legacy BCD {bootmgr} unexpectedly kept UEFI path %q", bmPath)
	}
	var sigBytes [4]byte
	var offBytes [8]byte
	binary.LittleEndian.PutUint32(sigBytes[:], deploy.PlaceholderMBRSignature)
	binary.LittleEndian.PutUint64(offBytes[:], deploy.PlaceholderMBROffset)
	sigHits := bytes.Count(finalBytes, sigBytes[:])
	offHits := bytes.Count(finalBytes, offBytes[:])
	if sigHits < 3 || offHits < 3 {
		return fmt.Errorf("Legacy BCD placeholder check failed (MBR Sig=%d, Offset=%d; want >=3 each)", sigHits, offHits)
	}
	fmt.Printf("    -> Verified physical MBR Legacy BCD: replaced=%d, MBR Signature hits=%d, Start Offset hits=%d\n",
		replaced, sigHits, offHits)
	return nil
}

var vhdMarker = []byte{'.', 0, 'v', 0, 'h', 0, 'd', 0}

// extractPhysicalHostDescriptor reads the exact 72-byte physical BcdDevicePartitionData payload
// emitted by Microsoft bcdedit.exe for `{bootmgr} device partition=C:` from a live BCD hive.
func extractPhysicalHostDescriptor(hive []byte) ([]byte, error) {
	elem, err := deploy.ReadBCDBootMgrDevice(hive)
	if err != nil {
		return nil, fmt.Errorf("read host {bootmgr} device descriptor: %w", err)
	}
	if bytes.Contains(elem, vhdMarker) {
		return nil, fmt.Errorf("build host C: descriptor unexpectedly contains a .vhd wrapper")
	}
	if len(elem) != 88 {
		return nil, fmt.Errorf("unexpected host {bootmgr} device descriptor length %d (want 88 for physical partition)", len(elem))
	}
	devType := binary.LittleEndian.Uint32(elem[0x10:0x14])
	dataSize := binary.LittleEndian.Uint32(elem[0x18:0x1C])
	if devType != 6 || dataSize != 0x48 {
		return nil, fmt.Errorf("unexpected host {bootmgr} device descriptor header (DeviceType=%d, DataSize=0x%X)", devType, dataSize)
	}
	return append([]byte(nil), elem[0x10:0x58]...), nil
}

func removeBcdTempArtifacts(basePath string) {
	dir := filepath.Dir(basePath)
	leaf := filepath.Base(basePath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if isBcdTempArtifactName(leaf, entry.Name()) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
