package relay

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/protocol"
	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 64 * 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

type registeredHost struct {
	info      protocol.PeerBeacon
	ctrlConn  *websocket.Conn
	writeMu   sync.Mutex
	connected time.Time
}

type pendingTunnel struct {
	controllerConn *websocket.Conn
	readyCh        chan *websocket.Conn
	createdAt      time.Time
}

// Server provides WAN device registration, peer lookup, and zero-config WebSocket tunnel bridging across NAT/firewalls.
type Server struct {
	mu        sync.RWMutex
	authToken string
	hosts     map[string]*registeredHost
	tunnels   map[string]*pendingTunnel
}

// NewServer initializes a new WAN Signaling & Relay server.
func NewServer() *Server {
	s := &Server{
		hosts:   make(map[string]*registeredHost),
		tunnels: make(map[string]*pendingTunnel),
	}
	go s.cleanupExpiredTunnels()
	return s
}

// SetAuthToken configures an optional shared access token required on all relay endpoints (X-Relay-Token header or ?auth= query).
func (s *Server) SetAuthToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authToken = strings.TrimSpace(token)
}

func (s *Server) authorizeRequest(r *http.Request) bool {
	s.mu.RLock()
	expected := s.authToken
	s.mu.RUnlock()
	if expected == "" {
		return true
	}
	cand := strings.TrimSpace(r.Header.Get("X-Relay-Token"))
	if cand == "" {
		cand = strings.TrimSpace(r.URL.Query().Get("auth"))
	}
	if cand == "" {
		cand = strings.TrimSpace(r.URL.Query().Get("relay_token"))
	}
	return len(cand) == len(expected) && subtle.ConstantTimeCompare([]byte(cand), []byte(expected)) == 1
}

func (s *Server) cleanupExpiredTunnels() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now()
		s.mu.Lock()
		for token, t := range s.tunnels {
			if now.Sub(t.createdAt) > 20*time.Second {
				delete(s.tunnels, token)
				close(t.readyCh)
			}
		}
		s.mu.Unlock()
	}
}

// RegisterRoutes attaches Relay endpoints onto an HTTP ServeMux (can run standalone or embedded inside ai-remote).
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/relay/register", s.handleHostRegister)
	mux.HandleFunc("/relay/tunnel", s.handleHostTunnel)
	mux.HandleFunc("/relay/connect", s.handleControllerConnect)
	mux.HandleFunc("/relay/peers", s.handleListPeers)
}

// OnlinePeers returns a list of hosts currently registered on this relay server (with internal LocalIPs stripped).
func (s *Server) OnlinePeers(excludeID string) []protocol.PeerBeacon {
	cleanExclude := auth.CleanID(excludeID)
	s.mu.RLock()
	defer s.mu.RUnlock()

	list := make([]protocol.PeerBeacon, 0, len(s.hosts))
	for id, h := range s.hosts {
		if id == cleanExclude {
			continue
		}
		p := h.info
		p.Source = "wan"
		p.LocalIPs = nil // Do not leak internal LAN IP topology over WAN peer listing
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Hostname < list[j].Hostname
	})
	return list
}

func (s *Server) handleListPeers(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(r) {
		http.Error(w, "401 Unauthorized: Invalid or missing relay token", http.StatusUnauthorized)
		return
	}
	exclude := r.URL.Query().Get("exclude")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"peers": s.OnlinePeers(exclude),
	})
}

func (s *Server) handleHostRegister(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(r) {
		http.Error(w, "401 Unauthorized: Invalid or missing relay token", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	_, msgBytes, err := conn.ReadMessage()
	if err != nil {
		_ = conn.Close()
		return
	}

	var env protocol.Envelope
	if err := json.Unmarshal(msgBytes, &env); err != nil || env.Type != protocol.MsgRelayRegister {
		_ = conn.Close()
		return
	}

	rawPayload, _ := json.Marshal(env.Payload)
	var beacon protocol.PeerBeacon
	if err := json.Unmarshal(rawPayload, &beacon); err != nil {
		_ = conn.Close()
		return
	}

	deviceID := auth.CleanID(beacon.DeviceID)
	if len(deviceID) != 9 {
		_ = conn.Close()
		return
	}
	beacon.DeviceID = deviceID
	beacon.Source = "wan"
	beacon.LastSeenMs = time.Now().UnixMilli()

	hostEntry := &registeredHost{
		info:      beacon,
		ctrlConn:  conn,
		connected: time.Now(),
	}

	s.mu.Lock()
	if prev, exists := s.hosts[deviceID]; exists && prev.ctrlConn != conn {
		_ = prev.ctrlConn.Close()
	}
	s.hosts[deviceID] = hostEntry
	s.mu.Unlock()

	ack, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgRelayRegistered, map[string]any{
		"device_id": deviceID,
		"status":    "online",
	}))
	hostEntry.writeMu.Lock()
	_ = conn.WriteMessage(websocket.TextMessage, ack)
	hostEntry.writeMu.Unlock()

	// Keep reading heartbeats until the host disconnects
	defer func() {
		s.mu.Lock()
		if curr, ok := s.hosts[deviceID]; ok && curr == hostEntry {
			delete(s.hosts, deviceID)
		}
		s.mu.Unlock()
		_ = conn.Close()
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var hb protocol.Envelope
		if json.Unmarshal(data, &hb) == nil && hb.Type == protocol.MsgPing {
			s.mu.Lock()
			if curr, ok := s.hosts[deviceID]; ok {
				curr.info.LastSeenMs = time.Now().UnixMilli()
			}
			s.mu.Unlock()
			pong, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgPong, nil))
			hostEntry.writeMu.Lock()
			_ = conn.WriteMessage(websocket.TextMessage, pong)
			hostEntry.writeMu.Unlock()
		}
	}
}

