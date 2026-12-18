package contract

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestManifestRoundTripAndValidation(t *testing.T) {
	m := PostInstallManifest{
		ClientID:     "client-01",
		ServerURL:    "http://192.168.50.1:8080/",
		Hook:         HookRunOnce,
		RunnerSHA256: strings.Repeat("a", 64),
		DriverPack:   "dell-optiplex.zip",
		DriverTool:   "SDIO.zip",
		Scripts:      []string{"01-office.cmd", "02-tweak.ps1"},
		RebootAfter:  true,
	}
	raw, err := MarshalManifest(m)
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	if !bytes.HasSuffix(raw, []byte("\r\n")) {
		t.Fatal("expected CRLF ending for Windows tooling compatibility")
	}
	// Prepend BOM to verify ParseManifest tolerates BOM.
	withBOM := append([]byte{0xEF, 0xBB, 0xBF}, raw...)
	parsed, err := ParseManifest(withBOM)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if parsed.SchemaVersion != ManifestSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", parsed.SchemaVersion, ManifestSchemaVersion)
	}
	if parsed.ServerURL != "http://192.168.50.1:8080" {
		t.Fatalf("ServerURL not normalized: %q", parsed.ServerURL)
	}
	if parsed.RunnerSHA256 != m.RunnerSHA256 {
		t.Fatalf("RunnerSHA256 mismatch: %q", parsed.RunnerSHA256)
	}
}

func TestValidateSafeAssetNameRejectsUnsafe(t *testing.T) {
	bad := []string{
		"",
		" leading",
		".hidden",
		"trailing.",
		"a..b.zip",
		"../evil.zip",
		"dir/sub.zip",
		"CON.ps1",
		"nul.cmd",
		"bad;cmd.ps1",
		"bad\x00name.zip",
	}
	for _, b := range bad {
		if err := ValidateSafeAssetName(b); err == nil {
			t.Errorf("ValidateSafeAssetName(%q) unexpectedly succeeded", b)
		}
	}
	good := []string{"Intel-NIC (Win10).zip", "01_setup.cmd", "SDIO_R750.zip"}
	for _, g := range good {
		if err := ValidateSafeAssetName(g); err != nil {
			t.Errorf("ValidateSafeAssetName(%q) failed: %v", g, err)
		}
	}
}

func TestExtractZipSafelyEnforcesZipSlipAndLimits(t *testing.T) {
	makeZip := func(entries map[string][]byte) string {
		p := filepath.Join(t.TempDir(), "test.zip")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for name, data := range entries {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("rejects zip slip", func(t *testing.T) {
		zp := makeZip(map[string][]byte{"../../escape.txt": []byte("nope")})
		if _, _, err := ExtractZipSafely(zp, t.TempDir(), 10, 1024); err == nil {
			t.Fatal("expected zip-slip error")
		}
	})

	t.Run("enforces byte limit", func(t *testing.T) {
		zp := makeZip(map[string][]byte{"big.bin": bytes.Repeat([]byte("A"), 2048)})
		if _, _, err := ExtractZipSafely(zp, t.TempDir(), 10, 1024); err == nil {
			t.Fatal("expected byte-limit error")
		}
	})

	t.Run("enforces file count limit", func(t *testing.T) {
		zp := makeZip(map[string][]byte{
			"a.txt": []byte("1"),
			"b.txt": []byte("2"),
			"c.txt": []byte("3"),
		})
		if _, _, err := ExtractZipSafely(zp, t.TempDir(), 2, 1024); err == nil {
			t.Fatal("expected file-count limit error")
		}
	})
}

func TestTrimUTF8TailPreservesRuneBoundary(t *testing.T) {
	// Vietnamese multi-byte characters ("Tiếng Việt ") repeated past 64 bytes.
	raw := []byte(strings.Repeat("Tiếng Việt ", 20))
	trimmed := TrimUTF8Tail(raw, 64)
	if len(trimmed) > 64 {
		t.Fatalf("trimmed len %d > 64", len(trimmed))
	}
	if !utf8.Valid(trimmed) {
		t.Fatalf("trimmed output broke UTF-8 boundary: %q", string(trimmed))
	}
}

func TestIsValidPEHeader(t *testing.T) {
	if IsValidPEHeader([]byte("ELF")) {
		t.Fatal("ELF should not be valid PE")
	}
	// Minimal MZ prefix.
	if !IsValidPEHeader([]byte("MZ")) {
		t.Fatal("minimal MZ should pass")
	}
	// Full DOS header + PE\0\0 at offset 0x80.
	pe := make([]byte, 0x90)
	pe[0], pe[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(pe[0x3C:0x40], 0x80)
	copy(pe[0x80:0x84], []byte{'P', 'E', 0, 0})
	if !IsValidPEHeader(pe) {
		t.Fatal("valid DOS+PE header rejected")
	}
	// Corrupt PE signature at e_lfanew.
	pe[0x80] = 'X'
	if IsValidPEHeader(pe) {
		t.Fatal("corrupted PE signature should be rejected")
	}
}
