package contract

import (
	"strings"
	"testing"
)

func TestOffice365ConfigNormalizeValidateAndRenderXML(t *testing.T) {
	def := DefaultOffice365Config()
	if def.ProductID != "O365ProPlusRetail" || def.Arch != "64" || def.Channel != "Current" || !def.RemoveMSI {
		t.Fatalf("unexpected default office365 config: %+v", def)
	}
	if err := ValidateOffice365Config(&def); err != nil {
		t.Fatalf("default config should validate: %v", err)
	}

	// Normalization of defaults and LTSC channel selection.
	ltsc := NormalizeOffice365Config(&Office365Config{
		Enabled:   true,
		ProductID: "ProPlus2024Volume",
		PIDKey:    "abcde-12345-fghij-67890-klmno",
	})
	if ltsc.Channel != "PerpetualVL2024" {
		t.Fatalf("expected PerpetualVL2024 channel for ProPlus2024Volume, got %q", ltsc.Channel)
	}
	if ltsc.Arch != "64" {
		t.Fatalf("expected default arch 64, got %q", ltsc.Arch)
	}
	if ltsc.PIDKey != "ABCDE-12345-FGHIJ-67890-KLMNO" {
		t.Fatalf("expected uppercased PIDKey, got %q", ltsc.PIDKey)
	}
	if err := ValidateOffice365Config(ltsc); err != nil {
		t.Fatalf("normalized LTSC config should validate: %v", err)
	}

	// Render XML with SourcePath, ExtraProducts, ExcludedApps, SharedComputerLicensing, RemoveMSI, PinIconsToTaskbar.
	cfg := &Office365Config{
		Enabled:                 true,
		ProductID:               "O365ProPlusRetail",
		ExtraProducts:           []string{"VisioProRetail", "ProjectProRetail"},
		Arch:                    "64",
		Channel:                 "MonthlyEnterprise",
		Languages:               []string{"en-us", "vi-vn"},
		Apps:                    []string{"Word", "Excel", "PowerPoint"},
		SharedComputerLicensing: true,
		RemoveMSI:               true,
		UpdateEnabled:           false,
		PinIconsToTaskbar:       true,
	}
	xmlStr, err := RenderOffice365ConfigXML(cfg, `\\192.168.1.10\postinstall\office365`)
	if err != nil {
		t.Fatalf("RenderOffice365ConfigXML failed: %v", err)
	}
	for _, want := range []string{
		`OfficeClientEdition="64"`,
		`Channel="MonthlyEnterprise"`,
		`SourcePath="\\192.168.1.10\postinstall\office365"`,
		`Product ID="O365ProPlusRetail"`,
		`Product ID="VisioProRetail"`,
		`Product ID="ProjectProRetail"`,
		`Language ID="en-us"`,
		`Language ID="vi-vn"`,
		`<ExcludeApp ID="Outlook"`,
		`<ExcludeApp ID="Teams"`,
		`<RemoveMSI`,
		`Display Level="None" AcceptEULA="TRUE"`,
		`Name="SharedComputerLicensing" Value="1"`,
		`Name="PinIconsToTaskbar" Value="TRUE"`,
		`Name="FORCEAPPSHUTDOWN" Value="TRUE"`,
		`<Updates Enabled="FALSE"`,
	} {
		if !strings.Contains(xmlStr, want) {
			t.Errorf("rendered XML missing %q:\n%s", want, xmlStr)
		}
	}
	for _, forbidden := range []string{
		`<ExcludeApp ID="Word"`,
		`<ExcludeApp ID="Excel"`,
		`<ExcludeApp ID="PowerPoint"`,
	} {
		if strings.Contains(xmlStr, forbidden) {
			t.Errorf("rendered XML should not exclude included app %q:\n%s", forbidden, xmlStr)
		}
	}

	// Validation rejections.
	badCases := []Office365Config{
		{Enabled: true, ProductID: "UnknownSKU", Arch: "64", Channel: "Current", Languages: []string{"en-us"}, Apps: []string{"Word"}},
		{Enabled: true, ProductID: "O365ProPlusRetail", Arch: "128", Channel: "Current", Languages: []string{"en-us"}, Apps: []string{"Word"}},
		{Enabled: true, ProductID: "O365ProPlusRetail", Arch: "64", Channel: "Bogus", Languages: []string{"en-us"}, Apps: []string{"Word"}},
		{Enabled: true, ProductID: "O365ProPlusRetail", Arch: "64", Channel: "Current", Languages: []string{"zz-zz"}, Apps: []string{"Word"}},
		{Enabled: true, ProductID: "O365ProPlusRetail", Arch: "64", Channel: "Current", Languages: []string{"en-us"}, Apps: []string{"Photoshop"}},
		{Enabled: true, ProductID: "O365ProPlusRetail", ExtraProducts: []string{"BadExtra"}, Arch: "64", Channel: "Current", Languages: []string{"en-us"}, Apps: []string{"Word"}},
		{Enabled: true, ProductID: "O365ProPlusRetail", Arch: "64", Channel: "Current", Languages: []string{"en-us"}, Apps: []string{"Word"}, PIDKey: "BAD-KEY"},
	}
	for i := range badCases {
		if err := ValidateOffice365Config(&badCases[i]); err == nil {
			t.Errorf("badCase[%d] unexpectedly passed validation: %+v", i, badCases[i])
		}
	}
}

func TestBuiltinTaskLANNetworkFixRegistered(t *testing.T) {
	if !IsValidBuiltinTaskID(BuiltinTaskLANNetworkFix) {
		t.Fatalf("expected %q to be a valid builtin task ID", BuiltinTaskLANNetworkFix)
	}
	found := false
	for _, spec := range BuiltinPostInstallTasks() {
		if spec.ID == BuiltinTaskLANNetworkFix && spec.Category == "system" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected %q in BuiltinPostInstallTasks() category system", BuiltinTaskLANNetworkFix)
	}
}
