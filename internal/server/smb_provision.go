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

	"lan-deploy/internal/hostops"
)

const (
	defaultAutoSMBUsername             = "lan-deploy-smb"
	defaultAutoSMBShareName            = "images"
	defaultAutoSMBPostInstallShareName = "postinstall"
	defaultAutoSMBCapturesShareName    = "captures"
	defaultAutoSMBComment              = "LAN Deploy Read-Only SMB"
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
	goos       string
	runCmd     func(ctx context.Context, name string, args ...string) (string, error)
	ensureUser func(username, password, comment string) (bool, error)
	randPass   func() (string, error)
}

// NewAutoSMBProvisioner creates an AutoSMBProvisioner backed by native Win32 NetUserAdd/NetUserSetInfo
// for local user provisioning (zero plaintext password on command lines) and unified hostops firewall rules.
func NewAutoSMBProvisioner() *AutoSMBProvisioner {
	return &AutoSMBProvisioner{
		goos:       runtime.GOOS,
		runCmd:     runCommandCombined,
		ensureUser: hostops.EnsureLocalSMBUser,
		randPass:   generateStrongSMBPassword,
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

	// 1. Create or rotate password for the dedicated read-only local user.
	// Uses native Win32 netapi32.dll (NetUserAdd / NetUserSetInfo) so the password never
	// appears in Windows process command lines (Event 4688 / Sysmon).
	ensureUser := p.ensureUser
	if ensureUser == nil {
		ensureUser = hostops.EnsureLocalSMBUser
	}
	if _, err := ensureUser(username, password, defaultAutoSMBComment); err != nil {
		return AutoSMBResult{}, fmt.Errorf("tạo/cập nhật user Windows %s thất bại (hãy chạy bằng quyền Administrator): %w", username, err)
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

	// 4. Open TCP 445 explicitly under unified LanDeploy-SMB-In rule (locale-independent;
	// avoids English-only `group=File and Printer Sharing`).
	_ = hostops.ApplyWindowsFirewallRules(ctx, run, []hostops.FirewallRuleSpec{hostops.SMBFirewallRule()})

	return AutoSMBResult{
		ShareURL:  fmt.Sprintf("//%s/%s", ip, shareName),
		Username:  username,
		Password:  password,
		ShareName: shareName,
	}, nil
}

// ProvisionPostInstall shares postInstallDir read-only as "postinstall" using the dedicated
// lan-deploy-smb user. If existingPassword is non-empty, it reuses that password so an existing
// images/ SMB share keeps working; otherwise it generates a fresh 16-char password.
func (p *AutoSMBProvisioner) ProvisionPostInstall(ctx context.Context, serverIP, postInstallDir, existingPassword string) (AutoSMBResult, error) {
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
	dir := strings.TrimSpace(postInstallDir)
	if dir == "" {
		return AutoSMBResult{}, errors.New("chưa cấu hình thư mục postinstall/")
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return AutoSMBResult{}, fmt.Errorf("không thể tạo thư mục postinstall/ %s: %w", dir, err)
	}

	password := existingPassword
	if password == "" {
		passFn := p.randPass
		if passFn == nil {
			passFn = generateStrongSMBPassword
		}
		var err error
		password, err = passFn()
		if err != nil {
			return AutoSMBResult{}, fmt.Errorf("tạo mật khẩu SMB ngẫu nhiên thất bại: %w", err)
		}
	}

	run := p.runCmd
	if run == nil {
		run = runCommandCombined
	}
	username := defaultAutoSMBUsername
	shareName := defaultAutoSMBPostInstallShareName

	ensureUser := p.ensureUser
	if ensureUser == nil {
		ensureUser = hostops.EnsureLocalSMBUser
	}
	if _, err := ensureUser(username, password, defaultAutoSMBComment); err != nil {
		return AutoSMBResult{}, fmt.Errorf("tạo/cập nhật user Windows %s thất bại (hãy chạy bằng quyền Administrator): %w", username, err)
	}
	if out, err := run(ctx, "icacls", dir, "/grant", username+":(OI)(CI)RX"); err != nil {
		return AutoSMBResult{}, fmt.Errorf("cấp quyền đọc NTFS cho %s thất bại: %s (%w)", username, out, err)
	}
	_, _ = run(ctx, "net", "share", shareName, "/delete", "/y")
	if out, err := run(ctx, "net", "share", fmt.Sprintf("%s=%s", shareName, dir), "/grant:"+username+",READ"); err != nil {
		return AutoSMBResult{}, fmt.Errorf("chia sẻ SMB thư mục %s thất bại: %s (%w)", dir, out, err)
	}
	_ = hostops.ApplyWindowsFirewallRules(ctx, run, []hostops.FirewallRuleSpec{hostops.SMBFirewallRule()})

	return AutoSMBResult{
		ShareURL:  fmt.Sprintf("//%s/%s", ip, shareName),
		Username:  username,
		Password:  password,
		ShareName: shareName,
	}, nil
}

// ProvisionCaptures shares capturesDir with write/change permission as "captures" using the
// dedicated lan-deploy-smb account while keeping the images/ share strictly read-only.
func (p *AutoSMBProvisioner) ProvisionCaptures(ctx context.Context, serverIP, capturesDir, existingPassword string) (AutoSMBResult, error) {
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
	dir := strings.TrimSpace(capturesDir)
	if dir == "" {
		return AutoSMBResult{}, errors.New("chưa cấu hình thư mục captures/")
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return AutoSMBResult{}, fmt.Errorf("không thể tạo thư mục captures/ %s: %w", dir, err)
	}

	password := existingPassword
	if password == "" {
		passFn := p.randPass
		if passFn == nil {
			passFn = generateStrongSMBPassword
		}
		var err error
		password, err = passFn()
		if err != nil {
			return AutoSMBResult{}, fmt.Errorf("tạo mật khẩu SMB ngẫu nhiên thất bại: %w", err)
		}
	}

	run := p.runCmd
	if run == nil {
		run = runCommandCombined
	}
	username := defaultAutoSMBUsername
	shareName := defaultAutoSMBCapturesShareName

	ensureUser := p.ensureUser
	if ensureUser == nil {
		ensureUser = hostops.EnsureLocalSMBUser
	}
	if _, err := ensureUser(username, password, defaultAutoSMBComment); err != nil {
		return AutoSMBResult{}, fmt.Errorf("tạo/cập nhật user Windows %s thất bại (hãy chạy bằng quyền Administrator): %w", username, err)
	}
	if out, err := run(ctx, "icacls", dir, "/grant", username+":(OI)(CI)M"); err != nil {
		return AutoSMBResult{}, fmt.Errorf("cấp quyền ghi NTFS cho %s thất bại: %s (%w)", username, out, err)
	}
	_, _ = run(ctx, "net", "share", shareName, "/delete", "/y")
	if out, err := run(ctx, "net", "share", fmt.Sprintf("%s=%s", shareName, dir), "/grant:"+username+",CHANGE"); err != nil {
		return AutoSMBResult{}, fmt.Errorf("chia sẻ SMB thư mục %s thất bại: %s (%w)", dir, out, err)
	}
	_ = hostops.ApplyWindowsFirewallRules(ctx, run, []hostops.FirewallRuleSpec{hostops.SMBFirewallRule()})

	return AutoSMBResult{
		ShareURL:  fmt.Sprintf("//%s/%s", ip, shareName),
		Username:  username,
		Password:  password,
		ShareName: shareName,
	}, nil
}
