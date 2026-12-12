package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/goilza121/AI-remote/internal/protocol"
)

// AuditRecord logs every incoming and outgoing remote session event.
type AuditRecord struct {
	Timestamp      int64  `json:"ts"`
	Direction      string `json:"direction"` // "incoming" or "outgoing"
	PeerID         string `json:"peer_id"`
	PeerName       string `json:"peer_name"`
	RemoteAddr     string `json:"remote_addr"`
	Status         string `json:"status"` // "connected", "rejected", "disconnected"
	Detail         string `json:"detail,omitempty"`
}

// Config holds persistent device identity, security settings, and WAN relay settings.
type Config struct {
	DeviceID         string              `json:"device_id"`
	Alias            string              `json:"alias"`
	SessionPIN       string              `json:"session_pin"`
	PermanentPassHash string             `json:"permanent_pass_hash,omitempty"`
	RelayURL         string              `json:"relay_url"`
	Permissions      protocol.PermConfig `json:"permissions"`
}

// Manager manages device identity, PIN rotation, password verification, and session audit logs.
type Manager struct {
	mu         sync.RWMutex
	cfgPath    string
	cfg        Config
	auditLogs  []AuditRecord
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

	cfgPath := filepath.Join(configDir, "config.json")
	m := &Manager{
		cfgPath:   cfgPath,
		auditLogs: make([]AuditRecord, 0, 64),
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
	// Default permissions for newly initialized installations
	if !changed && rawExists(cfgPath) {
		// keep loaded permissions
	} else if !rawExists(cfgPath) {
		m.cfg.Permissions = protocol.PermConfig{
			AllowControl:   true,
			AllowFiles:     true,
			AllowTerminal:  true,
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

// SetPermanentPassword sets or clears an unattended permanent password (stored hashed with SHA-256 + device salt).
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

// UpdateSettings updates alias, relay URL, and host permissions.
func (m *Manager) UpdateSettings(alias string, relayURL string, perms protocol.PermConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(alias) != "" {
		m.cfg.Alias = strings.TrimSpace(alias)
	}
	m.cfg.RelayURL = strings.TrimSpace(relayURL)
	m.cfg.Permissions = perms
	return m.saveLocked()
}

// VerifySecret checks if candidate matches either the active 6-digit PIN or the permanent unattended password.
func (m *Manager) VerifySecret(candidate string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(candidate), []byte(m.cfg.SessionPIN)) == 1 {
		return true
	}
	if m.cfg.PermanentPassHash != "" {
		candHash := m.hashPasswordLocked(candidate)
		if subtle.ConstantTimeCompare([]byte(candHash), []byte(m.cfg.PermanentPassHash)) == 1 {
			return true
		}
	}
	return false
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

func (m *Manager) hashPasswordLocked(pw string) string {
	sum := sha256.Sum256([]byte("ai-remote:" + CleanID(m.cfg.DeviceID) + ":" + pw))
	return hex.EncodeToString(sum[:])
}

func (m *Manager) saveLocked() error {
	data, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.cfgPath, data, 0o600)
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
