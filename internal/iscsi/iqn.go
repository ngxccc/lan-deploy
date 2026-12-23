package iscsi

import (
	"fmt"
	"strings"
)

const (
	// DefaultPort is the standard IANA TCP port for iSCSI targets (RFC 3720).
	DefaultPort = 3260

	// IQNPrefix is the fixed iSCSI Qualified Name prefix for LAN Deploy WinPE ISO targets.
	IQNPrefix = "iqn.2026-01.lan-deploy:"
)

// TargetIQN builds a deterministic, RFC 3722-compliant lowercase iSCSI target IQN
// for a WinPE ISO relative path (e.g. "anhdv-boot-free-27.1.0.iso").
func TargetIQN(relISO string) string {
	clean := strings.TrimSpace(strings.ToLower(strings.ReplaceAll(relISO, "\\", "/")))
	clean = strings.TrimLeft(clean, "/")
	var b strings.Builder
	b.Grow(len(IQNPrefix) + len(clean))
	b.WriteString(IQNPrefix)

	prevDash := false
	written := 0
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '-' {
			if c == '-' && (written == 0 || prevDash) {
				continue
			}
			b.WriteByte(c)
			written++
			prevDash = c == '-'
			continue
		}
		if written > 0 && !prevDash {
			b.WriteByte('-')
			written++
			prevDash = true
		}
	}
	res := strings.TrimRight(b.String(), "-.")
	if res == strings.TrimRight(IQNPrefix, ":") || len(res) <= len(IQNPrefix) {
		return IQNPrefix + "winpe-iso"
	}
	// RFC 3722 limits IQN total length to 223 bytes.
	if len(res) > 223 {
		res = strings.TrimRight(res[:223], "-.")
	}
	return res
}

// BuildIPXESANURI formats the iPXE sanhook URI for LUN 0 of a WinPE ISO target.
// Format: iscsi:<serverIP>::<port>:0:<iqn>
func BuildIPXESANURI(serverIP string, port int, relISO string) string {
	if port <= 0 {
		port = DefaultPort
	}
	return fmt.Sprintf("iscsi:%s::%d:0:%s", strings.TrimSpace(serverIP), port, TargetIQN(relISO))
}
