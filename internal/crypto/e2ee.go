package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	handshakeTypeHello = "e2ee_hello"
	e2eeMagicByte      = 0xE2
)

type helloPacket struct {
	Type      string `json:"type"`
	PublicKey string `json:"pub_key"`
	Nonce     string `json:"nonce"`
}

// SecureConn wraps a *websocket.Conn with mandatory End-to-End Encryption (X25519 ECDH + HKDF-SHA256 + AES-256-GCM).
// Even when traffic traverses an untrusted WAN Relay server or open LAN Wi-Fi, neither the Relay nor a network sniffer
// can read or forge screen frames, keystrokes, file transfers, or authentication PINs.
type SecureConn struct {
	raw         *websocket.Conn
	writeMu     sync.Mutex
	sendAEAD    cipher.AEAD
	recvAEAD    cipher.AEAD
	sendCounter atomic.Uint64
	lastRecvSeq uint64
	hasRecvSeq  bool
	fingerprint string
}

// HandshakeHost performs an X25519 key exchange as the Host side over an established WebSocket.
func HandshakeHost(conn *websocket.Conn) (*SecureConn, error) {
	return performHandshake(conn, false)
}

// HandshakeController performs an X25519 key exchange as the Controller side over an established WebSocket.
func HandshakeController(conn *websocket.Conn) (*SecureConn, error) {
	return performHandshake(conn, true)
}

func performHandshake(conn *websocket.Conn, isController bool) (*SecureConn, error) {
	curve := ecdh.X25519()
	priv, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate X25519 key: %w", err)
	}
	localNonce := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, localNonce); err != nil {
		return nil, fmt.Errorf("generate nonce: %w", err)
	}

	myHello := helloPacket{
		Type:      handshakeTypeHello,
		PublicKey: base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()),
		Nonce:     base64.StdEncoding.EncodeToString(localNonce),
	}
	helloBytes, err := json.Marshal(myHello)
	if err != nil {
		return nil, err
	}

	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, helloBytes); err != nil {
		return nil, fmt.Errorf("send E2EE hello: %w", err)
	}
	_ = conn.SetWriteDeadline(time.Time{})

	_ = conn.SetReadDeadline(time.Now().Add(12 * time.Second))
	mt, peerBytes, err := conn.ReadMessage()
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return nil, fmt.Errorf("read E2EE hello: %w", err)
	}

	// If WAN Relay returned a plaintext JSON relay_error before reaching the Host, surface that error cleanly.
	if mt == websocket.TextMessage {
		var maybeErr struct {
			Type    string `json:"type"`
			Payload struct {
				Error string `json:"error"`
			} `json:"payload"`
		}
		if json.Unmarshal(peerBytes, &maybeErr) == nil && maybeErr.Type == "relay_error" {
			return nil, fmt.Errorf("%s", maybeErr.Payload.Error)
		}
	}

	var peerHello helloPacket
	if err := json.Unmarshal(peerBytes, &peerHello); err != nil || peerHello.Type != handshakeTypeHello {
		return nil, fmt.Errorf("invalid E2EE handshake response from peer")
	}

	peerPubRaw, err := base64.StdEncoding.DecodeString(peerHello.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("decode peer public key: %w", err)
	}
	peerNonce, err := base64.StdEncoding.DecodeString(peerHello.Nonce)
	if err != nil || len(peerNonce) != 16 {
		return nil, fmt.Errorf("invalid peer nonce")
	}

	peerPub, err := curve.NewPublicKey(peerPubRaw)
	if err != nil {
		return nil, fmt.Errorf("invalid peer X25519 key: %w", err)
	}

	sharedSecret, err := priv.ECDH(peerPub)
	if err != nil {
		return nil, fmt.Errorf("ECDH derive failed: %w", err)
	}

	// Directional key derivation via HKDF-style HMAC-SHA256 so Controller->Host and Host->Controller use distinct AES-256 keys
	var ctrlNonce, hostNonce []byte
	var ctrlPub, hostPub []byte
	if isController {
		ctrlNonce, hostNonce = localNonce, peerNonce
		ctrlPub, hostPub = priv.PublicKey().Bytes(), peerPubRaw
	} else {
		ctrlNonce, hostNonce = peerNonce, localNonce
		ctrlPub, hostPub = peerPubRaw, priv.PublicKey().Bytes()
	}

	transcript := append([]byte("AI-REMOTE-E2EE-V1|"), ctrlPub...)
	transcript = append(transcript, hostPub...)
	transcript = append(transcript, ctrlNonce...)
	transcript = append(transcript, hostNonce...)

	prk := hmacSHA256(transcript, sharedSecret)
	ctrlToHostKey := hmacSHA256(prk, []byte("c2h-aes256gcm"))
	hostToCtrlKey := hmacSHA256(prk, []byte("h2c-aes256gcm"))
	fpHash := hmacSHA256(prk, []byte("session-fingerprint"))
	fp := fmt.Sprintf("%02X%02X-%02X%02X-%02X%02X", fpHash[0], fpHash[1], fpHash[2], fpHash[3], fpHash[4], fpHash[5])

	var sendKey, recvKey []byte
	if isController {
		sendKey, recvKey = ctrlToHostKey, hostToCtrlKey
	} else {
		sendKey, recvKey = hostToCtrlKey, ctrlToHostKey
	}

	sendAEAD, err := newAES256GCM(sendKey)
	if err != nil {
		return nil, err
	}
	recvAEAD, err := newAES256GCM(recvKey)
	if err != nil {
		return nil, err
	}

	return &SecureConn{
		raw:         conn,
		sendAEAD:    sendAEAD,
		recvAEAD:    recvAEAD,
		fingerprint: fp,
	}, nil
}

