package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCmdScriptBuilderEscapingAndCRLF(t *testing.T) {
	s := newCmdScript("LAN Deploy - A & B | C > D < E", false)
	s.RequireAdmin("")
	s.Echo("Step 1 & 2 | status > ok < done")
	s.Echo("Already escaped ^& stays single")
	s.Echo("")
	s.PowerShell("Write-Host 'ok'", true)
	out := s.String()

	// Every newline must be CRLF (zero bare LF).
	if strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") {
		t.Fatalf("cmdScript output contains bare LF")
	}
	for _, want := range []string{
		"@echo off\r\n",
		"chcp 65001 >nul 2>&1\r\n",
		"title LAN Deploy - A ^& B ^| C ^> D ^< E\r\n",
		"echo Step 1 ^& 2 ^| status ^> ok ^< done\r\n",
		"echo Already escaped ^& stays single\r\n",
		"echo.\r\n",
		"net session >nul 2>&1\r\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing expected segment %q in output:\n%s", want, out)
		}
	}
}

func TestServeCmdScriptHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	serveCmdScript(rec, "test.cmd", "@echo off\r\n")
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="test.cmd"` {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if rec.Body.String() != "@echo off\r\n" {
		t.Fatalf("unexpected body %q", rec.Body.String())
	}
}

func TestAllRenderedCmdScriptsPreserveEscapingInvariants(t *testing.T) {
	officeHTTP, err := RenderOffice365InstallCmd("http", "http://192.168.1.10:8080", "", "", "", nil)
	if err != nil {
		t.Fatalf("RenderOffice365InstallCmd(http): %v", err)
	}
	officeSMB, err := RenderOffice365InstallCmd("smb", "http://192.168.1.10:8080", "//192.168.1.10/postinstall", "u", "p", nil)
	if err != nil {
		t.Fatalf("RenderOffice365InstallCmd(smb): %v", err)
	}

	scripts := map[string]string{
		"LANFix":         RenderLANFixCmd("http://192.168.1.10:8080"),
		"Office365HTTP":  officeHTTP,
		"Office365SMB":   officeSMB,
		"OneShot":        RenderOneShotCmd("http://192.168.1.10:8080", "tok"),
		"InstallAgent":   RenderInstallAgentCmd("http://192.168.1.10:8080", "tok"),
		"UninstallAgent": RenderUninstallAgentCmd(),
	}

	for name, body := range scripts {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(strings.ReplaceAll(body, "\r\n", ""), "\n") {
				t.Fatalf("%s contains bare LF", name)
			}
			for idx, raw := range strings.Split(body, "\r\n") {
				trimmed := strings.TrimSpace(raw)
				low := strings.ToLower(trimmed)
				if strings.HasPrefix(low, "title ") || strings.HasPrefix(low, "echo ") {
					for i := 0; i < len(trimmed); i++ {
						if trimmed[i] == '&' && (i == 0 || trimmed[i-1] != '^') {
							t.Errorf("%s line %d has unescaped '&': %s", name, idx+1, raw)
						}
					}
				}
			}
		})
	}
}
