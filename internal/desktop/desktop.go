package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
)

// UIMode controls how the Control Server launches its desktop interface.
type UIMode string

const (
	UIModeAuto    UIMode = "auto"
	UIModeApp     UIMode = "app"
	UIModeBrowser UIMode = "browser"
	UIModeNone    UIMode = "none"
)

// ErrTrayUnavailable is returned when the host OS or session has no system tray shell
// (e.g. non-Windows platforms or headless Windows service sessions without explorer.exe).
var ErrTrayUnavailable = errors.New("system tray unavailable in current session")

// UIPlan describes the concrete desktop actions to perform after the HTTP server starts.
type UIPlan struct {
	Mode          UIMode
	OpenAppWindow bool
	OpenBrowser   bool
	StartTray     bool
	HideConsole   bool
}

// BrowserCandidate represents an installed Chromium-family browser path to try for --app mode.
type BrowserCandidate struct {
	Name string
	Path string
}

// BrowserSpec describes the resolved command and arguments to launch the UI in app mode.
type BrowserSpec struct {
	Name string
	Path string
	Args []string
}

// TrayConfig configures the Windows system tray icon and its interactive actions.
type TrayConfig struct {
	LocalURL    string
	LANURL      string
	ServerAddr  string
	ModeLabel   string
	PXEActive   bool
	HideConsole bool
	OnOpenApp   func()
	OnOpenWeb   func()
	OnQuit      func()
	Logf        func(format string, args ...any)
}

// IsCIEnv reports whether common CI environment variables are active.
func IsCIEnv() bool {
	for _, key := range []string{"CI", "GITHUB_ACTIONS", "TF_BUILD"} {
		v := strings.TrimSpace(os.Getenv(key))
		if v != "" && !strings.EqualFold(v, "false") && v != "0" {
			return true
		}
	}
	return false
}

// ResolveUIPlan determines whether to launch an App Window, standard browser, and/or System Tray.
func ResolveUIPlan(modeFlag, goos string, launchedByDoubleClick, isCI bool) (UIPlan, error) {
	raw := strings.ToLower(strings.TrimSpace(modeFlag))
	if raw == "" {
		raw = string(UIModeAuto)
	}

	mode := UIMode(raw)
	switch mode {
	case UIModeNone:
		return UIPlan{Mode: UIModeNone}, nil
	case UIModeBrowser:
		if isCI {
			return UIPlan{Mode: UIModeBrowser}, nil
		}
		return UIPlan{
			Mode:        UIModeBrowser,
			OpenBrowser: true,
		}, nil
	case UIModeApp:
		if isCI {
			return UIPlan{Mode: UIModeApp}, nil
		}
		isWin := strings.EqualFold(goos, "windows")
		return UIPlan{
			Mode:          UIModeApp,
			OpenAppWindow: true,
			StartTray:     isWin,
			HideConsole:   isWin && launchedByDoubleClick,
		}, nil
	case UIModeAuto:
		if isCI {
			return UIPlan{Mode: UIModeAuto}, nil
		}
		if strings.EqualFold(goos, "windows") && launchedByDoubleClick {
			return UIPlan{
				Mode:          UIModeAuto,
				OpenAppWindow: true,
				StartTray:     true,
				HideConsole:   true,
			}, nil
		}
		return UIPlan{Mode: UIModeAuto}, nil
	default:
		return UIPlan{}, fmt.Errorf("chế độ -ui không hợp lệ (%q): chỉ hỗ trợ 'auto', 'app', 'browser' hoặc 'none'", modeFlag)
	}
}

// ResolveAppBrowser picks the first existing Chromium browser candidate and returns its --app launch spec.
func ResolveAppBrowser(url string, candidates []BrowserCandidate, exists func(string) bool) (BrowserSpec, bool) {
	targetURL := strings.TrimSpace(url)
	if targetURL == "" || exists == nil {
		return BrowserSpec{}, false
	}
	for _, c := range candidates {
		p := strings.TrimSpace(c.Path)
		if p == "" {
			continue
		}
		if exists(p) {
			return BrowserSpec{
				Name: c.Name,
				Path: p,
				Args: []string{
					"--app=" + targetURL,
					"--window-size=1280,820",
					"--new-window",
				},
			}, true
		}
	}
	return BrowserSpec{}, false
}

