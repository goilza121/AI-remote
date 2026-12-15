package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/crypto"
	"github.com/goilza121/AI-remote/internal/protocol"
	"github.com/goilza121/AI-remote/internal/updater"
	"github.com/gorilla/websocket"
)

// AuthManager returns the underlying auth.Manager for in-process Native GUI use.
func (n *Node) AuthManager() *auth.Manager {
	return n.authMgr
}

// Updater returns the underlying GitHub self-updater service.
func (n *Node) Updater() *updater.Service {
	return n.updateSvc
}

// ListenPort returns the local Host daemon port.
func (n *Node) ListenPort() int {
	return n.listenPort
}

// RelayConnected reports whether the WAN Relay registration channel is currently online.
func (n *Node) RelayConnected() bool {
	return n.relayOnline.Load()
}

// CaptureDisplays returns detected displays along with ("native" or "virtual") capture mode.
func (n *Node) CaptureDisplays() ([]protocol.DisplayInfo, string) {
	return n.captureEng.Displays()
}

// HardwareProfile returns this Host machine's evaluated CPU, RAM, and 60/30 FPS capability profile.
func (n *Node) HardwareProfile() protocol.HardwareSpec {
	return n.captureEng.HardwareProfile()
}

// ActiveSessions returns a snapshot of currently connected incoming remote controllers.
func (n *Node) ActiveSessions() []*ActiveSession {
	n.sessionsMu.RLock()
	defer n.sessionsMu.RUnlock()
	out := make([]*ActiveSession, 0, len(n.sessions))
	for _, s := range n.sessions {
		out = append(out, s)
	}
	return out
}

// KickSession disconnects an active incoming controller by session ID.
func (n *Node) KickSession(sessionID string) {
	n.sessionsMu.RLock()
	sess, ok := n.sessions[sessionID]
	n.sessionsMu.RUnlock()
	if ok && sess.disconnectFn != nil {
		sess.disconnectFn()
	}
}

// PendingApprovals returns a snapshot of incoming sessions waiting for Accept/Reject.
func (n *Node) PendingApprovals() []*PendingApproval {
	n.approvalsMu.RLock()
	defer n.approvalsMu.RUnlock()
	out := make([]*PendingApproval, 0, len(n.approvals))
	for _, p := range n.approvals {
		out = append(out, p)
	}
	return out
}

// RespondApproval approves or rejects a pending incoming connection request.
func (n *Node) RespondApproval(requestID string, approve bool) {
	n.approvalsMu.RLock()
	pending, ok := n.approvals[requestID]
	n.approvalsMu.RUnlock()
	if ok {
		select {
		case pending.decisionCh <- approve:
		default:
		}
	}
}

// DiscoverPeers returns merged LAN + WAN Relay peers directly in-process.
func (n *Node) DiscoverPeers() []protocol.PeerBeacon {
	cfg := n.authMgr.GetConfig()
	selfID := auth.CleanID(cfg.DeviceID)
	merged := make(map[string]protocol.PeerBeacon)

	if cfg.RelayURL != "" {
		httpBase := toHTTPURL(cfg.RelayURL)
		client := &http.Client{Timeout: 2500 * time.Millisecond}
		resp, err := client.Get(buildRelayEndpoint(httpBase, "/relay/peers", map[string]string{"exclude": selfID}))
		if err == nil {
			var parsed struct {
				Peers []protocol.PeerBeacon `json:"peers"`
			}
			if json.NewDecoder(resp.Body).Decode(&parsed) == nil {
				for _, p := range parsed.Peers {
					id := auth.CleanID(p.DeviceID)
					if id != "" && id != selfID {
						p.Source = "wan"
						merged[id] = p
					}
				}
			}
			_ = resp.Body.Close()
		}
	}

	for _, lp := range n.lanDiscovery.Peers() {
		id := auth.CleanID(lp.DeviceID)
		if id != "" && id != selfID {
			lp.Source = "lan"
			merged[id] = lp
		}
	}

	out := make([]protocol.PeerBeacon, 0, len(merged))
	for _, p := range merged {
		out = append(out, p)
	}
	return out
}

// DialEncryptedRemote dials a remote Host directly from the Native GUI (auto LAN -> WAN Relay fallback)
// and completes the X25519 + AES-256-GCM E2EE handshake.
func (n *Node) DialEncryptedRemote(ctx context.Context, target string, modeHint string) (*crypto.SecureConn, string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, "", fmt.Errorf("กรุณาระบุรหัสเครื่อง 9 หลัก หรือ IP:Port")
	}

	remoteWSURL, routeLabel, err := n.resolveTargetWebSocket(target, modeHint)
	if err != nil {
		return nil, "", err
	}

	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	rawConn, _, err := dialer.DialContext(ctx, remoteWSURL, nil)
	if err != nil {
		cleanID := auth.CleanID(target)
		relayURL := strings.TrimSpace(n.authMgr.GetConfig().RelayURL)
		if modeHint != "wan" && len(cleanID) == 9 && relayURL != "" {
			wanWS := buildRelayEndpoint(toWebSocketURL(relayURL), "/relay/connect", map[string]string{"target_id": cleanID})
			rawConn, _, err = dialer.DialContext(ctx, wanWS, nil)
			routeLabel = "WAN Relay"
			remoteWSURL = wanWS
		}
		if err != nil {
			return nil, "", fmt.Errorf("ไม่สามารถเชื่อมต่อเครื่องปลายทาง (%s): %v", target, err)
		}
	}

	secConn, err := crypto.HandshakeController(rawConn)
	if err != nil {
		_ = rawConn.Close()
		return nil, "", err
	}

	n.authMgr.RecordAudit(auth.AuditRecord{
		Direction:  "outgoing",
		PeerID:     target,
		PeerName:   target,
		RemoteAddr: remoteWSURL,
		Status:     "connected",
		Detail:     fmt.Sprintf("Native E2EE [%s] via %s", secConn.Fingerprint(), routeLabel),
	})

	return secConn, routeLabel, nil
}
