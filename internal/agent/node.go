package agent

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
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
	"github.com/goilza121/AI-remote/internal/crypto"
	"github.com/goilza121/AI-remote/internal/discovery"
	"github.com/goilza121/AI-remote/internal/files"
	"github.com/goilza121/AI-remote/internal/input"
	"github.com/goilza121/AI-remote/internal/protocol"
	"github.com/goilza121/AI-remote/internal/relay"
	"github.com/goilza121/AI-remote/internal/terminal"
	"github.com/goilza121/AI-remote/internal/updater"
	"github.com/gorilla/websocket"
)

// Host socket accepts incoming peers over LAN/WAN (authenticated via E2EE + PIN + Brute-Force Limiter)
var hostWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 64 * 1024,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

// Local Controller UI socket strictly enforces localhost origin + loopback IP to defeat Cross-Site WebSocket Hijacking
var localUIWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 64 * 1024,
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		h := u.Hostname()
		return h == "127.0.0.1" || h == "localhost" || h == "::1"
	},
}

// ActiveSession summarizes a currently connected controller viewing/controlling this machine.
type ActiveSession struct {
	SessionID       string `json:"session_id"`
	ControllerID    string `json:"controller_id"`
	ControllerName  string `json:"controller_name"`
	RemoteAddr      string `json:"remote_addr"`
	Transport       string `json:"transport"` // "lan" or "wan-relay"
	E2EEFingerprint string `json:"e2ee_fingerprint"`
	ConnectedAt     int64  `json:"connected_at"`
	disconnectFn    func()
}

// PendingApproval represents an incoming connection waiting for the local operator to click Accept or Reject.
type PendingApproval struct {
	RequestID       string    `json:"request_id"`
	ControllerID    string    `json:"controller_id"`
	ControllerName  string    `json:"controller_name"`
	RemoteAddr      string    `json:"remote_addr"`
	Transport       string    `json:"transport"`
	E2EEFingerprint string    `json:"e2ee_fingerprint"`
	ExpiresAt       int64     `json:"expires_at"`
	decisionCh      chan bool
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

	approvalsMu sync.RWMutex
	approvals   map[string]*PendingApproval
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
		updateSvc:     updater.NewService(updater.BuildMeta{Version: "0.2.0", Commit: "dev", Repo: updater.DefaultRepo}),
		listenPort:    port,
		sessions:      make(map[string]*ActiveSession),
		approvals:     make(map[string]*PendingApproval),
	}
}

// SetUpdater attaches a customized updater service (with compile-time version and git commit SHA).
func (n *Node) SetUpdater(svc *updater.Service) {
	if svc != nil {
		n.updateSvc = svc
	}
}

// ProtectLocalUI wraps the static UI handler so ONLY the local machine user (127.0.0.1 / ::1) can open the control panel,
// and sets an HttpOnly SameSite=Strict CSRF cookie. Anyone on the LAN trying to open http://<LAN-IP>:7080 is blocked with 403!
func (n *Node) ProtectLocalUI(uiHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsLoopbackRequest(r) {
			http.Error(w, "403 Forbidden: AI-Remote Control Panel is restricted to localhost (127.0.0.1) for security.", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "ai_remote_csrf",
			Value:    n.authMgr.LocalUIToken(),
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		uiHandler.ServeHTTP(w, r)
	})
}

// guardLocalAPI enforces that /api/* endpoints are ONLY callable from localhost (127.0.0.1 / ::1)
// and that mutating POST requests carry either the HttpOnly SameSite=Strict cookie or matching X-CSRF-Token header.
func (n *Node) guardLocalAPI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsLoopbackRequest(r) {
			http.Error(w, "403 Forbidden: Local API restricted to 127.0.0.1", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			expected := []byte(n.authMgr.LocalUIToken())
			valid := false
			if c, err := r.Cookie("ai_remote_csrf"); err == nil {
				if subtle.ConstantTimeCompare([]byte(c.Value), expected) == 1 {
					valid = true
				}
			}
			if hdr := r.Header.Get("X-CSRF-Token"); !valid && hdr != "" {
				if subtle.ConstantTimeCompare([]byte(hdr), expected) == 1 {
					valid = true
				}
			}
			if !valid {
				http.Error(w, "403 Forbidden: Invalid CSRF session token", http.StatusForbidden)
				return
			}
		}
		next(w, r)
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
	regEndpoint := buildRelayEndpoint(wsBase, "/relay/register", nil)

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
	tunnelURL := buildRelayEndpoint(wsBase, "/relay/tunnel", map[string]string{"token": token})
	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	conn, _, err := dialer.Dial(tunnelURL, nil)
	if err != nil {
		log.Printf("relay tunnel dial error: %v", err)
		return
	}
	n.serveHostSession(conn, "WAN-Relay", "wan-relay")
}

