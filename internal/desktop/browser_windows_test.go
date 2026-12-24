//go:build windows

package desktop

import "testing"

func TestResolveRundll32Path(t *testing.T) {
	if got := resolveRundll32Path(""); got != "" {
		t.Fatalf("resolveRundll32Path(\"\") = %q, want empty", got)
	}
	got := resolveRundll32Path(`C:\Windows`)
	want := `C:\Windows\System32\rundll32.exe`
	if got != want {
		t.Fatalf("resolveRundll32Path = %q, want %q", got, want)
	}
}

func TestBuildRundll32CommandLine(t *testing.T) {
	cases := []struct {
		name    string
		appPath string
		url     string
		want    string
	}{
		{
			name:    "default executable when SystemRoot unset",
			appPath: "",
			url:     "http://127.0.0.1:8080",
			want:    "rundll32.exe url.dll,FileProtocolHandler http://127.0.0.1:8080",
		},
		{
			name:    "full SystemRoot path without spaces",
			appPath: `C:\Windows\System32\rundll32.exe`,
			url:     "http://127.0.0.1:8080",
			want:    `C:\Windows\System32\rundll32.exe url.dll,FileProtocolHandler http://127.0.0.1:8080`,
		},
		{
			name:    "path with spaces is quoted",
			appPath: `C:\Win Dir\System32\rundll32.exe`,
			url:     "http://127.0.0.1:8080",
			want:    `"C:\Win Dir\System32\rundll32.exe" url.dll,FileProtocolHandler http://127.0.0.1:8080`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildRundll32CommandLine(tc.appPath, tc.url); got != tc.want {
				t.Fatalf("buildRundll32CommandLine(%q, %q) = %q, want %q", tc.appPath, tc.url, got, tc.want)
			}
		})
	}
}
