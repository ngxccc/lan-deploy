package deploy

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"lan-deploy/internal/contract"
)

// Exact placeholder constants coordinated with internal/bcdgen.
const (
	PlaceholderUEFIDiskGUID        = "11111111-2222-3333-4444-555555555555"
	PlaceholderUEFIPartGUID        = "66666666-7777-8888-9999-aaaaaaaaaaaa"
	PlaceholderUEFIESPGUID         = "77777777-8888-9999-aaaa-bbbbbbbbbbbb"
	PlaceholderMBRSignature uint32 = 0xDEADBEEF
	PlaceholderMBROffset    uint64 = 0x0000000000100000 // 1 MiB
)

const regfHeaderSize = 512

// EncodeWindowsGUID converts a standard UUID string ("xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx",
// with optional curly braces) into the 16-byte Microsoft mixed-endian GUID representation:
// Data1 (uint32 LE), Data2 (uint16 LE), Data3 (uint16 LE), Data4 (8 bytes big-endian).
func EncodeWindowsGUID(uuidStr string) ([16]byte, error) {
	var out [16]byte
	s := strings.TrimSpace(uuidStr)
	s = strings.TrimPrefix(s, "{")
	s = strings.TrimSuffix(s, "}")

	parts := strings.Split(s, "-")
	if len(parts) != 5 ||
		len(parts[0]) != 8 ||
		len(parts[1]) != 4 ||
		len(parts[2]) != 4 ||
		len(parts[3]) != 4 ||
		len(parts[4]) != 12 {
		return out, fmt.Errorf("invalid UUID format: %q", uuidStr)
	}

	raw, err := hex.DecodeString(strings.Join(parts, ""))
	if err != nil || len(raw) != 16 {
		return out, fmt.Errorf("invalid hex in UUID %q: %w", uuidStr, err)
	}

	// Data1 (4 bytes): reverse byte order (LE)
	out[0], out[1], out[2], out[3] = raw[3], raw[2], raw[1], raw[0]
	// Data2 (2 bytes): reverse byte order (LE)
	out[4], out[5] = raw[5], raw[4]
	// Data3 (2 bytes): reverse byte order (LE)
	out[6], out[7] = raw[7], raw[6]
	// Data4 (8 bytes): keep big-endian order
	copy(out[8:16], raw[8:16])

	return out, nil
}

// ComputeREGFChecksum computes the 32-bit Windows REGF registry hive header checksum
// over the first 127 little-endian uint32 words (bytes 0..507), applying the Windows
// special values (0xFFFFFFFF -> 0xFFFFFFFE, 0x00000000 -> 0x00000001).
func ComputeREGFChecksum(hive []byte) (uint32, error) {
	if len(hive) < regfHeaderSize {
		return 0, fmt.Errorf("invalid REGF hive: length %d < %d", len(hive), regfHeaderSize)
	}
	if string(hive[0:4]) != "regf" {
		return 0, fmt.Errorf("invalid REGF hive: missing \"regf\" magic header")
	}

	var sum uint32
	for off := 0; off < 508; off += 4 {
		sum ^= binary.LittleEndian.Uint32(hive[off : off+4])
	}
	if sum == 0xFFFFFFFF {
		sum = 0xFFFFFFFE
	} else if sum == 0x00000000 {
		sum = 0x00000001
	}
	return sum, nil
}

// UpdateREGFChecksum validates the REGF header and writes the updated XOR checksum
// into bytes 508..511 in little-endian order.
func UpdateREGFChecksum(hive []byte) error {
	sum, err := ComputeREGFChecksum(hive)
	if err != nil {
		return err
	}
	binary.LittleEndian.PutUint32(hive[508:512], sum)
	return nil
}

