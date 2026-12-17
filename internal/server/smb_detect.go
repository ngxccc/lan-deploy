package server

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"lan-deploy/internal/protocol"
)

// LocalSMBShare represents a locally exported SMB share name and filesystem path.
type LocalSMBShare struct {
	Name string `json:"Name"`
	Path string `json:"Path"`
}

// SMBDetector inspects local Windows/Samba SMB shares with a short TTL cache so
// Snapshot() and SSE broadcasts never shell out on every request.
type SMBDetector struct {
	mu              sync.Mutex
	ttl             time.Duration
	nowFn           func() time.Time
	listSharesFn    func() []LocalSMBShare
	listSharesErrFn func() ([]LocalSMBShare, error)
	goos            string

	lastCheck time.Time
	hasCache  bool
	cached    []LocalSMBShare
}

// NewSMBDetector creates an SMBDetector with a 15-second share discovery cache.
func NewSMBDetector() *SMBDetector {
	return &SMBDetector{
		ttl:             15 * time.Second,
		nowFn:           time.Now,
		listSharesFn:    listLocalSMBShares,
		listSharesErrFn: listLocalSMBSharesWithErr,
		goos:            runtime.GOOS,
	}
}

// Detect returns auto-detected SMB share metadata covering imagesDir plus a suggested URL
// and copyable share setup command for the host OS.
func (d *SMBDetector) Detect(serverIP, imagesDir string) protocol.SMBDetectionInfo {
	absDir := strings.TrimSpace(imagesDir)
	if absDir != "" {
		if resolved, err := filepath.Abs(absDir); err == nil {
			absDir = resolved
		}
	}

	ip := strings.TrimSpace(serverIP)
	suggested := ""
	if ip != "" {
		suggested = fmt.Sprintf("//%s/images", ip)
	}

	goos := runtime.GOOS
	if d != nil && d.goos != "" {
		goos = d.goos
	}

	info := protocol.SMBDetectionInfo{
		SuggestedURL: suggested,
		ImagesDir:    absDir,
		SetupCommand: BuildSMBSetupCommand(goos, absDir),
	}

	if d == nil || absDir == "" || ip == "" {
		return info
	}

	shares := d.getShares()
	detectedURL, shareName := MatchImagesDirToShares(absDir, ip, shares)
	if detectedURL == "" {
		// Retry with symlink-resolved paths when local directories exist on disk.
		if evalDir, err := filepath.EvalSymlinks(absDir); err == nil && evalDir != "" {
			resolvedShares := resolveShareSymlinks(shares)
			detectedURL, shareName = MatchImagesDirToShares(evalDir, ip, resolvedShares)
		}
	}
	info.DetectedURL = detectedURL
	info.ShareName = shareName
	return info
}

func resolveShareSymlinks(shares []LocalSMBShare) []LocalSMBShare {
	out := make([]LocalSMBShare, 0, len(shares))
	for _, sh := range shares {
		resolved := sh.Path
		if p, err := filepath.EvalSymlinks(sh.Path); err == nil && p != "" {
			resolved = p
		}
		out = append(out, LocalSMBShare{Name: sh.Name, Path: resolved})
	}
	return out
}

// Invalidate clears the cached share list so the next Detect call queries the OS immediately.
func (d *SMBDetector) Invalidate() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.hasCache = false
	d.cached = nil
	d.mu.Unlock()
}

func (d *SMBDetector) getShares() []LocalSMBShare {
	d.mu.Lock()
	nowFn := d.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	ttl := d.ttl
	if ttl <= 0 {
		ttl = 15 * time.Second
	}
	now := nowFn()
	if d.hasCache && now.Sub(d.lastCheck) < ttl {
		out := append([]LocalSMBShare(nil), d.cached...)
		d.mu.Unlock()
		return out
	}
	listErrFn := d.listSharesErrFn
	listFn := d.listSharesFn
	prevCached := append([]LocalSMBShare(nil), d.cached...)
	hadCache := d.hasCache
	d.mu.Unlock()

	if listErrFn != nil {
		shares, err := listErrFn()
		if err != nil {
			// Do not poison the TTL cache on transient discovery failures (e.g. cold-start timeout).
			if hadCache {
				return prevCached
			}
			return nil
		}
		d.mu.Lock()
		d.cached = append([]LocalSMBShare(nil), shares...)
		d.lastCheck = now
		d.hasCache = true
		d.mu.Unlock()
		return shares
	}

	var shares []LocalSMBShare
	if listFn != nil {
		shares = listFn()
	}

	d.mu.Lock()
	d.cached = append([]LocalSMBShare(nil), shares...)
	d.lastCheck = now
	d.hasCache = true
	d.mu.Unlock()
	return shares
}

