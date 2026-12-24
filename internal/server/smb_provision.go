package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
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

type smbShareOptions struct {
	serverIP         string
	dir              string
	dirLabel         string
	shareName        string
	existingPassword string
	createDir        bool
	ntfsPerm         string
	ntfsPermLabel    string
	shareGrant       string
}

func (p *AutoSMBProvisioner) provisionShare(ctx context.Context, opts smbShareOptions) (AutoSMBResult, error) {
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
	ip := strings.TrimSpace(opts.serverIP)
	if ip == "" {
		return AutoSMBResult{}, errors.New("không xác định được IP máy chủ để tạo SMB Share URL")
	}
	dir := strings.TrimSpace(opts.dir)
	if dir == "" {
		return AutoSMBResult{}, fmt.Errorf("chưa cấu hình thư mục %s", opts.dirLabel)
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if opts.createDir {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return AutoSMBResult{}, fmt.Errorf("không thể tạo thư mục %s %s: %w", opts.dirLabel, dir, err)
		}
	} else {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			return AutoSMBResult{}, fmt.Errorf("thư mục %s không tồn tại: %s", opts.dirLabel, dir)
		}
	}

	password := opts.existingPassword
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

	// Uses native Win32 netapi32.dll (NetUserAdd / NetUserSetInfo) so the password never
	// appears in Windows process command lines (Event 4688 / Sysmon).
	ensureUser := p.ensureUser
	if ensureUser == nil {
		ensureUser = hostops.EnsureLocalSMBUser
	}
	if _, err := ensureUser(username, password, defaultAutoSMBComment); err != nil {
		return AutoSMBResult{}, fmt.Errorf("tạo/cập nhật user Windows %s thất bại (hãy chạy bằng quyền Administrator): %w", username, err)
	}
	if out, err := run(ctx, "icacls", dir, "/grant", username+":"+opts.ntfsPerm); err != nil {
		return AutoSMBResult{}, fmt.Errorf("cấp quyền %s NTFS cho %s thất bại: %s (%w)", opts.ntfsPermLabel, username, out, err)
	}
	_, _ = run(ctx, "net", "share", opts.shareName, "/delete", "/y")
	if out, err := run(ctx, "net", "share", fmt.Sprintf("%s=%s", opts.shareName, dir), "/grant:"+username+","+opts.shareGrant); err != nil {
		return AutoSMBResult{}, fmt.Errorf("chia sẻ SMB thư mục %s thất bại: %s (%w)", dir, out, err)
	}
	// Open TCP 445 explicitly under unified LanDeploy-SMB-In rule (locale-independent).
	if err := hostops.ApplyWindowsFirewallRules(ctx, run, []hostops.FirewallRuleSpec{hostops.SMBFirewallRule()}); err != nil {
		log.Printf("[SMB] WARN: mở Firewall TCP 445 thất bại: %v", err)
	}

	return AutoSMBResult{
		ShareURL:  fmt.Sprintf("//%s/%s", ip, opts.shareName),
		Username:  username,
		Password:  password,
		ShareName: opts.shareName,
	}, nil
}

// Provision creates/updates the dedicated read-only SMB user and shares imagesDir.
func (p *AutoSMBProvisioner) Provision(ctx context.Context, serverIP, imagesDir string) (AutoSMBResult, error) {
	return p.provisionShare(ctx, smbShareOptions{
		serverIP:      serverIP,
		dir:           imagesDir,
		dirLabel:      "images/",
		shareName:     defaultAutoSMBShareName,
		createDir:     false,
		ntfsPerm:      "(OI)(CI)RX",
		ntfsPermLabel: "đọc",
		shareGrant:    "READ",
	})
}

// ProvisionPostInstall shares postInstallDir read-only as "postinstall" using the dedicated
// lan-deploy-smb user. If existingPassword is non-empty, it reuses that password so an existing
// images/ SMB share keeps working; otherwise it generates a fresh 16-char password.
func (p *AutoSMBProvisioner) ProvisionPostInstall(ctx context.Context, serverIP, postInstallDir, existingPassword string) (AutoSMBResult, error) {
	return p.provisionShare(ctx, smbShareOptions{
		serverIP:         serverIP,
		dir:              postInstallDir,
		dirLabel:         "postinstall/",
		shareName:        defaultAutoSMBPostInstallShareName,
		existingPassword: existingPassword,
		createDir:        true,
		ntfsPerm:         "(OI)(CI)RX",
		ntfsPermLabel:    "đọc",
		shareGrant:       "READ",
	})
}

// ProvisionCaptures shares capturesDir with write/change permission as "captures" using the
// dedicated lan-deploy-smb account while keeping the images/ share strictly read-only.
func (p *AutoSMBProvisioner) ProvisionCaptures(ctx context.Context, serverIP, capturesDir, existingPassword string) (AutoSMBResult, error) {
	return p.provisionShare(ctx, smbShareOptions{
		serverIP:         serverIP,
		dir:              capturesDir,
		dirLabel:         "captures/",
		shareName:        defaultAutoSMBCapturesShareName,
		existingPassword: existingPassword,
		createDir:        true,
		ntfsPerm:         "(OI)(CI)M",
		ntfsPermLabel:    "ghi",
		shareGrant:       "CHANGE",
	})
}