// VerifyREGFChecksum verifies that the REGF checksum stored at bytes 508..511 matches
// the computed checksum of bytes 0..507.
func VerifyREGFChecksum(hive []byte) error {
	expected, err := ComputeREGFChecksum(hive)
	if err != nil {
		return err
	}
	actual := binary.LittleEndian.Uint32(hive[508:512])
	if actual != expected {
		return fmt.Errorf("REGF checksum mismatch: stored 0x%08X != computed 0x%08X", actual, expected)
	}
	return nil
}

// ReplaceAllFixed replaces all non-overlapping occurrences of oldPat with newPat (must be equal length) in buf in place.
func ReplaceAllFixed(buf, oldPat, newPat []byte) int {
	if len(oldPat) == 0 || len(oldPat) != len(newPat) {
		return 0
	}
	count := 0
	pos := 0
	for pos <= len(buf)-len(oldPat) {
		idx := bytes.Index(buf[pos:], oldPat)
		if idx < 0 {
			break
		}
		copy(buf[pos+idx:pos+idx+len(newPat)], newPat)
		count++
		pos += idx + len(newPat)
	}
	return count
}

// PatchUEFIBCD clones a UEFI BCD REGF template, replaces all occurrences of
// PlaceholderUEFIDiskGUID and PlaceholderUEFIPartGUID with the target GPT GUIDs,
// and updates the REGF header checksum.
func PatchUEFIBCD(template []byte, diskGUID string, partGUID string) ([]byte, error) {
	return PatchUEFIBCDWithESP(template, diskGUID, partGUID, "")
}

// PatchUEFIBCDWithESP clones a UEFI BCD REGF template, replaces PlaceholderUEFIDiskGUID,
// PlaceholderUEFIPartGUID, and (when present in the template) PlaceholderUEFIESPGUID
// with the target GPT GUIDs, and updates the REGF header checksum.
// If espPartGUID is empty while PlaceholderUEFIESPGUID is present, partGUID is used.
func PatchUEFIBCDWithESP(template []byte, diskGUID string, partGUID string, espPartGUID string) ([]byte, error) {
	if _, err := ComputeREGFChecksum(template); err != nil {
		return nil, fmt.Errorf("patch UEFI BCD: %w", err)
	}

	oldDisk, err := EncodeWindowsGUID(PlaceholderUEFIDiskGUID)
	if err != nil {
		return nil, err
	}
	oldPart, err := EncodeWindowsGUID(PlaceholderUEFIPartGUID)
	if err != nil {
		return nil, err
	}
	oldESP, err := EncodeWindowsGUID(PlaceholderUEFIESPGUID)
	if err != nil {
		return nil, err
	}
	newDisk, err := EncodeWindowsGUID(diskGUID)
	if err != nil {
		return nil, fmt.Errorf("patch UEFI BCD: invalid disk GUID: %w", err)
	}
	newPart, err := EncodeWindowsGUID(partGUID)
	if err != nil {
		return nil, fmt.Errorf("patch UEFI BCD: invalid partition GUID: %w", err)
	}
	targetESP := strings.TrimSpace(espPartGUID)
	if targetESP == "" {
		targetESP = partGUID
	}
	newESP, err := EncodeWindowsGUID(targetESP)
	if err != nil {
		return nil, fmt.Errorf("patch UEFI BCD: invalid ESP partition GUID: %w", err)
	}

	out := make([]byte, len(template))
	copy(out, template)

	diskCount := ReplaceAllFixed(out, oldDisk[:], newDisk[:])
	if diskCount == 0 {
		return nil, fmt.Errorf("patch UEFI BCD: placeholder disk GUID %s not found in template", PlaceholderUEFIDiskGUID)
	}
	partCount := ReplaceAllFixed(out, oldPart[:], newPart[:])
	if partCount == 0 {
		return nil, fmt.Errorf("patch UEFI BCD: placeholder partition GUID %s not found in template", PlaceholderUEFIPartGUID)
	}
	_ = ReplaceAllFixed(out, oldESP[:], newESP[:])
	// Always enforce {bootmgr}\Elements\11000001 -> ESP partition GUID in valid REGF hives
	// so {bootmgr} never falls back to the Windows partition GUID on older templates.
	patchBCDBootMgrGPTDevice(out, newDisk, newESP)

	if err := UpdateREGFChecksum(out); err != nil {
		return nil, fmt.Errorf("patch UEFI BCD: %w", err)
	}
	return out, nil
}

