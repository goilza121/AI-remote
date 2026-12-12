package agent

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/capture"
	"github.com/goilza121/AI-remote/internal/discovery"
	"github.com/goilza121/AI-remote/internal/files"
	"github.com/goilza121/AI-remote/internal/input"
	"github.com/goilza121/AI-remote/internal/protocol"
	"github.com/goilza121/AI-remote/internal/relay"
	"github.com/goilza121/AI-remote/internal/terminal"
	"github.com/goilza121/AI-remote/internal/updater"
	"github.com/gorilla/websocket"
)

const binaryFrameMagic byte = 0xA1

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 64 * 1024,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

// ActiveSession summarizes a currently connected controller viewing/controlling this machine.
type ActiveSession struct {
	SessionID      string `json:"session_id"`
	ControllerID   string `json:"controller_id"`
	ControllerName string `json:"controller_name"`
	RemoteAddr     string `json:"remote_addr"`
	Transport      string `json:"transport"` // "lan" or "wan-relay"
	ConnectedAt    int64  `json:"connected_at"`
	disconnectFn   func()
}

// Node is the unified Host + Controller runtime running on each device.
type Node struct {
	authMgr       *auth.Manager
	lanDiscovery  *discovery.Service
	embeddedRelay *relay.Server
	captureEng    *capture.Engine
	inputInj      *input.Injector
	updateSvc     *updater.Service
	listenPort    int

	relayOnline atomic.Bool
	relayCancel context.CancelFunc
	relayMu     sync.Mutex

	sessionsMu sync.RWMutex
	sessions   map[string]*ActiveSession
}

// NewNode constructs a unified AI-remote Node.
func NewNode(authMgr *auth.Manager, port int, discoveryPort int, forceVirtual bool) *Node {
	cfg := authMgr.GetConfig()
	capEng := capture.NewEngine(auth.FormatID(cfg.DeviceID), cfg.Alias, forceVirtual)
	inj := input.NewInjector(capEng)
	disc := discovery.New(cfg.DeviceID, func() string {
		return authMgr.GetConfig().Alias
	}, port, discoveryPort)

	return &Node{
		authMgr:       authMgr,
		lanDiscovery:  disc,
		embeddedRelay: relay.NewServer(),
		captureEng:    capEng,
		inputInj:      inj,
		updateSvc:     updater.NewService(updater.BuildMeta{Version: "0.1.0-beta", Commit: "dev", Repo: updater.DefaultRepo}),
		listenPort:    port,
		sessions:      make(map[string]*ActiveSession),
	}
}

// SetUpdater attaches a customized updater service (with compile-time version and git commit SHA).
func (n *Node) SetUpdater(svc *updater.Service) {
	if svc != nil {
		n.updateSvc = svc
	}
}

// Start begins LAN discovery and WAN relay registration loops.
func (n *Node) Start(ctx context.Context) {
	n.lanDiscovery.Start(ctx)
	n.RestartRelayWorker(ctx)
}

// RestartRelayWorker reconnects the outbound WAN Relay registration channel whenever RelayURL changes.
func (n *Node) RestartRelayWorker(parentCtx context.Context) {
	n.relayMu.Lock()
	defer n.relayMu.Unlock()

	if n.relayCancel != nil {
		n.relayCancel()
		n.relayCancel = nil
	}
	n.relayOnline.Store(false)

	relayURL := strings.TrimSpace(n.authMgr.GetConfig().RelayURL)
	if relayURL == "" {
		return
	}

	rCtx, cancel := context.WithCancel(parentCtx)
	n.relayCancel = cancel
	go n.relayRegistrationLoop(rCtx, relayURL)
}