// RegisterRoutes attaches Host session socket (E2EE), Embedded Relay Server, and Loopback-Protected UI API endpoints.
func (n *Node) RegisterRoutes(mux *http.ServeMux) {
	// Embedded Relay server routes (blind encrypted byte-forwarding)
	n.embeddedRelay.RegisterRoutes(mux)

	// Public LAN / Direct IP Host endpoint (protected by mandatory X25519+AES-256-GCM E2EE + PIN + Brute-Force Limiter)
	mux.HandleFunc("/ws/host", func(w http.ResponseWriter, r *http.Request) {
		if locked, _ := n.authMgr.CheckBruteForceLock(r.RemoteAddr); locked {
			http.Error(w, "429 Too Many Failed PIN Attempts", http.StatusTooManyRequests)
			return
		}
		conn, err := hostWSUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		n.serveHostSession(conn, r.RemoteAddr, "lan")
	})

	// Local Controller proxy socket: strictly localhost-only!
	mux.HandleFunc("/ws/controller", func(w http.ResponseWriter, r *http.Request) {
		if !auth.IsLoopbackRequest(r) {
			http.Error(w, "403 Forbidden: Controller proxy restricted to 127.0.0.1", http.StatusForbidden)
			return
		}
		n.handleLocalControllerProxy(w, r)
	})

	// Local REST APIs strictly locked to 127.0.0.1 + CSRF Token
	mux.HandleFunc("/api/status", n.guardLocalAPI(n.handleAPIStatus))
	mux.HandleFunc("/api/peers", n.guardLocalAPI(n.handleAPIPeers))
	mux.HandleFunc("/api/pin/rotate", n.guardLocalAPI(n.handleAPIRotatePIN))
	mux.HandleFunc("/api/settings", n.guardLocalAPI(n.handleAPISettings))
	mux.HandleFunc("/api/password", n.guardLocalAPI(n.handleAPIPassword))
	mux.HandleFunc("/api/sessions/kick", n.guardLocalAPI(n.handleAPIKickSession))
	mux.HandleFunc("/api/approvals/respond", n.guardLocalAPI(n.handleAPIApprovalRespond))
	mux.HandleFunc("/api/preview.jpg", n.guardLocalAPI(n.handleAPILocalPreview))
	mux.HandleFunc("/api/update/check", n.guardLocalAPI(n.handleAPIUpdateCheck))
	mux.HandleFunc("/api/update/apply", n.guardLocalAPI(n.handleAPIUpdateApply))
}

