package winagent

import (
	"strings"
	"testing"
)

func TestBuildDetachedUninstallCmdLine(t *testing.T) {
	got := buildDetachedUninstallCmdLine(`C:\ProgramData\LanDeploy`)
	if strings.Contains(strings.ToLower(got), "timeout") {
		t.Fatalf("uninstall command must not use timeout.exe (fails in Session 0): %s", got)
	}
	for _, want := range []string{
		`cmd.exe /C "`,
		`ping -n 3 127.0.0.1 >nul`,
		`sc.exe stop LanDeployAgent`,
		`sc.exe delete LanDeployAgent`,
		`for /L %i in (1,1,10) do`,
		`rmdir /s /q "C:\ProgramData\LanDeploy"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in command line, got: %s", want, got)
		}
	}

	fallback := buildDetachedUninstallCmdLine("")
	if !strings.Contains(fallback, `rmdir /s /q "C:\ProgramData\LanDeploy"`) {
		t.Fatalf("expected default base dir fallback, got: %s", fallback)
	}
}