func (n *Node) relayRegistrationLoop(ctx context.Context, baseRelayURL string) {
	wsBase := toWebSocketURL(baseRelayURL)
	regEndpoint := strings.TrimRight(wsBase, "/") + "/relay/register"

	for {
		if ctx.Err() != nil {
			return
		}
		n.runSingleRelayRegistration(ctx, wsBase, regEndpoint)
		n.relayOnline.Store(false)

		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (n *Node) runSingleRelayRegistration(ctx context.Context, wsBase string, regEndpoint string) {
	dialer := websocket.Dialer{HandshakeTimeout: 6 * time.Second}
	conn, _, err := dialer.DialContext(ctx, regEndpoint, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	cfg := n.authMgr.GetConfig()
	regMsg := protocol.NewEnvelope(protocol.MsgRelayRegister, protocol.PeerBeacon{
		DeviceID: auth.CleanID(cfg.DeviceID),
		Hostname: cfg.Alias,
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		Port:     n.listenPort,
		LocalIPs: auth.LocalIPv4Addresses(),
	})
	raw, _ := json.Marshal(regMsg)
	var writeMu sync.Mutex
	writeMu.Lock()
	err = conn.WriteMessage(websocket.TextMessage, raw)
	writeMu.Unlock()
	if err != nil {
		return
	}

	// Heartbeat goroutine
	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		ticker := time.NewTicker(12 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				hb, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgPing, nil))
				writeMu.Lock()
				_ = conn.WriteMessage(websocket.TextMessage, hb)
				writeMu.Unlock()
			}
		}
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var env protocol.Envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		switch env.Type {
		case protocol.MsgRelayRegistered:
			n.relayOnline.Store(true)
		case protocol.MsgRelayBridge:
			payloadBytes, _ := json.Marshal(env.Payload)
			var req struct {
				Token string `json:"token"`
			}
			if json.Unmarshal(payloadBytes, &req) == nil && req.Token != "" {
				go n.openOutboundRelayTunnel(wsBase, req.Token)
			}
		}
	}
}

func (n *Node) openOutboundRelayTunnel(wsBase string, token string) {
	tunnelURL := strings.TrimRight(wsBase, "/") + "/relay/tunnel?token=" + url.QueryEscape(token)
	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	conn, _, err := dialer.Dial(tunnelURL, nil)
	if err != nil {
		log.Printf("relay tunnel dial error: %v", err)
		return
	}
	n.serveHostSession(conn, "WAN-Relay", "wan-relay")
}

// RegisterRoutes attaches Host session socket, Embedded Relay Server, and Unified Controller UI API endpoints.
func (n *Node) RegisterRoutes(mux *http.ServeMux) {
	// Embedded Relay server routes so any instance can also serve as a self-hosted Relay hub!
	n.embeddedRelay.RegisterRoutes(mux)

	// Direct LAN / IP Host endpoint
	mux.HandleFunc("/ws/host", func(w http.ResponseWriter, r *http.Request) {
		conn, err := wsUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		n.serveHostSession(conn, r.RemoteAddr, "lan")
	})

	// Local Controller proxy socket: resolves target ID via LAN first, Direct IP:Port second, or WAN Relay third!
	mux.HandleFunc("/ws/controller", n.handleLocalControllerProxy)

	// REST APIs for the unified local UI
	mux.HandleFunc("/api/status", n.handleAPIStatus)
	mux.HandleFunc("/api/peers", n.handleAPIPeers)
	mux.HandleFunc("/api/pin/rotate", n.handleAPIRotatePIN)
	mux.HandleFunc("/api/settings", n.handleAPISettings)
	mux.HandleFunc("/api/password", n.handleAPIPassword)
	mux.HandleFunc("/api/sessions/kick", n.handleAPIKickSession)
	mux.HandleFunc("/api/preview.jpg", n.handleAPILocalPreview)
	mux.HandleFunc("/api/update/check", n.handleAPIUpdateCheck)
	mux.HandleFunc("/api/update/apply", n.handleAPIUpdateApply)
}

