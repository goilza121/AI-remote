package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/goilza121/AI-remote/internal/protocol"
)

const (
	MaxFailedPINAttempts       = 5
	MaxGlobalFailedPINAttempts = 10
	LockoutDuration            = 5 * time.Minute
	pbkdfIterations            = 120000
)

// AuditRecord logs every incoming and outgoing remote session event.
type AuditRecord struct {
	Timestamp  int64  `json:"ts"`
	Direction  string `json:"direction"` // "incoming" or "outgoing"
	PeerID     string `json:"peer_id"`
	PeerName   string `json:"peer_name"`
	RemoteAddr string `json:"remote_addr"`
	Status     string `json:"status"` // "connected", "rejected", "blocked", "disconnected"
	Detail     string `json:"detail,omitempty"`
}

// Config holds persistent device identity, security settings, and WAN relay settings.
type Config struct {
	DeviceID          string              `json:"device_id"`
	Alias             string              `json:"alias"`
	SessionPIN        string              `json:"session_pin"`
	PermanentPassHash string              `json:"permanent_pass_hash,omitempty"`
	RequireApproval   bool                `json:"require_approval"`
	AutoRotatePIN     bool                `json:"auto_rotate_pin"`
	RelayURL          string              `json:"relay_url"`
	Permissions       protocol.PermConfig `json:"permissions"`
}

type failTracker struct {
	failures    int
	lockedUntil time.Time
}

// Manager manages device identity, PIN rotation, iterated password hashing, brute-force protection, and audit logs.
type Manager struct {
	mu                sync.RWMutex
	cfgPath           string
	cfg               Config
	auditLogs         []AuditRecord
	rateTrack         map[string]*failTracker
	globalFails       int
	globalLockedUntil time.Time
	localUITok        string
}

// LoadOrCreate loads identity config from disk or initializes a fresh 9-digit Device ID and 6-digit PIN.
func LoadOrCreate(configDir string, defaultRelayURL string) (*Manager, error) {
	if configDir == "" {
		base, err := os.UserConfigDir()
		if err != nil || base == "" {
			base = os.TempDir()
		}
		configDir = filepath.Join(base, "ai-remote")
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return nil, fmt.Errorf("create config dir: %w", err)
	}

	tokBytes := make([]byte, 24)
	_, _ = rand.Read(tokBytes)

	cfgPath := filepath.Join(configDir, "config.json")
	existed := rawExists(cfgPath)

	m := &Manager{
		cfgPath:    cfgPath,
		auditLogs:  make([]AuditRecord, 0, 64),
		rateTrack:  make(map[string]*failTracker),
		localUITok: hex.EncodeToString(tokBytes),
	}

	if raw, err := os.ReadFile(cfgPath); err == nil {
		_ = json.Unmarshal(raw, &m.cfg)
	}

	changed := false
	if len(CleanID(m.cfg.DeviceID)) != 9 {
		m.cfg.DeviceID = GenerateDigits(9)
		changed = true
	}
	if len(m.cfg.SessionPIN) < 6 {
		m.cfg.SessionPIN = GenerateDigits(6)
		changed = true
	}
	if m.cfg.Alias == "" {
		host, err := os.Hostname()
		if err != nil || host == "" {
			host = "AI-Remote-" + runtime.GOOS
		}
		m.cfg.Alias = host
		changed = true
	}
	if m.cfg.RelayURL == "" && defaultRelayURL != "" {
		m.cfg.RelayURL = defaultRelayURL
		changed = true
	}
	if !existed {
		m.cfg.AutoRotatePIN = true
		m.cfg.Permissions = protocol.PermConfig{
			AllowControl:   true,
			AllowFiles:     true,
			AllowTerminal:  false, // Disabled by default for least-privilege security; user can opt-in via Settings
			AllowClipboard: true,
		}
		changed = true
	}

	if changed {
		_ = m.saveLocked()
	}
	return m, nil
}

func rawExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// LocalUIToken returns the per-process secret CSRF token injected into the local UI session.
func (m *Manager) LocalUIToken() string {
	return m.localUITok
}

// GetConfig returns a snapshot of the current device configuration.
func (m *Manager) GetConfig() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// RotatePIN generates a fresh 6-digit One-Time PIN and persists it.
func (m *Manager) RotatePIN() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.SessionPIN = GenerateDigits(6)
	_ = m.saveLocked()
	return m.cfg.SessionPIN
}

// SetPermanentPassword sets or clears an unattended permanent password (stored stretched with 120,000 HMAC-SHA256 rounds).
func (m *Manager) SetPermanentPassword(password string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	password = strings.TrimSpace(password)
	if password == "" {
		m.cfg.PermanentPassHash = ""
	} else {
		m.cfg.PermanentPassHash = m.hashPasswordLocked(password)
	}
	return m.saveLocked()
}

// HasPermanentPassword reports whether unattended password access is enabled.
func (m *Manager) HasPermanentPassword() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.PermanentPassHash != ""
}

// UpdateSettings updates alias, relay URL, security policies, and host permissions.
func (m *Manager) UpdateSettings(alias string, relayURL string, perms protocol.PermConfig, requireApproval bool, autoRotatePIN bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(alias) != "" {
		m.cfg.Alias = strings.TrimSpace(alias)
	}
	m.cfg.RelayURL = strings.TrimSpace(relayURL)
	m.cfg.Permissions = perms
	m.cfg.RequireApproval = requireApproval
	m.cfg.AutoRotatePIN = autoRotatePIN
	return m.saveLocked()
}

// CheckBruteForceLock returns (locked, remainingSeconds) for a given source IP, controller ID, or host-wide global lock.
func (m *Manager) CheckBruteForceLock(actorKey string) (bool, int) {
	key := normalizeActorKey(actorKey)
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	// Check host-wide global lock first (defeats WAN attackers who randomize ControllerID on every attempt)
	if m.globalLockedUntil.After(now) {
		rem := int(m.globalLockedUntil.Sub(now).Seconds()) + 1
		return true, rem
	}
	if !m.globalLockedUntil.IsZero() && now.After(m.globalLockedUntil) {
		m.globalFails = 0
		m.globalLockedUntil = time.Time{}
	}

	tr, ok := m.rateTrack[key]
	if !ok {
		return false, 0
	}
	if tr.lockedUntil.After(now) {
		rem := int(tr.lockedUntil.Sub(now).Seconds()) + 1
		return true, rem
	}
	if !tr.lockedUntil.IsZero() && now.After(tr.lockedUntil) {
		delete(m.rateTrack, key)
	}
	return false, 0
}

// VerifySecretWithRateLimit enforces per-actor (5 failures -> 5 min ban) AND host-wide global (10 failures -> 5 min ban)
// anti-brute-force lockout plus constant-time secret matching.
// Returns (accepted, usedPermanentPass, remainingLockSeconds).
func (m *Manager) VerifySecretWithRateLimit(actorKey string, candidate string) (bool, bool, int) {
	if locked, rem := m.CheckBruteForceLock(actorKey); locked {
		return false, false, rem
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	candidate = strings.TrimSpace(candidate)
	matchedPIN := false
	matchedPerm := false

	if candidate != "" {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(m.cfg.SessionPIN)) == 1 {
			matchedPIN = true
		} else if m.cfg.PermanentPassHash != "" {
			candHash := m.hashPasswordLocked(candidate)
			if subtle.ConstantTimeCompare([]byte(candHash), []byte(m.cfg.PermanentPassHash)) == 1 {
				matchedPerm = true
			}
		}
	}

	key := normalizeActorKey(actorKey)
	if matchedPIN || matchedPerm {
		delete(m.rateTrack, key)
		m.globalFails = 0
		m.globalLockedUntil = time.Time{}
		return true, matchedPerm, 0
	}

	// Prevent unbounded map growth under distributed spray attacks
	if len(m.rateTrack) > 1000 {
		now := time.Now()
		for k, v := range m.rateTrack {
			if !v.lockedUntil.After(now) {
				delete(m.rateTrack, k)
			}
		}
	}

	tr, exists := m.rateTrack[key]
	if !exists {
		tr = &failTracker{}
		m.rateTrack[key] = tr
	}
	tr.failures++
	m.globalFails++

	if m.globalFails >= MaxGlobalFailedPINAttempts {
		m.globalLockedUntil = time.Now().Add(LockoutDuration)
		return false, false, int(LockoutDuration.Seconds())
	}
	if tr.failures >= MaxFailedPINAttempts {
		tr.lockedUntil = time.Now().Add(LockoutDuration)
		return false, false, int(LockoutDuration.Seconds())
	}
	return false, false, 0
}