// serveHostSession performs X25519+AES-256-GCM E2EE handshake first, verifies PIN with brute-force lockout,
// optionally awaits interactive Host Approval, and streams encrypted frames + input/files/terminal.
func (n *Node) serveHostSession(rawConn *websocket.Conn, remoteAddr string, transport string) {
	defer rawConn.Close()

	// Step 1: Establish mandatory End-to-End Encrypted tunnel BEFORE any PIN or metadata is sent!
	secConn, err := crypto.HandshakeHost(rawConn)
	if err != nil {
		return
	}
	defer secConn.Close()

	_ = secConn.SetReadDeadline(time.Now().Add(15 * time.Second))
	_, msgData, err := secConn.ReadMessage()
	if err != nil {
		return
	}
	_ = secConn.SetReadDeadline(time.Time{})

	var env protocol.Envelope
	if err := json.Unmarshal(msgData, &env); err != nil || env.Type != protocol.MsgAuthRequest {
		return
	}

	rawPayload, _ := json.Marshal(env.Payload)
	var authReq protocol.AuthRequest
	if err := json.Unmarshal(rawPayload, &authReq); err != nil {
		return
	}

	sendEnvelope := func(t protocol.MessageType, payload any) error {
		b, err := json.Marshal(protocol.NewEnvelope(t, payload))
		if err != nil {
			return err
		}
		return secConn.WriteMessage(websocket.TextMessage, b)
	}

	actorKey := remoteAddr
	if transport == "wan-relay" && authReq.ControllerID != "" {
		actorKey = "wan:" + auth.CleanID(authReq.ControllerID)
	}

	okSecret, usedPermPass, lockSecs := n.authMgr.VerifySecretWithRateLimit(actorKey, authReq.PIN)
	if !okSecret {
		reason := "รหัส PIN หรือรหัสผ่านไม่ถูกต้อง"
		status := "rejected"
		if lockSecs > 0 {
			status = "blocked"
			reason = fmt.Sprintf("ใส่รหัสผิดเกินกำหนด ระบบล็อกการเชื่อมต่อชั่วคราว (%d วินาที)", lockSecs)
		}
		n.authMgr.RecordAudit(auth.AuditRecord{
			Direction:  "incoming",
			PeerID:     authReq.ControllerID,
			PeerName:   authReq.ControllerName,
			RemoteAddr: remoteAddr,
			Status:     status,
			Detail:     reason,
		})
		_ = sendEnvelope(protocol.MsgAuthResponse, protocol.AuthResponse{
			Accepted: false,
			Reason:   reason,
		})
		return
	}

	cfg := n.authMgr.GetConfig()

	// Step 2: Interactive Host Approval check (skipped only if logging in via Permanent Unattended Password or self-test loopback)
	isSelfLoopback := auth.CleanID(authReq.ControllerID) == auth.CleanID(cfg.DeviceID)
	if cfg.RequireApproval && !usedPermPass && !isSelfLoopback {
		reqID := newSessionID()
		pending := &PendingApproval{
			RequestID:       reqID,
			ControllerID:    authReq.ControllerID,
			ControllerName:  authReq.ControllerName,
			RemoteAddr:      remoteAddr,
			Transport:       transport,
			E2EEFingerprint: secConn.Fingerprint(),
			ExpiresAt:       time.Now().Add(45 * time.Second).UnixMilli(),
			decisionCh:      make(chan bool, 1),
		}

		n.approvalsMu.Lock()
		n.approvals[reqID] = pending
		n.approvalsMu.Unlock()

		_ = sendEnvelope(protocol.MsgAuthPending, map[string]any{
			"message":          "รอเจ้าของเครื่องปลายทางกดปุ่ม 'อนุญาต (Accept)'...",
			"e2ee_fingerprint": secConn.Fingerprint(),
		})

		approved := false
		select {
		case decision := <-pending.decisionCh:
			approved = decision
		case <-time.After(45 * time.Second):
			approved = false
		}

		n.approvalsMu.Lock()
		delete(n.approvals, reqID)
		n.approvalsMu.Unlock()

		if !approved {
			n.authMgr.RecordAudit(auth.AuditRecord{
				Direction:  "incoming",
				PeerID:     authReq.ControllerID,
				PeerName:   authReq.ControllerName,
				RemoteAddr: remoteAddr,
				Status:     "rejected",
				Detail:     "Host operator declined or timed out approval",
			})
			_ = sendEnvelope(protocol.MsgAuthResponse, protocol.AuthResponse{
				Accepted: false,
				Reason:   "เจ้าของเครื่องปลายทางปฏิเสธคำขอเชื่อมต่อ หรือหมดเวลารอยืนยัน",
			})
			return
		}
	}

	sessionID := newSessionID()
	displays, capMode := n.captureEng.Displays()
	hwSpec := n.captureEng.HardwareProfile()
	hostInfo := protocol.HostStatus{
		DeviceID:    auth.CleanID(cfg.DeviceID),
		Hostname:    cfg.Alias,
		Version:     n.updateSvc.Meta().Version,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		LocalIPs:    auth.LocalIPv4Addresses(),
		ListenPort:  n.listenPort,
		Displays:    displays,
		CaptureMode: capMode,
		Hardware:    hwSpec,
	}

	err = sendEnvelope(protocol.MsgAuthResponse, protocol.AuthResponse{
		Accepted:        true,
		SessionID:       sessionID,
		Host:            hostInfo,
		Permissions:     cfg.Permissions,
		Encrypted:       true,
		E2EEFingerprint: secConn.Fingerprint(),
	})
	if err != nil {
		return
	}

	sessCtx, cancelSess := context.WithCancel(context.Background())
	defer cancelSess()

	active := &ActiveSession{
		SessionID:       sessionID,
		ControllerID:    authReq.ControllerID,
		ControllerName:  authReq.ControllerName,
		RemoteAddr:      remoteAddr,
		Transport:       transport,
		E2EEFingerprint: secConn.Fingerprint(),
		ConnectedAt:     time.Now().UnixMilli(),
		disconnectFn: func() {
			cancelSess()
			_ = secConn.Close()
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
		Detail:     fmt.Sprintf("E2EE [%s] via %s (%d FPS target)", secConn.Fingerprint(), transport, hwSpec.RecommendedFPS),
	})

	defer func() {
		n.sessionsMu.Lock()
		delete(n.sessions, sessionID)
		n.sessionsMu.Unlock()

		// Optional Auto-Rotate One-Time PIN after a PIN-authenticated session disconnects!
		if !usedPermPass && n.authMgr.GetConfig().AutoRotatePIN {
			n.authMgr.RotatePIN()
		}

		n.authMgr.RecordAudit(auth.AuditRecord{
			Direction:  "incoming",
			PeerID:     authReq.ControllerID,
			PeerName:   authReq.ControllerName,
			RemoteAddr: remoteAddr,
			Status:     "disconnected",
		})
	}()

	// Default FPS automatically adapts to Host hardware spec (60 FPS on capable machines, 30 FPS on lower-spec machines)
	defaultFPS := hwSpec.RecommendedFPS
	if defaultFPS <= 0 {
		defaultFPS = 30
	}
	maxAllowedFPS := hwSpec.MaxAllowedFPS
	if maxAllowedFPS <= 0 {
		maxAllowedFPS = 30
	}

	var streamCfgMu sync.RWMutex
	var resetDeltaFlag atomic.Bool
	streamCfg := protocol.ScreenConfig{
		DisplayIndex: 0,
		FPS:          defaultFPS,
		Quality:      70,
		MaxWidth:     1600,
		Paused:       false,
	}

	type encodeSlot struct {
		job    *capture.EncodeJob
		packet []byte
		err    error
		done   chan struct{}
	}

	numEncWorkers := runtime.NumCPU()
	if numEncWorkers > 3 {
		numEncWorkers = 3
	} else if numEncWorkers < 1 {
		numEncWorkers = 1
	}

	workerCh := make(chan *encodeSlot, numEncWorkers)
	sendQueue := make(chan *encodeSlot, numEncWorkers)

	// Stage 2: Parallel Multi-Core JPEG Encoder Workers
	for wIdx := 0; wIdx < numEncWorkers; wIdx++ {
		go func() {
			for {
				select {
				case <-sessCtx.Done():
					return
				case slot, ok := <-workerCh:
					if !ok || slot == nil {
						return
					}
					slot.packet, slot.err = slot.job.Encode()
					close(slot.done)
				}
			}
		}()
	}

	// Stage 3: Ordered Encrypted Network Sender (guarantees strict delta frame order & zero tearing)
	go func() {
		for {
			select {
			case <-sessCtx.Done():
				return
			case slot, ok := <-sendQueue:
				if !ok || slot == nil {
					return
				}
				select {
				case <-sessCtx.Done():
					return
				case <-slot.done:
				}
				if slot.err == nil && len(slot.packet) > 0 {
					if wErr := secConn.WriteMessage(websocket.BinaryMessage, slot.packet); wErr != nil {
						cancelSess()
						return
					}
				}
			}
		}
	}()

	// Stage 1: High-Precision 60/30 FPS Screen Capturer + Dirty-Region Delta Detector
	go func() {
		deltaTracker := capture.NewDeltaTracker()
		lastDisp := 0
		lastMaxW := 1600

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
			if fps <= 0 {
				fps = defaultFPS // 0 = Automatic based on Host Hardware Spec (60 or 30 FPS)
			}
			if fps > maxAllowedFPS {
				fps = maxAllowedFPS // Hardware protection cap: 60 if capable, 30 if low-spec
			}
			if fps < 1 {
				fps = 1
			}
			interval := time.Second / time.Duration(fps)

			if sc.Paused {
				time.Sleep(150 * time.Millisecond)
				continue
			}

			// Backpressure guard: if network send queue is full, wait briefly instead of building laggy queued frames
			if len(sendQueue) >= cap(sendQueue) {
				time.Sleep(4 * time.Millisecond)
				continue
			}

			start := time.Now()
			if resetDeltaFlag.Swap(false) || sc.DisplayIndex != lastDisp || sc.MaxWidth != lastMaxW {
				deltaTracker.Reset()
				lastDisp = sc.DisplayIndex
				lastMaxW = sc.MaxWidth
			}

			rawFrame, err := n.captureEng.CaptureRawRGBA(sc.DisplayIndex, sc.MaxWidth)
			if err == nil && rawFrame != nil {
				job := deltaTracker.PrepareJob(rawFrame, sc.Quality)
				if job != nil {
					slot := &encodeSlot{
						job:  job,
						done: make(chan struct{}),
					}
					select {
					case <-sessCtx.Done():
						return
					case sendQueue <- slot:
						select {
						case <-sessCtx.Done():
							return
						case workerCh <- slot:
						}
					}
				}
			}

			elapsed := time.Since(start)
			if elapsed < interval {
				time.Sleep(interval - elapsed)
			}
		}
	}()

	for {
		_, data, err := secConn.ReadMessage()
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
				resetDeltaFlag.Store(true)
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

// handleLocalControllerProxy runs strictly on 127.0.0.1 for the local user's UI, performing the X25519+AES-256-GCM E2EE
// handshake end-to-end with the remote Host (whether over LAN Direct or WAN Relay) so all network packets are encrypted!
func (n *Node) handleLocalControllerProxy(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("target"))
	modeHint := strings.TrimSpace(r.URL.Query().Get("mode")) // "auto", "lan", "wan"

	uiConn, err := localUIWSUpgrader.Upgrade(w, r, nil)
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
		cleanID := auth.CleanID(target)
		relayURL := strings.TrimSpace(n.authMgr.GetConfig().RelayURL)
		if modeHint != "wan" && len(cleanID) == 9 && relayURL != "" {
			wanWS := buildRelayEndpoint(toWebSocketURL(relayURL), "/relay/connect", map[string]string{"target_id": cleanID})
			remoteConn, _, err = dialer.Dial(wanWS, nil)
			routeLabel = "WAN Relay"
		}
		if err != nil {
			sendErr(fmt.Sprintf("ไม่สามารถเชื่อมต่อเครื่องปลายทาง (%s): %v", target, err))
			return
		}
	}

	// Buffer initial auth_request from local UI while performing X25519 E2EE handshake with the remote Host
	_ = uiConn.SetReadDeadline(time.Now().Add(10 * time.Second))
	firstMT, firstMsg, firstErr := uiConn.ReadMessage()
	_ = uiConn.SetReadDeadline(time.Time{})
	if firstErr != nil {
		_ = remoteConn.Close()
		_ = uiConn.Close()
		return
	}

	secRemote, err := crypto.HandshakeController(remoteConn)
	if err != nil {
		_ = remoteConn.Close()
		sendErr(err.Error())
		return
	}

	if err := secRemote.WriteMessage(firstMT, firstMsg); err != nil {
		_ = secRemote.Close()
		sendErr("ส่งข้อมูลยืนยันตัวตนแบบเข้ารหัสไม่สำเร็จ: " + err.Error())
		return
	}

	n.authMgr.RecordAudit(auth.AuditRecord{
		Direction:  "outgoing",
		PeerID:     target,
		PeerName:   target,
		RemoteAddr: remoteWSURL,
		Status:     "connected",
		Detail:     fmt.Sprintf("E2EE [%s] via %s", secRemote.Fingerprint(), routeLabel),
	})

	bridgeLocalUIToEncryptedRemote(uiConn, secRemote)
}