// serveHostSession authenticates an incoming controller WebSocket and streams desktop frames + processes remote input/files/terminal.
func (n *Node) serveHostSession(conn *websocket.Conn, remoteAddr string, transport string) {
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	_, msgData, err := conn.ReadMessage()
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	var env protocol.Envelope
	if err := json.Unmarshal(msgData, &env); err != nil || env.Type != protocol.MsgAuthRequest {
		return
	}

	rawPayload, _ := json.Marshal(env.Payload)
	var authReq protocol.AuthRequest
	if err := json.Unmarshal(rawPayload, &authReq); err != nil {
		return
	}

	var writeMu sync.Mutex
	sendEnvelope := func(t protocol.MessageType, payload any) error {
		b, err := json.Marshal(protocol.NewEnvelope(t, payload))
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteMessage(websocket.TextMessage, b)
	}

	if !n.authMgr.VerifySecret(authReq.PIN) {
		n.authMgr.RecordAudit(auth.AuditRecord{
			Direction:  "incoming",
			PeerID:     authReq.ControllerID,
			PeerName:   authReq.ControllerName,
			RemoteAddr: remoteAddr,
			Status:     "rejected",
			Detail:     "Invalid PIN / Password",
		})
		_ = sendEnvelope(protocol.MsgAuthResponse, protocol.AuthResponse{
			Accepted: false,
			Reason:   "รหัส PIN หรือรหัสผ่านไม่ถูกต้อง",
		})
		return
	}

	sessionID := newSessionID()
	cfg := n.authMgr.GetConfig()
	displays, capMode := n.captureEng.Displays()
	hostInfo := protocol.HostStatus{
		DeviceID:    auth.CleanID(cfg.DeviceID),
		Hostname:    cfg.Alias,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		LocalIPs:    auth.LocalIPv4Addresses(),
		ListenPort:  n.listenPort,
		Displays:    displays,
		CaptureMode: capMode,
	}

	err = sendEnvelope(protocol.MsgAuthResponse, protocol.AuthResponse{
		Accepted:    true,
		SessionID:   sessionID,
		Host:        hostInfo,
		Permissions: cfg.Permissions,
	})
	if err != nil {
		return
	}

	sessCtx, cancelSess := context.WithCancel(context.Background())
	defer cancelSess()

	active := &ActiveSession{
		SessionID:      sessionID,
		ControllerID:   authReq.ControllerID,
		ControllerName: authReq.ControllerName,
		RemoteAddr:     remoteAddr,
		Transport:      transport,
		ConnectedAt:    time.Now().UnixMilli(),
		disconnectFn: func() {
			cancelSess()
			_ = conn.Close()
		},
	}

	n.sessionsMu.Lock()
	n.sessions[sessionID] = active
	n.sessionsMu.Unlock()

	n.authMgr.RecordAudit(auth.AuditRecord{
		Direction:  "incoming",
		PeerID:     authReq.ControllerID,
		PeerName:   authReq.ControllerName,
		RemoteAddr: remoteAddr,
		Status:     "connected",
		Detail:     "Transport: " + transport,
	})

	defer func() {
		n.sessionsMu.Lock()
		delete(n.sessions, sessionID)
		n.sessionsMu.Unlock()
		n.authMgr.RecordAudit(auth.AuditRecord{
			Direction:  "incoming",
			PeerID:     authReq.ControllerID,
			PeerName:   authReq.ControllerName,
			RemoteAddr: remoteAddr,
			Status:     "disconnected",
		})
	}()

	// Stream configuration guarded by mutex
	var streamCfgMu sync.RWMutex
	streamCfg := protocol.ScreenConfig{
		DisplayIndex: 0,
		FPS:          15,
		Quality:      68,
		MaxWidth:     1280,
		Paused:       false,
	}

	// Screen frame streaming goroutine (sends compact binary JPEG frames: [0xA1][width:u16][height:u16][ts_ms:u64][jpeg...])
	go func() {
		for {
			select {
			case <-sessCtx.Done():
				return
			default:
			}

			streamCfgMu.RLock()
			sc := streamCfg
			streamCfgMu.RUnlock()

			fps := sc.FPS
			if fps < 1 {
				fps = 1
			} else if fps > 30 {
				fps = 30
			}
			interval := time.Duration(1000/fps) * time.Millisecond

			if !sc.Paused {
				start := time.Now()
				jpg, w, h, err := n.captureEng.CaptureJPEG(sc.DisplayIndex, sc.Quality, sc.MaxWidth)
				if err == nil && len(jpg) > 0 {
					header := make([]byte, 13+len(jpg))
					header[0] = binaryFrameMagic
					binary.BigEndian.PutUint16(header[1:3], uint16(w))
					binary.BigEndian.PutUint16(header[3:5], uint16(h))
					binary.BigEndian.PutUint64(header[5:13], uint64(time.Now().UnixMilli()))
					copy(header[13:], jpg)

					writeMu.Lock()
					wErr := conn.WriteMessage(websocket.BinaryMessage, header)
					writeMu.Unlock()
					if wErr != nil {
						cancelSess()
						return
					}
				}
				elapsed := time.Since(start)
				if elapsed < interval {
					time.Sleep(interval - elapsed)
				}
			} else {
				time.Sleep(200 * time.Millisecond)
			}
		}
	}()

	// Control message receive loop
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var msg protocol.Envelope
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		perms := n.authMgr.GetConfig().Permissions
		rawP, _ := json.Marshal(msg.Payload)

		switch msg.Type {
		case protocol.MsgPing:
			_ = sendEnvelope(protocol.MsgPong, msg.Timestamp)

		case protocol.MsgDisconnect:
			return

		case protocol.MsgScreenConfig:
			var next protocol.ScreenConfig
			if json.Unmarshal(rawP, &next) == nil {
				streamCfgMu.Lock()
				streamCfg = next
				streamCfgMu.Unlock()
			}

		case protocol.MsgMouseMove:
			if perms.AllowControl {
				var ev protocol.MouseMoveEvent
				if json.Unmarshal(rawP, &ev) == nil {
					n.inputInj.MoveMouse(ev)
				}
			}

		case protocol.MsgMouseButton:
			if perms.AllowControl {
				var ev protocol.MouseButtonEvent
				if json.Unmarshal(rawP, &ev) == nil {
					n.inputInj.MouseButton(ev)
				}
			}

		case protocol.MsgMouseScroll:
			if perms.AllowControl {
				var ev protocol.MouseScrollEvent
				if json.Unmarshal(rawP, &ev) == nil {
					n.inputInj.MouseScroll(ev)
				}
			}

		case protocol.MsgKeyEvent:
			if perms.AllowControl {
				var ev protocol.KeyEvent
				if json.Unmarshal(rawP, &ev) == nil {
					n.inputInj.Key(ev)
				}
			}

		case protocol.MsgClipboard:
			if perms.AllowClipboard {
				var clip struct {
					Text string `json:"text"`
				}
				if json.Unmarshal(rawP, &clip) == nil {
					n.inputInj.SetClipboard(clip.Text)
				}
			}

		case protocol.MsgFileListRequest:
			if !perms.AllowFiles {
				_ = sendEnvelope(protocol.MsgFileListResponse, protocol.FileListResponse{
					Error: "เครื่องปลายทางปิดสิทธิ์การเข้าถึงไฟล์ไว้",
				})
				continue
			}
			var req protocol.FileListRequest
			_ = json.Unmarshal(rawP, &req)
			_ = sendEnvelope(protocol.MsgFileListResponse, files.ListDir(req.Path))

		case protocol.MsgFileUpload:
			if !perms.AllowFiles {
				_ = sendEnvelope(protocol.MsgFileUpload, map[string]any{"error": "permission denied"})
				continue
			}
			var up protocol.FileTransferPayload
			if json.Unmarshal(rawP, &up) == nil {
				savedPath, err := files.SaveUpload(up)
				errStr := ""
				if err != nil {
					errStr = err.Error()
				}
				_ = sendEnvelope(protocol.MsgFileUpload, map[string]any{
					"file_name":  up.FileName,
					"saved_path": savedPath,
					"error":      errStr,
				})
			}

		case protocol.MsgFileDownloadReq:
			if !perms.AllowFiles {
				_ = sendEnvelope(protocol.MsgFileDownloadResp, protocol.FileTransferPayload{Error: "permission denied"})
				continue
			}
			var req struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(rawP, &req) == nil {
				_ = sendEnvelope(protocol.MsgFileDownloadResp, files.ReadDownload(req.Path))
			}

		case protocol.MsgTermExec:
			if !perms.AllowTerminal {
				_ = sendEnvelope(protocol.MsgTermOutput, protocol.TermOutputResponse{
					Output:   "เครื่องปลายทางปิดสิทธิ์ Remote Terminal ไว้",
					ExitCode: 126,
				})
				continue
			}
			var req protocol.TermExecRequest
			if json.Unmarshal(rawP, &req) == nil {
				go func(r protocol.TermExecRequest) {
					res := terminal.Execute(r)
					_ = sendEnvelope(protocol.MsgTermOutput, res)
				}(req)
			}

		case protocol.MsgChat:
			var chat protocol.ChatMessage
			if json.Unmarshal(rawP, &chat) == nil {
				_ = sendEnvelope(protocol.MsgChat, chat)
			}
		}
	}
}