// FormatTrayTooltip formats a concise Windows tray hover tooltip guaranteed to fit within
// NOTIFYICONDATAW.szTip (127 UTF-16 code units + NUL).
func FormatTrayTooltip(serverAddr, modeLabel string, pxeActive bool) string {
	pxeText := "PXE bật"
	if !pxeActive {
		pxeText = "PXE tắt"
	}
	addr := strings.TrimSpace(serverAddr)
	if addr == "" {
		addr = "localhost"
	}
	mode := strings.TrimSpace(modeLabel)
	tip := fmt.Sprintf("LAN Deploy — %s (%s)", addr, pxeText)
	if mode != "" {
		tip = fmt.Sprintf("LAN Deploy — %s (%s • %s)", addr, mode, pxeText)
	}
	runes := []rune(tip)
	if len(runes) > 120 {
		return string(runes[:117]) + "..."
	}
	return tip
}

// BuildTrayIconPNG renders a crisp 32x32 PNG icon matching the LAN Deploy dark studio mark,
// with an emerald status dot when PXE is active or amber when PXE is disabled.
func BuildTrayIconPNG(pxeActive bool) ([]byte, error) {
	const size = 32
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	bg := color.NRGBA{R: 12, G: 12, B: 14, A: 255}
	border := color.NRGBA{R: 52, G: 52, B: 60, A: 255}
	fg := color.NRGBA{R: 250, G: 250, B: 250, A: 255}
	dot := color.NRGBA{R: 16, G: 185, B: 129, A: 255} // emerald
	if !pxeActive {
		dot = color.NRGBA{R: 245, G: 158, B: 11, A: 255} // amber
	}

	// Rounded square background (radius 6px)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if insideRoundedRect(x, y, size, size, 6) {
				if !insideRoundedRect(x-1, y-1, size-2, size-2, 5) {
					img.SetNRGBA(x, y, border)
				} else {
					img.SetNRGBA(x, y, bg)
				}
			}
		}
	}

	// Crisp white monitor outline (x: 6..25, y: 7..19)
	drawRectBorder(img, 6, 7, 25, 19, 2, fg)
	// Stand neck & base
	fillRect(img, 14, 20, 17, 23, fg)
	fillRect(img, 10, 23, 21, 25, fg)

	// Status dot in bottom-right corner of monitor badge (cx=24, cy=24, r=4)
	for y := 19; y <= 29; y++ {
		for x := 19; x <= 29; x++ {
			dx := x - 24
			dy := y - 24
			distSq := dx*dx + dy*dy
			if distSq <= 16 {
				img.SetNRGBA(x, y, dot)
			} else if distSq <= 25 {
				img.SetNRGBA(x, y, bg)
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func insideRoundedRect(x, y, w, h, r int) bool {
	if x < 0 || y < 0 || x >= w || y >= h {
		return false
	}
	if x >= r && x < w-r {
		return true
	}
	if y >= r && y < h-r {
		return true
	}
	var cx, cy int
	if x < r {
		cx = r
	} else {
		cx = w - r - 1
	}
	if y < r {
		cy = r
	} else {
		cy = h - r - 1
	}
	dx := x - cx
	dy := y - cy
	return dx*dx+dy*dy <= r*r
}

func fillRect(img *image.NRGBA, x0, y0, x1, y1 int, c color.NRGBA) {
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
}

func drawRectBorder(img *image.NRGBA, x0, y0, x1, y1, thickness int, c color.NRGBA) {
	fillRect(img, x0, y0, x1, y0+thickness-1, c)
	fillRect(img, x0, y1-thickness+1, x1, y1, c)
	fillRect(img, x0, y0, x0+thickness-1, y1, c)
	fillRect(img, x1-thickness+1, y0, x1, y1, c)
}