func (n *Node) resolveTargetWebSocket(target string, modeHint string) (wsURL string, route string, err error) {
	cfg := n.authMgr.GetConfig()
	cleanID := auth.CleanID(target)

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

	if modeHint == "wan" {
		if cfg.RelayURL == "" {
			return "", "", fmt.Errorf("ยังไม่ได้ตั้งค่า WAN Relay Server URL")
		}
		return buildRelayEndpoint(toWebSocketURL(cfg.RelayURL), "/relay/connect", map[string]string{"target_id": cleanID}), "WAN Relay", nil
	}

	if cleanID == auth.CleanID(cfg.DeviceID) {
		return fmt.Sprintf("ws://127.0.0.1:%d/ws/host", n.listenPort), "Local Loopback", nil
	}

	if peer, ok := n.lanDiscovery.Lookup(cleanID); ok && peer.Address != "" && peer.Port > 0 {
		addr := fmt.Sprintf("%s:%d", peer.Address, peer.Port)
		return "ws://" + addr + "/ws/host", "LAN Direct (" + addr + ")", nil
	}

	if cfg.RelayURL != "" {
		return buildRelayEndpoint(toWebSocketURL(cfg.RelayURL), "/relay/connect", map[string]string{"target_id": cleanID}), "WAN Relay", nil
	}

	return "", "", fmt.Errorf("ไม่พบเครื่อง %s ในวง LAN และยังไม่ได้เชื่อมต่อ WAN Relay Server", auth.FormatID(cleanID))
}

