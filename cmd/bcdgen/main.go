package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"lan-deploy/internal/deploy"
)

var (
	guidPattern = regexp.MustCompile(`\{[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\}`)
	vhdMarker   = []byte{'.', 0, 'v', 0, 'h', 0, 'd', 0}
)

func main() {
	outDir := flag.String("out", filepath.Join("bootassets", "bcd"), "Output directory for bcd_uefi.template and bcd_legacy.template")
	flag.Parse()

	if err := generateTemplates(*outDir); err != nil {
		fmt.Fprintf(os.Stderr, "bcdgen: %v\n", err)
		os.Exit(1)
	}
}

func parseGUIDFromOutput(output string) (string, error) {
	m := guidPattern.FindString(output)
	if m == "" {
		return "", fmt.Errorf("failed to parse GUID from bcdedit output: %q", strings.TrimSpace(output))
	}
	return m, nil
}

func replaceFixedBytes(buf, oldPat, newPat []byte) int {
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

func isBcdTempArtifactName(leaf, candidate string) bool {
	lLeaf := strings.ToLower(leaf)
	lCand := strings.ToLower(candidate)
	if !strings.HasPrefix(lCand, lLeaf) || lCand == lLeaf {
		return false
	}
	suffix := lCand[len(lLeaf):]
	return strings.HasPrefix(suffix, ".log") ||
		strings.Contains(suffix, ".tm") ||
		strings.HasSuffix(suffix, ".blf") ||
		strings.HasSuffix(suffix, ".regtrans-ms")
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