// handleLocalControllerProxy connects the local UI Controller to any remote Host seamlessly:
// 1. Direct IP / Hostname (e.g. "192.168.1.25:7080" or "localhost:7081")
// 2. Discovered LAN Peer by 9-digit Device ID (ultra-low latency local socket)
// 3. Self-loopback test if connecting to own 9-digit Device ID
// 4. WAN Relay Server fallback by 9-digit Device ID (cross-network NAT traversal)
func (n *Node) handleLocalControllerProxy(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("target"))
	modeHint := strings.TrimSpace(r.URL.Query().Get("mode")) // "auto", "lan", "wan"

	uiConn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	sendErr := func(reason string) {
		msg, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgAuthResponse, protocol.AuthResponse{
			Accepted: false,
			Reason:   reason,
		}))
		_ = uiConn.WriteMessage(websocket.TextMessage, msg)
		_ = uiConn.Close()
	}

	if target == "" {
		sendErr("กรุณาระบุรหัสเครื่อง 9 หลัก หรือ IP:Port ของเครื่องปลายทาง")
		return
	}

	remoteWSURL, routeLabel, err := n.resolveTargetWebSocket(target, modeHint)
	if err != nil {
		sendErr(err.Error())
		return
	}

	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	remoteConn, _, err := dialer.Dial(remoteWSURL, nil)
	if err != nil {
		// If auto LAN dial failed and we have a Relay URL + 9-digit ID, automatically fall back to WAN Relay!
		cleanID := auth.CleanID(target)
		relayURL := strings.TrimSpace(n.authMgr.GetConfig().RelayURL)
		if modeHint != "wan" && len(cleanID) == 9 && relayURL != "" {
			wanWS := strings.TrimRight(toWebSocketURL(relayURL), "/") + "/relay/connect?target_id=" + cleanID
			remoteConn, _, err = dialer.Dial(wanWS, nil)
			routeLabel = "WAN Relay"
		}
		if err != nil {
			sendErr(fmt.Sprintf("ไม่สามารถเชื่อมต่อเครื่องปลายทาง (%s): %v", target, err))
			return
		}
	}

	n.authMgr.RecordAudit(auth.AuditRecord{
		Direction:  "outgoing",
		PeerID:     target,
		PeerName:   target,
		RemoteAddr: remoteWSURL,
		Status:     "connected",
		Detail:     "Route: " + routeLabel,
	})

	bridgeConns(uiConn, remoteConn)
}