// VerifySecret checks if candidate matches either the active 6-digit PIN or the permanent unattended password.
func (m *Manager) VerifySecret(candidate string) bool {
	ok, _, _ := m.VerifySecretWithRateLimit("internal", candidate)
	return ok
}

// RecordAudit appends an entry to the in-memory session audit trail (capped at 200 entries).
func (m *Manager) RecordAudit(rec AuditRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec.Timestamp == 0 {
		rec.Timestamp = time.Now().UnixMilli()
	}
	m.auditLogs = append([]AuditRecord{rec}, m.auditLogs...)
	if len(m.auditLogs) > 200 {
		m.auditLogs = m.auditLogs[:200]
	}
}

// GetAuditLogs returns recent session audit records.
func (m *Manager) GetAuditLogs() []AuditRecord {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AuditRecord, len(m.auditLogs))
	copy(out, m.auditLogs)
	return out
}

// Stretched key derivation (120,000 rounds of HMAC-SHA256 with device salt) resistant to offline GPU brute-forcing.
func (m *Manager) hashPasswordLocked(pw string) string {
	salt := []byte("ai-remote-v2-salt:" + CleanID(m.cfg.DeviceID))
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(pw))
	digest := mac.Sum(nil)

	for i := 1; i < pbkdfIterations; i++ {
		mac.Reset()
		mac.Write(digest)
		digest = mac.Sum(digest[:0])
	}
	return "v2$" + hex.EncodeToString(digest)
}

func (m *Manager) saveLocked() error {
	data, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.cfgPath, data, 0o600)
}

func normalizeActorKey(addr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err == nil && host != "" {
		return host
	}
	if addr == "" {
		return "unknown"
	}
	return addr
}

// IsLoopbackRequest checks whether an HTTP request originates from localhost (127.0.0.1 or ::1).
// Prevents attackers on the same Wi-Fi/LAN from opening http://<victim-lan-ip>:7080 to spy on the victim's PIN or settings!
func IsLoopbackRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return host == "localhost"
	}
	return ip.IsLoopback()
}

// GenerateDigits produces n cryptographically random numeric digits (first digit non-zero).
func GenerateDigits(n int) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	for i := 0; i < n; i++ {
		max := int64(10)
		offset := int64(0)
		if i == 0 {
			max = 9
			offset = 1
		}
		v, err := rand.Int(rand.Reader, big.NewInt(max))
		if err != nil {
			b.WriteByte('5')
			continue
		}
		b.WriteByte(byte('0' + v.Int64() + offset))
	}
	return b.String()
}

// CleanID strips spaces and dashes from a formatted 9-digit Device ID.
func CleanID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FormatID formats "123456789" into "123 456 789".
func FormatID(id string) string {
	clean := CleanID(id)
	if len(clean) != 9 {
		return id
	}
	return clean[0:3] + " " + clean[3:6] + " " + clean[6:9]
}

// LocalIPv4Addresses returns non-loopback IPv4 addresses on the machine.
func LocalIPv4Addresses() []string {
	var ips []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ips
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() {
			continue
		}
		ip4 := ipNet.IP.To4()
		if ip4 == nil {
			continue
		}
		ips = append(ips, ip4.String())
	}
	return ips
}