// PatchLegacyBCD clones a Legacy BIOS MBR BCD REGF template, replaces all occurrences
// of the placeholder MBR disk signature (0xDEADBEEF LE) and partition byte offset
// (0x0000000000100000 LE), and updates the REGF header checksum.
//
// In a Windows BCD Legacy MBR partition element (type 0x06, disk type 0x01 = MBR),
// the 8-byte LE partition start byte offset and 4-byte LE MBR disk signature live
// inside the same 88-byte element (typically 0x18 bytes apart). This function first
// replaces offsets paired within +/-64 bytes of each matched signature to avoid
// touching unrelated REGF metadata, falling back to a hive-body scan if needed.
func PatchLegacyBCD(template []byte, diskSig uint32, partStartBytes uint64) ([]byte, error) {
	if _, err := ComputeREGFChecksum(template); err != nil {
		return nil, fmt.Errorf("patch Legacy BCD: %w", err)
	}
	if diskSig == 0 {
		return nil, fmt.Errorf("patch Legacy BCD: disk signature must be non-zero")
	}
	if partStartBytes == 0 {
		return nil, fmt.Errorf("patch Legacy BCD: partition start offset must be non-zero")
	}

	var oldSig, newSig [4]byte
	binary.LittleEndian.PutUint32(oldSig[:], PlaceholderMBRSignature)
	binary.LittleEndian.PutUint32(newSig[:], diskSig)

	var oldOff, newOff [8]byte
	binary.LittleEndian.PutUint64(oldOff[:], PlaceholderMBROffset)
	binary.LittleEndian.PutUint64(newOff[:], partStartBytes)

	out := make([]byte, len(template))
	copy(out, template)

	// Locate all placeholder MBR signature positions in the hive body (after REGF header).
	var sigPositions []int
	scanPos := regfHeaderSize
	for scanPos <= len(out)-4 {
		idx := bytes.Index(out[scanPos:], oldSig[:])
		if idx < 0 {
			break
		}
		absPos := scanPos + idx
		sigPositions = append(sigPositions, absPos)
		copy(out[absPos:absPos+4], newSig[:])
		scanPos = absPos + 4
	}
	if len(sigPositions) == 0 {
		return nil, fmt.Errorf("patch Legacy BCD: placeholder MBR signature 0x%08X not found in template", PlaceholderMBRSignature)
	}

	// Replace paired 8-byte partition byte offsets adjacent to each MBR signature element.
	offsetCount := 0
	for _, sigPos := range sigPositions {
		winStart := sigPos - 64
		if winStart < regfHeaderSize {
			winStart = regfHeaderSize
		}
		winEnd := sigPos + 64
		if winEnd > len(out) {
			winEnd = len(out)
		}
		offsetCount += ReplaceAllFixed(out[winStart:winEnd], oldOff[:], newOff[:])
	}

	// Fallback: if template stores offset outside +/-64 bytes of signature, scan the hive body.
	if offsetCount == 0 {
		offsetCount = ReplaceAllFixed(out[regfHeaderSize:], oldOff[:], newOff[:])
	}
	if offsetCount == 0 {
		return nil, fmt.Errorf("patch Legacy BCD: placeholder MBR partition offset 0x%016X not found in template", PlaceholderMBROffset)
	}

	if err := UpdateREGFChecksum(out); err != nil {
		return nil, fmt.Errorf("patch Legacy BCD: %w", err)
	}
	return out, nil
}