func (n *Node) resolveTargetWebSocket(target string, modeHint string) (wsURL string, route string, err error) {
	cfg := n.authMgr.GetConfig()
	cleanID := auth.CleanID(target)

	// Explicit IP/hostname (contains '.', ':', or 'localhost')
	if strings.Contains(target, ".") || strings.Contains(target, ":") || strings.HasPrefix(target, "localhost") {
		hostPort := target
		if !strings.Contains(hostPort, ":") {
			hostPort = fmt.Sprintf("%s:%d", hostPort, n.listenPort)
		}
		return "ws://" + hostPort + "/ws/host", "Direct IP (" + hostPort + ")", nil
	}

	if len(cleanID) != 9 {
		return "", "", fmt.Errorf("รูปแบบรหัสเครื่องไม่ถูกต้อง (ต้องเป็นตัวเลข 9 หลัก หรือ IP:Port)")
	}

	// Force WAN Relay mode if explicitly selected
	if modeHint == "wan" {
		if cfg.RelayURL == "" {
			return "", "", fmt.Errorf("ยังไม่ได้ตั้งค่า WAN Relay Server URL")
		}
		return strings.TrimRight(toWebSocketURL(cfg.RelayURL), "/") + "/relay/connect?target_id=" + cleanID, "WAN Relay", nil
	}

	// Self loopback test support
	if cleanID == auth.CleanID(cfg.DeviceID) {
		return fmt.Sprintf("ws://127.0.0.1:%d/ws/host", n.listenPort), "Local Loopback", nil
	}

	// 1. Check LAN Discovery cache first
	if peer, ok := n.lanDiscovery.Lookup(cleanID); ok && peer.Address != "" && peer.Port > 0 {
		addr := fmt.Sprintf("%s:%d", peer.Address, peer.Port)
		return "ws://" + addr + "/ws/host", "LAN Direct (" + addr + ")", nil
	}

	// 2. Fallback to WAN Relay Server
	if cfg.RelayURL != "" {
		return strings.TrimRight(toWebSocketURL(cfg.RelayURL), "/") + "/relay/connect?target_id=" + cleanID, "WAN Relay", nil
	}

	return "", "", fmt.Errorf("ไม่พบเครื่อง %s ในวง LAN และยังไม่ได้เชื่อมต่อ WAN Relay Server", auth.FormatID(cleanID))
}