func (s *Server) handleControllerConnect(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(r) {
		http.Error(w, "401 Unauthorized: Invalid or missing relay token", http.StatusUnauthorized)
		return
	}
	targetID := auth.CleanID(r.URL.Query().Get("target_id"))
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	s.mu.RLock()
	hostEntry, ok := s.hosts[targetID]
	s.mu.RUnlock()

	if !ok {
		errMsg, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgRelayError, map[string]string{
			"error": "ไม่พบเครื่องปลายทาง (" + auth.FormatID(targetID) + ") ออนไลน์บน Relay Server",
		}))
		_ = conn.WriteMessage(websocket.TextMessage, errMsg)
		_ = conn.Close()
		return
	}

	token := randomToken(16)
	pt := &pendingTunnel{
		controllerConn: conn,
		readyCh:        make(chan *websocket.Conn, 1),
		createdAt:      time.Now(),
	}

	s.mu.Lock()
	s.tunnels[token] = pt
	s.mu.Unlock()

	bridgeReq, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgRelayBridge, map[string]string{
		"token":     token,
		"target_id": targetID,
	}))

	hostEntry.writeMu.Lock()
	err = hostEntry.ctrlConn.WriteMessage(websocket.TextMessage, bridgeReq)
	hostEntry.writeMu.Unlock()
	if err != nil {
		s.mu.Lock()
		delete(s.tunnels, token)
		s.mu.Unlock()
		_ = conn.Close()
		return
	}

	select {
	case hostTunnelConn, ok := <-pt.readyCh:
		if !ok || hostTunnelConn == nil {
			errMsg, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgRelayError, map[string]string{
				"error": "หมดเวลารอเครื่องปลายทางเปิดช่องสัญญาณ Relay",
			}))
			_ = conn.WriteMessage(websocket.TextMessage, errMsg)
			_ = conn.Close()
			return
		}
		bridgeWebSockets(conn, hostTunnelConn)
	case <-time.After(15 * time.Second):
		s.mu.Lock()
		delete(s.tunnels, token)
		s.mu.Unlock()
		errMsg, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgRelayError, map[string]string{
			"error": "การเชื่อมต่อข้ามเครือข่ายหมดเวลา (Timeout)",
		}))
		_ = conn.WriteMessage(websocket.TextMessage, errMsg)
		_ = conn.Close()
	}
}

func (s *Server) handleHostTunnel(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeRequest(r) {
		http.Error(w, "401 Unauthorized: Invalid or missing relay token", http.StatusUnauthorized)
		return
	}
	token := r.URL.Query().Get("token")
	if token == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	pt, ok := s.tunnels[token]
	if ok {
		delete(s.tunnels, token)
	}
	s.mu.Unlock()

	if !ok {
		http.Error(w, "expired or invalid token", http.StatusNotFound)
		return
	}

	hostConn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		close(pt.readyCh)
		return
	}
	pt.readyCh <- hostConn
}

func bridgeWebSockets(a, b *websocket.Conn) {
	var once sync.Once
	closeBoth := func() {
		once.Do(func() {
			_ = a.Close()
			_ = b.Close()
		})
	}

	pump := func(src, dst *websocket.Conn) {
		defer closeBoth()
		for {
			msgType, data, err := src.ReadMessage()
			if err != nil {
				return
			}
			if err := dst.WriteMessage(msgType, data); err != nil {
				return
			}
		}
	}

	go pump(a, b)
	pump(b, a)
}

func randomToken(byteLen int) string {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		log.Printf("rand error: %v", err)
	}
	return hex.EncodeToString(b)
}