// InstallBootloader installs Windows EFI or Legacy BIOS boot files and the patched BCD hive,
// executing host bootloader tools (efibootmgr, ms-sys) through runner (or OSCommandRunner if nil).
func InstallBootloader(
	ctx context.Context,
	runner CommandRunner,
	plan *PartitionPlan,
	winMount string,
	espMount string,
	patchedBCD []byte,
	logf func(string, ...interface{}),
) error {
	if plan == nil {
		return fmt.Errorf("install bootloader: partition plan is nil")
	}
	if err := VerifyREGFChecksum(patchedBCD); err != nil {
		return fmt.Errorf("install bootloader: invalid patched BCD: %w", err)
	}
	if strings.TrimSpace(winMount) == "" {
		return fmt.Errorf("install bootloader: Windows mount path is required")
	}

	r := commandRunnerOrDefault(runner)
	log := func(format string, args ...interface{}) {
		if logf != nil {
			logf(format, args...)
		}
	}

	switch plan.Firmware {
	case contract.FirmwareUEFI:
		if strings.TrimSpace(espMount) == "" {
			return fmt.Errorf("install bootloader: ESP mount path is required for UEFI")
		}
		efiSrc := filepath.Join(winMount, "Windows", "Boot", "EFI")
		fontsSrc := filepath.Join(winMount, "Windows", "Boot", "Fonts")
		resourcesSrc := filepath.Join(winMount, "Windows", "Boot", "Resources")
		msBootDst := filepath.Join(espMount, "EFI", "Microsoft", "Boot")
		msFontsDst := filepath.Join(msBootDst, "Fonts")
		msResourcesDst := filepath.Join(msBootDst, "Resources")
		fallbackDir := filepath.Join(espMount, "EFI", "Boot")
		fallbackEFI := filepath.Join(fallbackDir, "bootx64.efi")
		bcdDst := filepath.Join(msBootDst, "BCD")

		if err := os.MkdirAll(msFontsDst, 0o755); err != nil {
			return fmt.Errorf("create EFI Microsoft Boot dir: %w", err)
		}
		if err := os.MkdirAll(fallbackDir, 0o755); err != nil {
			return fmt.Errorf("create EFI fallback dir: %w", err)
		}
		if err := copyDirContents(efiSrc, msBootDst); err != nil {
			return fmt.Errorf("copy Windows/Boot/EFI: %w", err)
		}
		if err := copyFile(filepath.Join(msBootDst, "bootmgfw.efi"), fallbackEFI); err != nil {
			return fmt.Errorf("install UEFI fallback bootx64.efi: %w", err)
		}
		if _, err := os.Stat(fontsSrc); err == nil {
			if err := copyDirContents(fontsSrc, msFontsDst); err != nil {
				return fmt.Errorf("copy Windows/Boot/Fonts: %w", err)
			}
		}
		if _, err := os.Stat(resourcesSrc); err == nil {
			if err := copyDirContents(resourcesSrc, msResourcesDst); err != nil {
				return fmt.Errorf("copy Windows/Boot/Resources: %w", err)
			}
		}
		if err := os.WriteFile(bcdDst, patchedBCD, 0o644); err != nil {
			return fmt.Errorf("write UEFI BCD: %w", err)
		}
		log("[BOOT] Installed UEFI boot files (bootx64.efi + BCD bytes=%d)", len(patchedBCD))

		const (
			windowsBootLabel  = "Windows Boot Manager"
			windowsBootLoader = `\EFI\Microsoft\Boot\bootmgfw.efi`
		)
		listOut, listErr := r.Run(ctx, CommandSpec{Name: "efibootmgr", Args: []string{"-v"}})
		if listErr != nil {
			if errors.Is(listErr, exec.ErrNotFound) {
				log("[WARN] efibootmgr not found in PATH; relying on EFI/Boot/bootx64.efi fallback")
				return nil
			}
			log("[WARN] efibootmgr -v list failed; skipping entry creation to avoid duplicates (fallback bootx64.efi is installed): %v", listErr)
			return nil
		}
		removed := 0
		for _, entry := range parseEFIBootEntries(string(listOut)) {
			if !isStaleWindowsBootEntry(entry, windowsBootLabel, windowsBootLoader) {
				continue
			}
			if _, delErr := r.Run(ctx, CommandSpec{
				Name: "efibootmgr",
				Args: []string{"-b", entry.ID, "-B"},
			}); delErr != nil {
				log("[WARN] Failed to remove stale UEFI entry Boot%s (%s): %v", entry.ID, entry.Label, delErr)
			} else {
				removed++
				log("[BOOT] Removed stale UEFI entry Boot%s: %s", entry.ID, entry.Label)
			}
		}
		if removed == 0 {
			log("[BOOT] No stale UEFI Windows Boot Manager entries found")
		}

		espPartNum := extractPartitionNumber(plan.ESPPartPath)
		baseArgs := []string{
			"-c",
			"-d", plan.DiskPath,
			"-p", espPartNum,
			"-L", windowsBootLabel,
			"-l", windowsBootLoader,
		}
		var (
			optDataPath string
			optCleanup  func()
		)
		if path, cleanup, tmpErr := writeWindowsBootMgrOptionalData(); tmpErr != nil {
			log("[WARN] Failed to stage Windows Boot Manager OptionalData (creating bare entry): %v", tmpErr)
		} else {
			optDataPath = path
			optCleanup = cleanup
			defer optCleanup()
		}

		efiArgs := baseArgs
		if optDataPath != "" {
			efiArgs = append(append([]string(nil), baseArgs...), "-@", optDataPath)
		}
		createOut, err := r.Run(ctx, CommandSpec{Name: "efibootmgr", Args: efiArgs})
		if err != nil && optDataPath != "" && !errors.Is(err, exec.ErrNotFound) {
			log("[WARN] efibootmgr -@ registration failed (retrying without OptionalData): %v", err)
			createOut, err = r.Run(ctx, CommandSpec{Name: "efibootmgr", Args: baseArgs})
		}
		if err != nil {
			if errors.Is(err, exec.ErrNotFound) {
				log("[WARN] efibootmgr not found in PATH; relying on EFI/Boot/bootx64.efi fallback")
			} else {
				log("[WARN] efibootmgr registration failed (fallback bootx64.efi is installed): %v", err)
			}
		} else {
			log("[BOOT] Registered UEFI entry: %s", windowsBootLabel)
			logEFIBootSummary(log, string(createOut), windowsBootLabel, windowsBootLoader)
		}
		return nil

	case contract.FirmwareLegacy:
		bootmgrSrc := filepath.Join(winMount, "Windows", "Boot", "PCAT", "bootmgr")
		bootmgrDst := filepath.Join(winMount, "bootmgr")
		fontsSrc := filepath.Join(winMount, "Windows", "Boot", "Fonts")
		resourcesSrc := filepath.Join(winMount, "Windows", "Boot", "Resources")
		bootDir := filepath.Join(winMount, "Boot")
		fontsDst := filepath.Join(bootDir, "Fonts")
		resourcesDst := filepath.Join(bootDir, "Resources")
		bcdDst := filepath.Join(bootDir, "BCD")

		if _, err := r.Run(ctx, CommandSpec{Name: "ms-sys", Args: []string{"-7", plan.DiskPath}}); err != nil {
			if errors.Is(err, exec.ErrNotFound) {
				log("[WARN] ms-sys not found in PATH; skipping Legacy MBR bootcode write")
			} else {
				return fmt.Errorf("ms-sys -7 %s failed: %w", plan.DiskPath, err)
			}
		} else if _, err := r.Run(ctx, CommandSpec{Name: "ms-sys", Args: []string{"-n", plan.WindowsPartPath}}); err != nil {
			return fmt.Errorf("ms-sys -n %s failed: %w", plan.WindowsPartPath, err)
		}
		if err := os.MkdirAll(fontsDst, 0o755); err != nil {
			return fmt.Errorf("create Legacy Boot/Fonts dir: %w", err)
		}
		if err := copyFile(bootmgrSrc, bootmgrDst); err != nil {
			return fmt.Errorf("copy bootmgr: %w", err)
		}
		if _, err := os.Stat(fontsSrc); err == nil {
			if err := copyDirContents(fontsSrc, fontsDst); err != nil {
				return fmt.Errorf("copy Legacy Boot/Fonts: %w", err)
			}
		}
		if _, err := os.Stat(resourcesSrc); err == nil {
			if err := copyDirContents(resourcesSrc, resourcesDst); err != nil {
				return fmt.Errorf("copy Legacy Boot/Resources: %w", err)
			}
		}
		if err := os.WriteFile(bcdDst, patchedBCD, 0o644); err != nil {
			return fmt.Errorf("write Legacy BCD: %w", err)
		}
		log("[BOOT] Installed Legacy boot files (bootmgr + BCD bytes=%d)", len(patchedBCD))
		return nil

	default:
		return fmt.Errorf("install bootloader: unsupported firmware mode %q", plan.Firmware)
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

func copyDirContents(srcDir, dstDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, entry := range entries {
		srcPath := filepath.Join(srcDir, entry.Name())
		dstPath := filepath.Join(dstDir, entry.Name())
		if entry.IsDir() {
			if err := copyDirContents(srcPath, dstPath); err != nil {
				return err
			}
		} else {
			// Skip dangling NTFS reparse points / symlinks (e.g. SecureBootRecovery.efi
			// after wimlib capture/apply on ntfs-3g); critical files like bootmgfw.efi
			// are explicitly validated by the caller.
			if entry.Type()&os.ModeSymlink != 0 {
				if _, err := os.Stat(srcPath); errors.Is(err, os.ErrNotExist) {
					continue
				}
			}
			if err := copyFile(srcPath, dstPath); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return err
			}
		}
	}
	return nil
}

type efiBootEntry struct {
	ID         string
	Active     bool
	Label      string
	DevicePath string
}

var efiDevicePathPrefixes = []string{
	"hd(",
	"pciroot(",
	"venhw(",
	"fv(",
	"usb(",
	"scsi(",
	"sata(",
	"acpi(",
	"memorymapped(",
	"file(",
}

// parseEFIBootEntries parses `efibootmgr` / `efibootmgr -v` output into structured entries,
// handling both tab-delimited and space-delimited labels before UEFI device path tokens.
func parseEFIBootEntries(output string) []efiBootEntry {
	var entries []efiBootEntry
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if len(line) < 9 || !strings.HasPrefix(line, "Boot") {
			continue
		}
		id := line[4:8]
		if !isHex4(id) {
			continue
		}
		rest := line[8:]
		active := false
		if strings.HasPrefix(rest, "*") {
			active = true
			rest = rest[1:]
		}
		if rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
			continue
		}
		rest = strings.TrimLeft(rest, " \t")
		label, devPath := splitEFILabelAndPath(rest)
		entries = append(entries, efiBootEntry{
			ID:         strings.ToUpper(id),
			Active:     active,
			Label:      label,
			DevicePath: devPath,
		})
	}
	return entries
}