func bridgeConns(a, b *websocket.Conn) {
	var once sync.Once
	closeAll := func() {
		once.Do(func() {
			_ = a.Close()
			_ = b.Close()
		})
	}
	copyPump := func(src, dst *websocket.Conn) {
		defer closeAll()
		for {
			mt, msg, err := src.ReadMessage()
			if err != nil {
				return
			}
			// Translate relay_error envelope into auth_response rejection so UI handles it cleanly
			if mt == websocket.TextMessage {
				var env protocol.Envelope
				if json.Unmarshal(msg, &env) == nil && env.Type == protocol.MsgRelayError {
					rawP, _ := json.Marshal(env.Payload)
					var re struct {
						Error string `json:"error"`
					}
					_ = json.Unmarshal(rawP, &re)
					msg, _ = json.Marshal(protocol.NewEnvelope(protocol.MsgAuthResponse, protocol.AuthResponse{
						Accepted: false,
						Reason:   re.Error,
					}))
				}
			}
			if err := dst.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	}
	go copyPump(a, b)
	copyPump(b, a)
}

// REST API Handlers for Unified Application UI

func (n *Node) handleAPIStatus(w http.ResponseWriter, r *http.Request) {
	cfg := n.authMgr.GetConfig()
	displays, capMode := n.captureEng.Displays()

	n.sessionsMu.RLock()
	activeList := make([]*ActiveSession, 0, len(n.sessions))
	for _, s := range n.sessions {
		activeList = append(activeList, s)
	}
	n.sessionsMu.RUnlock()

	meta := n.updateSvc.Meta()
	writeJSON(w, map[string]any{
		"version":             meta.Version,
		"commit":              meta.Commit,
		"github_repo":         meta.Repo,
		"device_id":           auth.CleanID(cfg.DeviceID),
		"formatted_id":        auth.FormatID(cfg.DeviceID),
		"alias":               cfg.Alias,
		"session_pin":         cfg.SessionPIN,
		"has_permanent_pass":  n.authMgr.HasPermanentPassword(),
		"relay_url":           cfg.RelayURL,
		"relay_connected":     n.relayOnline.Load(),
		"permissions":         cfg.Permissions,
		"os":                  runtime.GOOS,
		"arch":                runtime.GOARCH,
		"local_ips":           auth.LocalIPv4Addresses(),
		"listen_port":         n.listenPort,
		"displays":            displays,
		"capture_mode":        capMode,
		"active_sessions":     activeList,
		"audit_logs":          n.authMgr.GetAuditLogs(),
	})
}

func (n *Node) handleAPIPeers(w http.ResponseWriter, r *http.Request) {
	cfg := n.authMgr.GetConfig()
	selfID := auth.CleanID(cfg.DeviceID)
	merged := make(map[string]protocol.PeerBeacon)

	// Query configured WAN Relay Server for online peers
	if cfg.RelayURL != "" {
		httpBase := toHTTPURL(cfg.RelayURL)
		client := &http.Client{Timeout: 2500 * time.Millisecond}
		resp, err := client.Get(strings.TrimRight(httpBase, "/") + "/relay/peers?exclude=" + selfID)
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

	// Overlay LAN peers (LAN takes priority when device is reachable on both LAN & WAN)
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
	writeJSON(w, map[string]any{"peers": out})
}

func (n *Node) handleAPIRotatePIN(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	newPIN := n.authMgr.RotatePIN()
	writeJSON(w, map[string]any{"session_pin": newPIN})
}

func (n *Node) handleAPISettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Alias       string              `json:"alias"`
		RelayURL    string              `json:"relay_url"`
		Permissions protocol.PermConfig `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	prevRelay := n.authMgr.GetConfig().RelayURL
	if err := n.authMgr.UpdateSettings(body.Alias, body.RelayURL, body.Permissions); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if strings.TrimSpace(prevRelay) != strings.TrimSpace(body.RelayURL) {
		n.RestartRelayWorker(context.Background())
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (n *Node) handleAPIPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := n.authMgr.SetPermanentPassword(body.Password); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "has_permanent_pass": n.authMgr.HasPermanentPassword()})
}

func (n *Node) handleAPIKickSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	n.sessionsMu.RLock()
	sess, ok := n.sessions[body.SessionID]
	n.sessionsMu.RUnlock()
	if ok && sess.disconnectFn != nil {
		sess.disconnectFn()
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (n *Node) handleAPILocalPreview(w http.ResponseWriter, r *http.Request) {
	jpg, _, _, err := n.captureEng.CaptureJPEG(0, 65, 640)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(jpg)
}

func (n *Node) handleAPIUpdateCheck(w http.ResponseWriter, r *http.Request) {
	res, err := n.updateSvc.Check()
	if err != nil {
		writeJSON(w, map[string]any{
			"error":            err.Error(),
			"current_version":  res.CurrentVersion,
			"current_commit":   res.CurrentCommit,
			"release_page_url": res.ReleasePageURL,
		})
		return
	}
	writeJSON(w, res)
}

func (n *Node) handleAPIUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	res, err := n.updateSvc.Apply(true)
	if err != nil {
		writeJSON(w, map[string]any{
			"success": false,
			"error":   err.Error(),
			"message": res.Message,
		})
		return
	}
	writeJSON(w, res)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func toWebSocketURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "https://") {
		return "wss://" + strings.TrimPrefix(raw, "https://")
	}
	if strings.HasPrefix(raw, "http://") {
		return "ws://" + strings.TrimPrefix(raw, "http://")
	}
	if strings.HasPrefix(raw, "ws://") || strings.HasPrefix(raw, "wss://") {
		return raw
	}
	return "ws://" + raw
}

func toHTTPURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "wss://") {
		return "https://" + strings.TrimPrefix(raw, "wss://")
	}
	if strings.HasPrefix(raw, "ws://") {
		return "http://" + strings.TrimPrefix(raw, "ws://")
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	return "http://" + raw
}

func newSessionID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