// BuildSMBSetupCommand returns a ready-to-copy command for sharing imagesDir over SMB on the host OS.
func BuildSMBSetupCommand(goos, imagesDir string) string {
	dir := strings.TrimSpace(imagesDir)
	if dir == "" {
		if goos == "windows" {
			dir = `C:\lan-deploy\images`
		} else {
			dir = "/srv/lan-deploy/images"
		}
	}
	if goos == "windows" {
		escaped := strings.ReplaceAll(dir, `"`, "`\"")
		return fmt.Sprintf(`New-SmbShare -Name "images" -Path "%s" -ReadAccess "Everyone"`, escaped)
	}
	escaped := strings.ReplaceAll(dir, `"`, `\"`)
	return fmt.Sprintf(`net usershare add images "%s" "LAN Deploy Images" everyone:R guest_ok=y`, escaped)
}

func normalizePathForSMBMatch(raw string) (normalized string, caseInsensitive bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.Contains(s, "\\") || (len(s) >= 2 && s[1] == ':') {
		caseInsensitive = true
	}
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	return s, caseInsensitive
}

// MatchImagesDirToShares finds the most specific non-administrative SMB share covering imagesDir.
// Supports both exact directory matches (//ip/share) and parent share matches (//ip/share/sub/dir).
func MatchImagesDirToShares(imagesDir, serverIP string, shares []LocalSMBShare) (detectedURL, shareName string) {
	ip := strings.TrimSpace(serverIP)
	targetNorm, targetCI := normalizePathForSMBMatch(imagesDir)
	if ip == "" || targetNorm == "" {
		return "", ""
	}

	bestMatchLen := -1
	for _, sh := range shares {
		name := strings.TrimSpace(sh.Name)
		if name == "" || strings.HasSuffix(name, "$") {
			continue
		}
		shareNorm, shareCI := normalizePathForSMBMatch(sh.Path)
		if shareNorm == "" {
			continue
		}
		ci := targetCI || shareCI || runtime.GOOS == "windows"

		cmpTarget := targetNorm
		cmpShare := shareNorm
		if ci {
			cmpTarget = strings.ToLower(cmpTarget)
			cmpShare = strings.ToLower(cmpShare)
		}

		if cmpTarget == cmpShare {
			if len(cmpShare) > bestMatchLen {
				bestMatchLen = len(cmpShare)
				detectedURL = fmt.Sprintf("//%s/%s", ip, name)
				shareName = name
			}
			continue
		}

		prefix := cmpShare
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if strings.HasPrefix(cmpTarget, prefix) {
			if len(cmpShare) > bestMatchLen {
				rel := strings.TrimLeft(targetNorm[len(shareNorm):], "/")
				bestMatchLen = len(cmpShare)
				if rel == "" {
					detectedURL = fmt.Sprintf("//%s/%s", ip, name)
				} else {
					detectedURL = fmt.Sprintf("//%s/%s/%s", ip, name, rel)
				}
				shareName = name
			}
		}
	}
	return detectedURL, shareName
}

// DecodeUTF16MultiSZ decodes a Windows REG_MULTI_SZ UTF-16LE byte buffer into non-empty strings.
func DecodeUTF16MultiSZ(raw []byte) []string {
	if len(raw) < 2 {
		return nil
	}
	u16 := make([]uint16, len(raw)/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(raw[i*2 : i*2+2])
	}
	var out []string
	start := 0
	for i, ch := range u16 {
		if ch == 0 {
			if i == start {
				break // double-NUL terminates REG_MULTI_SZ
			}
			out = append(out, string(utf16.Decode(u16[start:i])))
			start = i + 1
		}
	}
	if start < len(u16) {
		if tail := string(utf16.Decode(u16[start:])); tail != "" {
			out = append(out, tail)
		}
	}
	return out
}