func bridgeLocalUIToEncryptedRemote(uiConn *websocket.Conn, secRemote *crypto.SecureConn) {
	var once sync.Once
	closeAll := func() {
		once.Do(func() {
			_ = uiConn.Close()
			_ = secRemote.Close()
		})
	}

	// Local UI -> Encrypted Remote Host
	go func() {
		defer closeAll()
		for {
			mt, msg, err := uiConn.ReadMessage()
			if err != nil {
				return
			}
			if err := secRemote.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	}()

	// Encrypted Remote Host -> Local UI
	defer closeAll()
	for {
		mt, msg, err := secRemote.ReadMessage()
		if err != nil {
			return
		}
		if err := uiConn.WriteMessage(mt, msg); err != nil {
			return
		}
	}
}

// REST API Handlers for Unified Application UI (Strictly Loopback 127.0.0.1 Protected)

func (n *Node) handleAPIStatus(w http.ResponseWriter, r *http.Request) {
	cfg := n.authMgr.GetConfig()
	displays, capMode := n.captureEng.Displays()

	n.sessionsMu.RLock()
	activeList := make([]*ActiveSession, 0, len(n.sessions))
	for _, s := range n.sessions {
		activeList = append(activeList, s)
	}
	n.sessionsMu.RUnlock()

	n.approvalsMu.RLock()
	pendingList := make([]*PendingApproval, 0, len(n.approvals))
	for _, p := range n.approvals {
		pendingList = append(pendingList, p)
	}
	n.approvalsMu.RUnlock()

	meta := n.updateSvc.Meta()
	writeJSON(w, map[string]any{
		"version":            meta.Version,
		"commit":             meta.Commit,
		"github_repo":        meta.Repo,
		"e2ee_protocol":      "X25519 + AES-256-GCM",
		"device_id":          auth.CleanID(cfg.DeviceID),
		"formatted_id":       auth.FormatID(cfg.DeviceID),
		"alias":              cfg.Alias,
		"session_pin":        cfg.SessionPIN,
		"has_permanent_pass": n.authMgr.HasPermanentPassword(),
		"require_approval":   cfg.RequireApproval,
		"auto_rotate_pin":    cfg.AutoRotatePIN,
		"relay_url":          cfg.RelayURL,
		"relay_connected":    n.relayOnline.Load(),
		"permissions":        cfg.Permissions,
		"os":                 runtime.GOOS,
		"arch":               runtime.GOARCH,
		"local_ips":          auth.LocalIPv4Addresses(),
		"listen_port":        n.listenPort,
		"displays":           displays,
		"capture_mode":       capMode,
		"active_sessions":    activeList,
		"pending_approvals":  pendingList,
		"audit_logs":         n.authMgr.GetAuditLogs(),
	})
}

func (n *Node) handleAPIApprovalRespond(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		RequestID string `json:"request_id"`
		Approve   bool   `json:"approve"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	n.approvalsMu.RLock()
	pending, ok := n.approvals[body.RequestID]
	n.approvalsMu.RUnlock()
	if ok {
		select {
		case pending.decisionCh <- body.Approve:
		default:
		}
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (n *Node) handleAPIPeers(w http.ResponseWriter, r *http.Request) {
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
		Alias           string              `json:"alias"`
		RelayURL        string              `json:"relay_url"`
		RequireApproval bool                `json:"require_approval"`
		AutoRotatePIN   bool                `json:"auto_rotate_pin"`
		Permissions     protocol.PermConfig `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	prevRelay := n.authMgr.GetConfig().RelayURL
	if err := n.authMgr.UpdateSettings(body.Alias, body.RelayURL, body.Permissions, body.RequireApproval, body.AutoRotatePIN); err != nil {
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

func buildRelayEndpoint(base string, path string, extraQuery map[string]string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Scheme == "" || u.Host == "" {
		raw := strings.TrimRight(base, "/") + path
		if len(extraQuery) > 0 {
			q := url.Values{}
			for k, v := range extraQuery {
				q.Set(k, v)
			}
			raw += "?" + q.Encode()
		}
		return raw
	}
	u.Path = strings.TrimRight(u.Path, "/") + path
	q := u.Query()
	for k, v := range extraQuery {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func newSessionID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
