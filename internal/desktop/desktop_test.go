package desktop

import "testing"

func TestShouldOpenBrowser(t *testing.T) {
	t.Setenv("DISPLAY", ":0")
	t.Setenv("WAYLAND_DISPLAY", "")

	cases := []struct {
		name      string
		noBrowser bool
		goos      string
		isCI      bool
		want      bool
	}{
		{name: "windows default opens browser", noBrowser: false, goos: "windows", isCI: false, want: true},
		{name: "windows no-browser skips", noBrowser: true, goos: "windows", isCI: false, want: false},
		{name: "windows CI skips", noBrowser: false, goos: "windows", isCI: true, want: false},
		{name: "darwin default opens browser", noBrowser: false, goos: "darwin", isCI: false, want: true},
		{name: "linux with DISPLAY opens browser", noBrowser: false, goos: "linux", isCI: false, want: true},
		{name: "linux no-browser skips", noBrowser: true, goos: "linux", isCI: false, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldOpenBrowser(tc.noBrowser, tc.goos, tc.isCI); got != tc.want {
				t.Fatalf("ShouldOpenBrowser(%v, %q, %v) = %v, want %v", tc.noBrowser, tc.goos, tc.isCI, got, tc.want)
			}
		})
	}
}

func TestShouldOpenBrowserSkipsHeadlessLinux(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	if ShouldOpenBrowser(false, "linux", false) {
		t.Fatalf("expected headless Linux without DISPLAY/WAYLAND_DISPLAY to skip opening browser")
	}
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if !ShouldOpenBrowser(false, "linux", false) {
		t.Fatalf("expected Wayland Linux session to open browser")
	}
}
