package desktop

import (
	"bytes"
	"image/png"
	"strings"
	"testing"
)

func TestResolveUIPlan(t *testing.T) {
	// Windows double-click in auto mode opens App Window + Tray and hides dedicated console.
	plan, err := ResolveUIPlan("auto", "windows", true, false)
	if err != nil {
		t.Fatalf("auto windows double-click: %v", err)
	}
	if !plan.OpenAppWindow || !plan.StartTray || !plan.HideConsole || plan.OpenBrowser {
		t.Fatalf("unexpected auto double-click plan: %+v", plan)
	}

	// Windows from existing PowerShell/CMD terminal in auto mode stays non-intrusive CLI.
	plan, err = ResolveUIPlan("auto", "windows", false, false)
	if err != nil {
		t.Fatalf("auto windows terminal: %v", err)
	}
	if plan.OpenAppWindow || plan.StartTray || plan.HideConsole || plan.OpenBrowser {
		t.Fatalf("unexpected auto terminal plan: %+v", plan)
	}

	// Explicit -ui app from Windows terminal opens App Window + Tray without hiding the user's shell.
	plan, err = ResolveUIPlan("app", "windows", false, false)
	if err != nil {
		t.Fatalf("app windows terminal: %v", err)
	}
	if !plan.OpenAppWindow || !plan.StartTray || plan.HideConsole {
		t.Fatalf("unexpected explicit app terminal plan: %+v", plan)
	}

	// Explicit -ui app on Linux opens app window without Windows tray.
	plan, err = ResolveUIPlan("app", "linux", false, false)
	if err != nil {
		t.Fatalf("app linux: %v", err)
	}
	if !plan.OpenAppWindow || plan.StartTray || plan.HideConsole {
		t.Fatalf("unexpected linux app plan: %+v", plan)
	}

	// -ui browser opens standard browser only.
	plan, err = ResolveUIPlan("browser", "windows", true, false)
	if err != nil {
		t.Fatalf("browser mode: %v", err)
	}
	if !plan.OpenBrowser || plan.OpenAppWindow || plan.StartTray || plan.HideConsole {
		t.Fatalf("unexpected browser plan: %+v", plan)
	}

	// CI always suppresses GUI launch and tray even when double-click/app is requested.
	plan, err = ResolveUIPlan("app", "windows", true, true)
	if err != nil {
		t.Fatalf("app in CI: %v", err)
	}
	if plan.OpenAppWindow || plan.OpenBrowser || plan.StartTray || plan.HideConsole {
		t.Fatalf("CI must suppress desktop GUI actions, got %+v", plan)
	}

	// -ui none disables everything.
	plan, err = ResolveUIPlan("none", "windows", true, false)
	if err != nil {
		t.Fatalf("none mode: %v", err)
	}
	if plan.OpenAppWindow || plan.OpenBrowser || plan.StartTray || plan.HideConsole {
		t.Fatalf("unexpected none plan: %+v", plan)
	}

	// Invalid mode returns clear error.
	if _, err := ResolveUIPlan("electron", "windows", false, false); err == nil {
		t.Fatal("expected error for invalid -ui mode")
	}
}

func TestResolveAppBrowserPriority(t *testing.T) {
	candidates := []BrowserCandidate{
		{Name: "Microsoft Edge", Path: `C:\Edge\msedge.exe`},
		{Name: "Google Chrome", Path: `C:\Chrome\chrome.exe`},
		{Name: "Brave", Path: `C:\Brave\brave.exe`},
	}

	existing := map[string]bool{`C:\Chrome\chrome.exe`: true}
	spec, ok := ResolveAppBrowser("http://127.0.0.1:8080", candidates, func(p string) bool {
		return existing[p]
	})
	if !ok {
		t.Fatal("expected Chrome candidate to match")
	}
	if spec.Name != "Google Chrome" || spec.Path != `C:\Chrome\chrome.exe` {
		t.Fatalf("unexpected browser spec: %+v", spec)
	}
	if len(spec.Args) == 0 || spec.Args[0] != "--app=http://127.0.0.1:8080" {
		t.Fatalf("expected --app arg first, got %v", spec.Args)
	}

	if _, ok := ResolveAppBrowser("http://127.0.0.1:8080", candidates, func(string) bool { return false }); ok {
		t.Fatal("expected no match when no browser exists")
	}
}

func TestBuildTrayIconPNGAndTooltip(t *testing.T) {
	for _, pxeActive := range []bool{true, false} {
		raw, err := BuildTrayIconPNG(pxeActive)
		if err != nil {
			t.Fatalf("BuildTrayIconPNG(%v): %v", pxeActive, err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("png.Decode(%v): %v", pxeActive, err)
		}
		b := img.Bounds()
		if b.Dx() != 32 || b.Dy() != 32 {
			t.Fatalf("expected 32x32 icon, got %dx%d", b.Dx(), b.Dy())
		}
	}

	tip := FormatTrayTooltip("172.168.2.207:8080", "ProxyDHCP", true)
	if !strings.Contains(tip, "172.168.2.207:8080") || !strings.Contains(tip, "ProxyDHCP") || !strings.Contains(tip, "PXE bật") {
		t.Fatalf("unexpected tooltip: %q", tip)
	}
	longTip := FormatTrayTooltip("172.168.2.207:8080", strings.Repeat("LongMode", 30), false)
	if len([]rune(longTip)) > 120 {
		t.Fatalf("tooltip exceeded safe szTip limit: len=%d", len([]rune(longTip)))
	}
}
