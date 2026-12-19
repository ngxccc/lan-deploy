package deploy

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeOOBEUsername(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", DefaultOOBEUsername},
		{"   ", DefaultOOBEUsername},
		{"LabPC", "LabPC"},
		{`  Bad/User:Name*<>?  `, "BadUserName"},
		{"VeryLongAdministratorAccountName123", "VeryLongAdministrato"},
		{"...", DefaultOOBEUsername},
	}
	for _, tc := range cases {
		if got := SanitizeOOBEUsername(tc.in); got != tc.want {
			t.Errorf("SanitizeOOBEUsername(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildOOBEUnattendXMLValidAndComplete(t *testing.T) {
	raw := BuildOOBEUnattendXML("LabAdmin", "")
	text := string(raw)

	// Must be well-formed XML.
	var doc interface{}
	if err := xml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("BuildOOBEUnattendXML produced invalid XML: %v", err)
	}

	requiredSnippets := []string{
		PostInstallUnattendMarker,
		"<HideEULAPage>true</HideEULAPage>",
		"<HideLocalAccountScreen>true</HideLocalAccountScreen>",
		"<HideOnlineAccountScreens>true</HideOnlineAccountScreens>",
		"<HideWirelessSetupInOOBE>true</HideWirelessSetupInOOBE>",
		"<ProtectYourPC>3</ProtectYourPC>",
		"<SkipMachineOOBE>true</SkipMachineOOBE>",
		"<SkipUserOOBE>true</SkipUserOOBE>",
		"<TimeZone>SE Asia Standard Time</TimeZone>",
		"<Name>LabAdmin</Name>",
		"<Group>Administrators</Group>",
		"<Username>LabAdmin</Username>",
		"<LogonCount>1</LogonCount>",
		"BypassNRO",
	}
	for _, want := range requiredSnippets {
		if !strings.Contains(text, want) {
			t.Errorf("unattend.xml missing expected snippet %q", want)
		}
	}
}

func TestInstallUnattendXMLIdempotentAndPreservesOrig(t *testing.T) {
	winMount := t.TempDir()
	pantherDir := filepath.Join(winMount, "Windows", "Panther")
	if err := os.MkdirAll(pantherDir, 0o755); err != nil {
		t.Fatal(err)
	}

	oemContent := "<unattend><oem/></unattend>"
	if err := os.WriteFile(filepath.Join(pantherDir, "unattend.xml"), []byte(oemContent), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := InstallUnattendXML(winMount, "StudentAdmin"); err != nil {
		t.Fatalf("first InstallUnattendXML failed: %v", err)
	}

	backupRaw, err := os.ReadFile(filepath.Join(pantherDir, PostInstallUnattendOrigName))
	if err != nil {
		t.Fatalf("expected OEM unattend backup: %v", err)
	}
	if string(backupRaw) != oemContent {
		t.Fatalf("backup content = %q, want %q", string(backupRaw), oemContent)
	}

	written, err := os.ReadFile(filepath.Join(pantherDir, "unattend.xml"))
	if err != nil {
		t.Fatalf("read written unattend.xml: %v", err)
	}
	if !strings.Contains(string(written), "<Name>StudentAdmin</Name>") {
		t.Fatalf("written unattend.xml missing StudentAdmin")
	}

	// Second call must be idempotent and keep the original OEM backup intact.
	if err := InstallUnattendXML(winMount, "Lab2"); err != nil {
		t.Fatalf("second InstallUnattendXML failed: %v", err)
	}
	backupAfter, err := os.ReadFile(filepath.Join(pantherDir, PostInstallUnattendOrigName))
	if err != nil || string(backupAfter) != oemContent {
		t.Fatalf("OEM backup was overwritten on second install")
	}
}