func splitEFILabelAndPath(rest string) (label, devPath string) {
	splitIdx := -1
	if tab := strings.IndexByte(rest, '\t'); tab >= 0 {
		splitIdx = tab
	}
	lower := strings.ToLower(rest)
	for _, prefix := range efiDevicePathPrefixes {
		if idx := indexWordPrefixed(lower, prefix); idx >= 0 && (splitIdx < 0 || idx < splitIdx) {
			splitIdx = idx
		}
	}
	if splitIdx < 0 {
		return strings.TrimSpace(rest), ""
	}
	return strings.TrimSpace(rest[:splitIdx]), strings.TrimSpace(rest[splitIdx:])
}

func indexWordPrefixed(lower, prefix string) int {
	offset := 0
	for {
		idx := strings.Index(lower[offset:], prefix)
		if idx < 0 {
			return -1
		}
		pos := offset + idx
		if pos > 0 && (lower[pos-1] == ' ' || lower[pos-1] == '\t') {
			return pos
		}
		offset = pos + len(prefix)
	}
}

func extractPartitionNumber(partPath string) string {
	s := strings.TrimSpace(partPath)
	i := len(s)
	for i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
		i--
	}
	if i < len(s) {
		num := strings.TrimLeft(s[i:], "0")
		if num != "" {
			return num
		}
	}
	return "1"
}

