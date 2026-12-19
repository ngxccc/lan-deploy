package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	adminSessionCookieName = "lan_deploy_admin_session"
	adminSessionTTL        = 24 * time.Hour
	adminLoginMaxFailures  = 5
	adminLoginLockout      = 30 * time.Second
)

// GenerateAdminPIN generates a cryptographically random 6-digit numeric Admin PIN.
func GenerateAdminPIN() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "246810"
	}
	return fmt.Sprintf("%06d", n.Int64())
}

// HashAdminPIN hashes a plaintext Admin PIN using a random 16-byte salt and SHA-256.
func HashAdminPIN(pin string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	saltHex := hex.EncodeToString(salt)
	sum := sha256.Sum256([]byte(saltHex + ":" + pin))
	return "sha256$" + saltHex + "$" + hex.EncodeToString(sum[:])
}

// VerifyAdminPINHash verifies a plaintext PIN against a salted hash produced by HashAdminPIN.
func VerifyAdminPINHash(pin, encoded string) bool {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	if len(parts) != 3 || parts[0] != "sha256" || parts[1] == "" || parts[2] == "" {
		return false
	}
	expected, err := hex.DecodeString(parts[2])
	if err != nil || len(expected) != sha256.Size {
		return false
	}
	actual := sha256.Sum256([]byte(parts[1] + ":" + pin))
	return subtle.ConstantTimeCompare(actual[:], expected) == 1
}

type authFailureState struct {
	count       int
	lockedUntil time.Time
}

type adminAuthManager struct {
	mu       sync.Mutex
	sessions map[string]time.Time
	failures map[string]authFailureState
	now      func() time.Time
}

func newAdminAuthManager() *adminAuthManager {
	return &adminAuthManager{
		sessions: make(map[string]time.Time),
		failures: make(map[string]authFailureState),
		now:      time.Now,
	}
}

func (m *adminAuthManager) currentTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func clientIPFromRequest(r *http.Request) string {
	raw := strings.TrimSpace(r.RemoteAddr)
	if raw == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(raw, "[]")
}

var (
	localIPCacheMu  sync.Mutex
	localIPCacheExp time.Time
	localIPCacheSet map[string]struct{}
)

func isLocalInterfaceIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	now := time.Now()
	localIPCacheMu.Lock()
	defer localIPCacheMu.Unlock()
	if localIPCacheSet == nil || now.After(localIPCacheExp) {
		next := make(map[string]struct{})
		if addrs, err := net.InterfaceAddrs(); err == nil {
			for _, addr := range addrs {
				var ifaceIP net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ifaceIP = v.IP
				case *net.IPAddr:
					ifaceIP = v.IP
				}
				if ifaceIP != nil {
					next[ifaceIP.String()] = struct{}{}
				}
			}
		}
		localIPCacheSet = next
		localIPCacheExp = now.Add(5 * time.Second)
	}
	_, ok := localIPCacheSet[ip.String()]
	return ok
}

// isLoopbackRequest returns true when the TCP peer is loopback (127.0.0.1 / ::1)
// or one of this host's own local network interface IPs (local browser/CLI hitting server LAN IP).
func isLoopbackRequest(r *http.Request) bool {
	ip := net.ParseIP(clientIPFromRequest(r))
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || isLocalInterfaceIP(ip)
}

func (m *adminAuthManager) isAuthenticated(r *http.Request) (authenticated bool, isLoopback bool) {
	if isLoopbackRequest(r) {
		return true, true
	}
	c, err := r.Cookie(adminSessionCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return false, false
	}
	now := m.currentTime()
	m.mu.Lock()
	defer m.mu.Unlock()
	exp, ok := m.sessions[c.Value]
	if !ok {
		return false, false
	}
	if now.After(exp) {
		delete(m.sessions, c.Value)
		return false, false
	}
	return true, false
}

func (m *adminAuthManager) checkLockout(ip string) (locked bool, retryAfterSec int) {
	if ip == "" {
		return false, 0
	}
	now := m.currentTime()
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.failures[ip]
	if !ok || st.lockedUntil.IsZero() {
		return false, 0
	}
	if now.Before(st.lockedUntil) {
		rem := int(st.lockedUntil.Sub(now).Seconds()) + 1
		return true, rem
	}
	delete(m.failures, ip)
	return false, 0
}

func (m *adminAuthManager) recordFailure(ip string) {
	if ip == "" {
		return
	}
	now := m.currentTime()
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.failures[ip]
	st.count++
	if st.count >= adminLoginMaxFailures {
		st.lockedUntil = now.Add(adminLoginLockout)
		st.count = 0
	}
	m.failures[ip] = st
}

func (m *adminAuthManager) clearFailures(ip string) {
	if ip == "" {
		return
	}
	m.mu.Lock()
	delete(m.failures, ip)
	m.mu.Unlock()
}

func (m *adminAuthManager) createSession() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	token := hex.EncodeToString(buf)
	now := m.currentTime()
	m.mu.Lock()
	defer m.mu.Unlock()
	// Opportunistically prune expired sessions.
	for k, exp := range m.sessions {
		if now.After(exp) {
			delete(m.sessions, k)
		}
	}
	m.sessions[token] = now.Add(adminSessionTTL)
	return token
}

func (m *adminAuthManager) deleteSession(token string) {
	if strings.TrimSpace(token) == "" {
		return
	}
	m.mu.Lock()
	delete(m.sessions, token)
	m.mu.Unlock()
}

func (m *adminAuthManager) clearAllSessions() {
	m.mu.Lock()
	m.sessions = make(map[string]time.Time)
	m.mu.Unlock()
}
