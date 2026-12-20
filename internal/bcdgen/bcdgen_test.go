package bcdgen

import (
	"bytes"
	"testing"

	"lan-deploy/internal/contract"
	"lan-deploy/internal/deploy"
)

func TestParseGUIDFromOutput(t *testing.T) {
	got, err := parseGUIDFromOutput("The entry {a1b2c3d4-e5f6-7890-abcd-ef1234567890} was successfully created.")
	if err != nil {
		t.Fatalf("parseGUIDFromOutput failed: %v", err)
	}
	if got != "{a1b2c3d4-e5f6-7890-abcd-ef1234567890}" {
		t.Fatalf("got %q", got)
	}
	if _, err := parseGUIDFromOutput("no guid here"); err == nil {
		t.Fatal("expected error when GUID is missing")
	}
}

func TestIsBcdTempArtifactName(t *testing.T) {
	yes := []string{
		"bcd_uefi.template.LOG",
		"bcd_uefi.template.LOG1",
		"bcd_uefi.template.LOG2",
		"bcd_uefi.template.TM.blf",
		"bcd_uefi.template.TMContainer00000000000000000001.regtrans-ms",
	}
	for _, name := range yes {
		if !isBcdTempArtifactName("bcd_uefi.template", name) {
			t.Errorf("expected %q to be treated as BCD temp artifact", name)
		}
	}
	no := []string{
		"bcd_uefi.template",
		"bcd_legacy.template",
		"bcd_uefi.template.bak",
	}
	for _, name := range no {
		if isBcdTempArtifactName("bcd_uefi.template", name) {
			t.Errorf("expected %q NOT to be treated as BCD temp artifact", name)
		}
	}
}

func TestBuiltDescriptorsPassStrictValidation(t *testing.T) {
	gpt72, err := deploy.BuildPhysicalGPTDescriptor(deploy.PlaceholderUEFIDiskGUID, deploy.PlaceholderUEFIPartGUID)
	if err != nil {
		t.Fatalf("BuildPhysicalGPTDescriptor: %v", err)
	}
	gptElem := append(make([]byte, 16), gpt72...)
	if err := deploy.ValidateBCDPartitionDescriptor(gptElem, contract.FirmwareUEFI); err != nil {
		t.Fatalf("ValidateBCDPartitionDescriptor(GPT) failed: %v", err)
	}

	mbr72 := deploy.BuildPhysicalMBRDescriptor(deploy.PlaceholderMBRSignature, deploy.PlaceholderMBROffset)
	mbrElem := append(make([]byte, 16), mbr72...)
	if err := deploy.ValidateBCDPartitionDescriptor(mbrElem, contract.FirmwareLegacy); err != nil {
		t.Fatalf("ValidateBCDPartitionDescriptor(MBR) failed: %v", err)
	}

	buf := bytes.Repeat(gpt72, 3)
	if n := deploy.ReplaceAllFixed(buf, gpt72, mbr72); n != 3 {
		t.Fatalf("replaceFixedBytes replaced %d blocks, want 3", n)
	}
}