func newAES256GCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key[:32])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

// Fingerprint returns the human-verifiable 12-hex-character E2EE session key fingerprint (e.g. "A4F9-12C0-883E").
func (sc *SecureConn) Fingerprint() string {
	return sc.fingerprint
}

// WriteMessage encrypts and authenticates payload using AES-256-GCM with a monotonic sequence nonce (anti-replay).
// Wire format: [0xE2][origMsgType:1][seq:8][ciphertext+16B GCM tag]
func (sc *SecureConn) WriteMessage(messageType int, payload []byte) error {
	seq := sc.sendCounter.Add(1)

	var nonce [12]byte
	nonce[0] = 'A'
	nonce[1] = 'I'
	nonce[2] = 'R'
	nonce[3] = byte(messageType)
	binary.BigEndian.PutUint64(nonce[4:12], seq)

	aad := make([]byte, 10)
	aad[0] = e2eeMagicByte
	aad[1] = byte(messageType)
	binary.BigEndian.PutUint64(aad[2:10], seq)

	frame := make([]byte, 10, 10+len(payload)+sc.sendAEAD.Overhead())
	copy(frame[:10], aad)
	encrypted := sc.sendAEAD.Seal(frame[10:10], nonce[:], payload, aad)
	fullPacket := frame[:10+len(encrypted)]

	sc.writeMu.Lock()
	defer sc.writeMu.Unlock()
	return sc.raw.WriteMessage(websocket.BinaryMessage, fullPacket)
}

// ReadMessage reads an encrypted WebSocket frame, verifies anti-replay sequence order, and decrypts AES-256-GCM.
func (sc *SecureConn) ReadMessage() (int, []byte, error) {
	_, packet, err := sc.raw.ReadMessage()
	if err != nil {
		return 0, nil, err
	}
	if len(packet) < 10+sc.recvAEAD.Overhead() || packet[0] != e2eeMagicByte {
		return 0, nil, fmt.Errorf("rejected unencrypted or malformed E2EE packet")
	}

	origType := int(packet[1])
	seq := binary.BigEndian.Uint64(packet[2:10])
	if sc.hasRecvSeq && seq <= sc.lastRecvSeq {
		return 0, nil, fmt.Errorf("replay attack detected: sequence %d <= %d", seq, sc.lastRecvSeq)
	}

	var nonce [12]byte
	nonce[0] = 'A'
	nonce[1] = 'I'
	nonce[2] = 'R'
	nonce[3] = byte(origType)
	binary.BigEndian.PutUint64(nonce[4:12], seq)

	plaintext, err := sc.recvAEAD.Open(nil, nonce[:], packet[10:], packet[:10])
	if err != nil {
		return 0, nil, fmt.Errorf("E2EE AES-256-GCM authentication failed: %w", err)
	}

	sc.lastRecvSeq = seq
	sc.hasRecvSeq = true
	return origType, plaintext, nil
}

// SetReadDeadline proxies deadline control to the underlying WebSocket.
func (sc *SecureConn) SetReadDeadline(t time.Time) error {
	return sc.raw.SetReadDeadline(t)
}

// Close closes the underlying WebSocket connection.
func (sc *SecureConn) Close() error {
	return sc.raw.Close()
}
