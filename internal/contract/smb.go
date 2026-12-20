package contract

import (
	"errors"
	"fmt"
	"strings"
)

// NormalizeSMBShareURL converts Windows UNC (\\host\share) or smb://host/share URLs
// into canonical mount.cifs-compatible //host/share syntax.
func NormalizeSMBShareURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) >= 4 && strings.EqualFold(s[:4], "smb:") {
		s = s[4:]
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimLeft(s, "/")
	s = strings.TrimRight(s, "/")
	if s == "" {
		return ""
	}
	return "//" + s
}

// ValidateSMBConfig enforces control-character safety on SMB fields and validates
// that a non-empty share URL resolves to a //host/share path.
func ValidateSMBConfig(shareURL, username, password string) error {
	if strings.ContainsAny(shareURL, "\r\n\x00") {
		return errors.New("địa chỉ SMB Share URL chứa ký tự điều khiển không hợp lệ")
	}
	if trimmed := strings.TrimSpace(shareURL); trimmed != "" {
		norm := NormalizeSMBShareURL(trimmed)
		parts := strings.Split(strings.TrimPrefix(norm, "//"), "/")
		if len(parts) < 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return fmt.Errorf("địa chỉ SMB Share URL không hợp lệ (%q): dùng dạng //IP-May-Chu/TenShare (ví dụ //172.168.2.207/images)", shareURL)
		}
	}
	if strings.ContainsAny(username, "\r\n\x00") {
		return errors.New("tài khoản SMB chứa ký tự điều khiển không hợp lệ")
	}
	if strings.ContainsAny(password, "\r\n\x00") {
		return errors.New("mật khẩu SMB chứa ký tự điều khiển không hợp lệ")
	}
	return nil
}

// RouteSMBAutoShareCaptures provisions the writable captures/ SMB share.
const RouteSMBAutoShareCaptures = "/api/smb/auto-share-captures"