// ParseWindowsLanmanShareMultiSZ extracts a disk share from a single REG_MULTI_SZ value
// stored under HKLM\SYSTEM\CurrentControlSet\Services\LanmanServer\Shares.
func ParseWindowsLanmanShareMultiSZ(valueName string, entries []string) (LocalSMBShare, bool) {
	name := strings.TrimSpace(valueName)
	var sharePath string
	var shareType uint64
	hasType := false

	for _, entry := range entries {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(entry[:eq]))
		val := strings.TrimSpace(entry[eq+1:])
		switch key {
		case "path":
			sharePath = val
		case "sharename":
			if val != "" {
				name = val
			}
		case "type":
			if parsed, err := strconv.ParseUint(val, 10, 64); err == nil {
				shareType = parsed
				hasType = true
			}
		}
	}

	if name == "" || sharePath == "" || strings.HasSuffix(name, "$") {
		return LocalSMBShare{}, false
	}
	// Type 0 = STYPE_DISKTREE; exclude printers (1), devices (2), IPC (3), and special/admin shares (0x80000000).
	if hasType && shareType != 0 {
		return LocalSMBShare{}, false
	}
	return LocalSMBShare{Name: name, Path: sharePath}, true
}

// ParseWindowsSMBSharesJSON parses JSON output from `Get-SmbShare | Select-Object Name,Path | ConvertTo-Json`,
// handling both JSON arrays and single JSON objects (PowerShell omits array brackets for 1 element).
func ParseWindowsSMBSharesJSON(raw []byte) []LocalSMBShare {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '[' {
		var list []LocalSMBShare
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil
		}
		return filterValidShares(list)
	}
	if trimmed[0] == '{' {
		var single LocalSMBShare
		if err := json.Unmarshal(trimmed, &single); err != nil {
			return nil
		}
		return filterValidShares([]LocalSMBShare{single})
	}
	return nil
}

// ParseSambaConfShares extracts [share] sections and their path= directives from smb.conf.
func ParseSambaConfShares(content string) []LocalSMBShare {
	var shares []LocalSMBShare
	var currentName string
	var currentPath string

	flush := func() {
		name := strings.TrimSpace(currentName)
		lower := strings.ToLower(name)
		if name != "" && currentPath != "" && lower != "global" && lower != "homes" && lower != "printers" && !strings.HasSuffix(name, "$") {
			shares = append(shares, LocalSMBShare{Name: name, Path: strings.TrimSpace(currentPath)})
		}
		currentName = ""
		currentPath = ""
	}

	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flush()
			currentName = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if currentName == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:eq]))
		val := strings.TrimSpace(line[eq+1:])
		if key == "path" {
			currentPath = strings.Trim(val, `"'`)
		}
	}
	flush()
	return filterValidShares(shares)
}

// ParseNetUsershareInfo parses `net usershare info --long` output on Linux desktops.
func ParseNetUsershareInfo(content string) []LocalSMBShare {
	var shares []LocalSMBShare
	var currentName string
	var currentPath string

	flush := func() {
		if strings.TrimSpace(currentName) != "" && strings.TrimSpace(currentPath) != "" {
			shares = append(shares, LocalSMBShare{
				Name: strings.TrimSpace(currentName),
				Path: strings.TrimSpace(currentPath),
			})
		}
		currentName = ""
		currentPath = ""
	}

	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flush()
			currentName = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		if currentName != "" && strings.HasPrefix(strings.ToLower(line), "path=") {
			currentPath = strings.TrimSpace(line[len("path="):])
		}
	}
	flush()
	return filterValidShares(shares)
}

func filterValidShares(in []LocalSMBShare) []LocalSMBShare {
	out := make([]LocalSMBShare, 0, len(in))
	for _, s := range in {
		name := strings.TrimSpace(s.Name)
		path := strings.TrimSpace(s.Path)
		if name == "" || path == "" || strings.HasSuffix(name, "$") {
			continue
		}
		out = append(out, LocalSMBShare{Name: name, Path: path})
	}
	return out
}

func dedupeLocalSMBShares(in []LocalSMBShare) []LocalSMBShare {
	valid := filterValidShares(in)
	seen := make(map[string]struct{}, len(valid))
	out := make([]LocalSMBShare, 0, len(valid))
	for _, s := range valid {
		normPath, ci := normalizePathForSMBMatch(s.Path)
		if ci || runtime.GOOS == "windows" {
			normPath = strings.ToLower(normPath)
		}
		key := strings.ToLower(s.Name) + "\x00" + normPath
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	return out
}
