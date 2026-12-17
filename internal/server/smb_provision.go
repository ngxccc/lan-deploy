package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	defaultAutoSMBUsername  = "lan-deploy-smb"
	defaultAutoSMBShareName = "images"
)

var errAutoSMBUnsupportedOS = errors.New("tự động tạo user SMB chỉ hỗ trợ Windows Server (trên Linux hãy dùng lệnh Samba gợi ý)")

// AutoSMBResult describes the provisioned read-only local SMB account and share.
type AutoSMBResult struct {
	ShareURL  string `json:"share_url"`
	Username  string `json:"username"`
	Password  string `json:"-"`
	ShareName string `json:"share_name"`
}

// AutoSMBProvisioner creates or updates a dedicated read-only local Windows account
// and shares the server's images directory over SMB without requiring manual user setup.
type AutoSMBProvisioner struct {
	goos     string
	runCmd   func(ctx context.Context, name string, args ...string) (string, error)
	randPass func() (string, error)
}

// NewAutoSMBProvisioner creates an AutoSMBProvisioner using the host OS and exec.CommandContext.
func NewAutoSMBProvisioner() *AutoSMBProvisioner {
	return &AutoSMBProvisioner{
		goos:     runtime.GOOS,
		runCmd:   runCommandCombined,
		randPass: generateStrongSMBPassword,
	}
}

func runCommandCombined(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// generateStrongSMBPassword produces a 16-char password guaranteed to satisfy
// Windows complexity rules (upper, lower, digit, symbol) without shell/INI metacharacters.
func generateStrongSMBPassword() (string, error) {
	const (
		upper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lower   = "abcdefghijkmnopqrstuvwxyz"
		digits  = "23456789"
		special = "@#_-+="
		all     = upper + lower + digits + special
		length  = 16
	)

	pick := func(charset string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
		if err != nil {
			return 0, err
		}
		return charset[n.Int64()], nil
	}

	buf := make([]byte, length)
	required := []string{upper, lower, digits, special}
	for i, set := range required {
		ch, err := pick(set)
		if err != nil {
			return "", err
		}
		buf[i] = ch
	}
	for i := len(required); i < length; i++ {
		ch, err := pick(all)
		if err != nil {
			return "", err
		}
		buf[i] = ch
	}

	// Fisher-Yates shuffle so required character classes aren't fixed at the prefix.
	for i := length - 1; i > 0; i-- {
		jBig, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		j := int(jBig.Int64())
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf), nil
}

// Provision creates/updates the dedicated read-only SMB user and shares imagesDir.
func (p *AutoSMBProvisioner) Provision(ctx context.Context, serverIP, imagesDir string) (AutoSMBResult, error) {
	if p == nil {
		p = NewAutoSMBProvisioner()
	}
	goos := p.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos != "windows" {
		return AutoSMBResult{}, errAutoSMBUnsupportedOS
	}

	ip := strings.TrimSpace(serverIP)
	if ip == "" {
		return AutoSMBResult{}, errors.New("không xác định được IP máy chủ để tạo SMB Share URL")
	}

	dir := strings.TrimSpace(imagesDir)
	if dir == "" {
		return AutoSMBResult{}, errors.New("chưa cấu hình thư mục images/")
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return AutoSMBResult{}, fmt.Errorf("thư mục images/ không tồn tại: %s", dir)
	}

	passFn := p.randPass
	if passFn == nil {
		passFn = generateStrongSMBPassword
	}
	password, err := passFn()
	if err != nil {
		return AutoSMBResult{}, fmt.Errorf("tạo mật khẩu SMB ngẫu nhiên thất bại: %w", err)
	}

	run := p.runCmd
	if run == nil {
		run = runCommandCombined
	}

	username := defaultAutoSMBUsername
	shareName := defaultAutoSMBShareName

	// 1. Create or reset password for the dedicated read-only local user.
	if _, err := run(ctx, "net", "user", username); err == nil {
		if out, err := run(ctx, "net", "user", username, password, "/Y"); err != nil {
			return AutoSMBResult{}, fmt.Errorf("cập nhật mật khẩu user %s thất bại (hãy chạy bằng quyền Administrator): %s (%w)", username, out, err)
		}
	} else {
		if out, err := run(ctx, "net", "user", username, password, "/add", "/Y", "/comment:LAN Deploy Read-Only SMB"); err != nil {
			return AutoSMBResult{}, fmt.Errorf("tạo user Windows %s thất bại (hãy chạy bằng quyền Administrator): %s (%w)", username, out, err)
		}
	}

	// 2. Grant NTFS Read & Execute permission on imagesDir.
	if out, err := run(ctx, "icacls", dir, "/grant", username+":(OI)(CI)RX"); err != nil {
		return AutoSMBResult{}, fmt.Errorf("cấp quyền đọc NTFS cho %s thất bại: %s (%w)", username, out, err)
	}

	// 3. Recreate SMB share with READ permission for username.
	_, _ = run(ctx, "net", "share", shareName, "/delete", "/y")
	if out, err := run(ctx, "net", "share", fmt.Sprintf("%s=%s", shareName, dir), "/grant:"+username+",READ"); err != nil {
		return AutoSMBResult{}, fmt.Errorf("chia sẻ SMB thư mục %s thất bại: %s (%w)", dir, out, err)
	}

	// 4. Open TCP 445 explicitly in Windows Firewall (works regardless of Windows display language).
	_, _ = run(ctx, "netsh", "advfirewall", "firewall", "delete", "rule", "name=LAN-Deploy SMB-In")
	_, _ = run(ctx, "netsh", "advfirewall", "firewall", "add", "rule", "name=LAN-Deploy SMB-In", "dir=in", "action=allow", "protocol=TCP", "localport=445", "profile=any")
	_, _ = run(ctx, "netsh", "advfirewall", "firewall", "set", "rule", "group=File and Printer Sharing", "new", "enable=Yes")

	return AutoSMBResult{
		ShareURL:  fmt.Sprintf("//%s/%s", ip, shareName),
		Username:  username,
		Password:  password,
		ShareName: shareName,
	}, nil
}
