package agent_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goilza121/AI-remote/internal/agent"
	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/protocol"
	"github.com/goilza121/AI-remote/internal/relay"
	"github.com/gorilla/websocket"
)

func TestEndToEnd_LANAndWANRelaySession(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Spin up standalone WAN Relay Server
	relayMux := http.NewServeMux()
	relaySrv := relay.NewServer()
	relaySrv.RegisterRoutes(relayMux)
	wanHTTP := httptest.NewServer(relayMux)
	defer wanHTTP.Close()
	wanWSURL := "ws" + strings.TrimPrefix(wanHTTP.URL, "http")

	// 2. Spin up Machine A (Host to be remotely controlled) registered to WAN Relay
	dirA := t.TempDir()
	authA, err := auth.LoadOrCreate(dirA, wanWSURL)
	if err != nil {
		t.Fatalf("authA init: %v", err)
	}
	nodeA := agent.NewNode(authA, 17081, 0, true)
	nodeA.Start(ctx)
	muxA := http.NewServeMux()
	nodeA.RegisterRoutes(muxA)
	srvA := httptest.NewServer(muxA)
	defer srvA.Close()

	// 3. Spin up Machine B (Controller) also configured with WAN Relay
	dirB := t.TempDir()
	authB, err := auth.LoadOrCreate(dirB, wanWSURL)
	if err != nil {
		t.Fatalf("authB init: %v", err)
	}
	nodeB := agent.NewNode(authB, 17082, 0, true)
	nodeB.Start(ctx)
	muxB := http.NewServeMux()
	nodeB.RegisterRoutes(muxB)
	srvB := httptest.NewServer(muxB)
	defer srvB.Close()

	// Wait until Machine A is online on the WAN Relay Server
	deadline := time.Now().Add(5 * time.Second)
	hostAFound := false
	for time.Now().Before(deadline) {
		peers := relaySrv.OnlinePeers("")
		for _, p := range peers {
			if p.DeviceID == auth.CleanID(authA.GetConfig().DeviceID) {
				hostAFound = true
				break
			}
		}
		if hostAFound {
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !hostAFound {
		t.Fatalf("Machine A did not register with WAN Relay Server within timeout")
	}

	// 4. Connect from Machine B's unified Controller Proxy to Machine A's 9-digit ID over WAN Relay!
	ctrlWSURL := "ws" + strings.TrimPrefix(srvB.URL, "http") +
		"/ws/controller?target=" + auth.CleanID(authA.GetConfig().DeviceID) + "&mode=wan"

	conn, _, err := websocket.DefaultDialer.Dial(ctrlWSURL, nil)
	if err != nil {
		t.Fatalf("controller dial via WAN relay failed: %v", err)
	}
	defer conn.Close()

	// Authenticate with Machine A's 6-digit One-Time PIN
	authReq, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgAuthRequest, protocol.AuthRequest{
		TargetID:       authA.GetConfig().DeviceID,
		PIN:            authA.GetConfig().SessionPIN,
		ControllerName: "TestController-B",
		ControllerID:   authB.GetConfig().DeviceID,
	}))
	if err := conn.WriteMessage(websocket.TextMessage, authReq); err != nil {
		t.Fatalf("write auth_request: %v", err)
	}

	// Verify Auth Accepted + Binary JPEG Screen Frame received + File Upload works
	gotAuth := false
	gotBinaryFrame := false
	gotFileUploadAck := false

	uploadDir := t.TempDir()
	testContent := []byte("hello from AI-remote controller over WAN relay")

	_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
	for !(gotAuth && gotBinaryFrame && gotFileUploadAck) {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read loop error (auth=%v frame=%v upload=%v): %v", gotAuth, gotBinaryFrame, gotFileUploadAck, err)
		}

		if mt == websocket.BinaryMessage {
			if len(data) > 100 && data[0] == 0xA1 {
				gotBinaryFrame = true
			}
			continue
		}

		var env protocol.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			continue
		}
		switch env.Type {
		case protocol.MsgAuthResponse:
			rawP, _ := json.Marshal(env.Payload)
			var ar protocol.AuthResponse
			_ = json.Unmarshal(rawP, &ar)
			if !ar.Accepted {
				t.Fatalf("expected auth accepted, got rejected: %s", ar.Reason)
			}
			gotAuth = true

			// Send simulated mouse click, key press, and file upload
			clickMsg, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgMouseButton, protocol.MouseButtonEvent{
				X: 0.55, Y: 0.45, Button: "left", Action: "down",
			}))
			_ = conn.WriteMessage(websocket.TextMessage, clickMsg)

			upMsg, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgFileUpload, protocol.FileTransferPayload{
				TargetDir:  uploadDir,
				FileName:   "remote-note.txt",
				Size:       int64(len(testContent)),
				DataBase64: base64.StdEncoding.EncodeToString(testContent),
			}))
			_ = conn.WriteMessage(websocket.TextMessage, upMsg)

		case protocol.MsgFileUpload:
			gotFileUploadAck = true
		}
	}

	// Confirm uploaded file exists on Host A
	savedBytes, err := os.ReadFile(filepath.Join(uploadDir, "remote-note.txt"))
	if err != nil {
		t.Fatalf("uploaded file missing on host: %v", err)
	}
	if string(savedBytes) != string(testContent) {
		t.Fatalf("uploaded file content mismatch: %q", string(savedBytes))
	}
}