func isStaleWindowsBootEntry(entry efiBootEntry, targetLabel, targetLoader string) bool {
	if targetLabel != "" && strings.EqualFold(entry.Label, targetLabel) {
		return true
	}
	if targetLoader != "" && entry.DevicePath != "" {
		return strings.Contains(strings.ToLower(entry.DevicePath), strings.ToLower(targetLoader))
	}
	return false
}

const windowsBootMgrObjectGUID = "{9dea862c-5cdd-4e70-acc1-f32b344d4795}"

func windowsBootMgrOptionalData() []byte {
	const totalLen = 0x88
	const osLoadPathOffset = 0x78
	buf := make([]byte, totalLen)
	copy(buf[0x00:], "WINDOWS\x00")
	binary.LittleEndian.PutUint32(buf[0x08:0x0c], 1)
	binary.LittleEndian.PutUint32(buf[0x0c:0x10], totalLen)
	binary.LittleEndian.PutUint32(buf[0x10:0x14], osLoadPathOffset)

	opt := "BCDOBJECT=" + windowsBootMgrObjectGUID
	pos := 0x14
	for i := 0; i < len(opt); i++ {
		binary.LittleEndian.PutUint16(buf[pos:pos+2], uint16(opt[i]))
		pos += 2
	}
	// Null terminator (0x0000) and 2-byte alignment pad remain zeroed up to 0x78.
	binary.LittleEndian.PutUint32(buf[0x78:0x7c], 1)
	binary.LittleEndian.PutUint32(buf[0x7c:0x80], 0x10)
	binary.LittleEndian.PutUint32(buf[0x80:0x84], 4)
	copy(buf[0x84:0x88], []byte{0x7f, 0xff, 0x04, 0x00})
	return buf
}

func writeWindowsBootMgrOptionalData() (string, func(), error) {
	f, err := os.CreateTemp("", "lan-deploy-win-optdata-*.bin")
	if err != nil {
		return "", nil, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	if _, err := f.Write(windowsBootMgrOptionalData()); err != nil {
		_ = f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

func logEFIBootSummary(log func(string, ...any), output, targetLabel, targetLoader string) {
	if strings.TrimSpace(output) == "" {
		return
	}
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "BootOrder:") {
			if order := strings.TrimSpace(strings.TrimPrefix(line, "BootOrder:")); order != "" {
				log("[BOOT] UEFI BootOrder: %s", order)
			}
			break
		}
	}
	matches := make([]string, 0, 2)
	for _, entry := range parseEFIBootEntries(output) {
		if isStaleWindowsBootEntry(entry, targetLabel, targetLoader) {
			matches = append(matches, fmt.Sprintf("Boot%s", entry.ID))
		}
	}
	if len(matches) > 0 {
		log("[BOOT] UEFI Windows entries after registration (%d): %s", len(matches), strings.Join(matches, ", "))
	}
}

func isHex4(s string) bool {
	if len(s) != 4 {
		return false
	}
	for i := 0; i < 4; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
