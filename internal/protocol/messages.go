package protocol

import "time"

// MessageType defines all control and media messages exchanged between Controller and Host.
type MessageType string

const (
	// Authentication & Session Handshake
	MsgAuthRequest  MessageType = "auth_request"
	MsgAuthPending  MessageType = "auth_pending"
	MsgAuthResponse MessageType = "auth_response"
	MsgHostInfo     MessageType = "host_info"
	MsgPing         MessageType = "ping"
	MsgPong         MessageType = "pong"
	MsgDisconnect   MessageType = "disconnect"

	// Screen Streaming & View Control
	MsgScreenConfig MessageType = "screen_config"
	MsgScreenFrame  MessageType = "screen_frame"

	// Remote Input Events
	MsgMouseMove   MessageType = "mouse_move"
	MsgMouseButton MessageType = "mouse_button"
	MsgMouseScroll MessageType = "mouse_scroll"
	MsgKeyEvent    MessageType = "key_event"
	MsgClipboard   MessageType = "clipboard"

	// Remote Terminal
	MsgTermExec   MessageType = "term_exec"
	MsgTermOutput MessageType = "term_output"

	// File Transfer & Directory Browsing
	MsgFileListRequest  MessageType = "file_list_request"
	MsgFileListResponse MessageType = "file_list_response"
	MsgFileUpload       MessageType = "file_upload"
	MsgFileDownloadReq  MessageType = "file_download_req"
	MsgFileDownloadResp MessageType = "file_download_resp"

	// Chat / Support Overlay
	MsgChat MessageType = "chat"

	// Relay Signaling Messages
	MsgRelayRegister   MessageType = "relay_register"
	MsgRelayRegistered MessageType = "relay_registered"
	MsgRelayConnect    MessageType = "relay_connect"
	MsgRelayBridge     MessageType = "relay_bridge"
	MsgRelayError      MessageType = "relay_error"
)

// Envelope wraps JSON control messages over WebSocket.
type Envelope struct {
	Type      MessageType `json:"type"`
	SessionID string      `json:"session_id,omitempty"`
	Timestamp int64       `json:"ts"`
	Payload   any         `json:"payload,omitempty"`
}

// NewEnvelope creates a timestamped protocol envelope.
func NewEnvelope(t MessageType, payload any) Envelope {
	return Envelope{
		Type:      t,
		Timestamp: time.Now().UnixMilli(),
		Payload:   payload,
	}
}

// AuthRequest is sent by a Controller to authenticate with a Host.
type AuthRequest struct {
	TargetID       string `json:"target_id"`
	PIN            string `json:"pin"`
	ControllerName string `json:"controller_name"`
	ControllerID   string `json:"controller_id"`
}

// AuthResponse confirms or rejects a remote session.
type AuthResponse struct {
	Accepted        bool       `json:"accepted"`
	SessionID       string     `json:"session_id,omitempty"`
	Reason          string     `json:"reason,omitempty"`
	Host            HostStatus `json:"host,omitempty"`
	Permissions     PermConfig `json:"permissions"`
	Encrypted       bool       `json:"encrypted"`
	E2EEFingerprint string     `json:"e2ee_fingerprint,omitempty"`
}

// PermConfig defines what actions the remote controller is permitted to perform.
type PermConfig struct {
	AllowControl   bool `json:"allow_control"`
	AllowFiles     bool `json:"allow_files"`
	AllowTerminal  bool `json:"allow_terminal"`
	AllowClipboard bool `json:"allow_clipboard"`
}

// DisplayInfo describes one monitor on the host system.
type DisplayInfo struct {
	Index  int    `json:"index"`
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// HardwareSpec summarizes the remote Host's CPU, RAM, and benchmarked streaming capability.
type HardwareSpec struct {
	CPUModel         string  `json:"cpu_model"`
	CPUCores         int     `json:"cpu_cores"`
	TotalRAMGB       float64 `json:"total_ram_gb"`
	BenchmarkFrameMs float64 `json:"benchmark_frame_ms"`
	Capable60FPS     bool    `json:"capable_60fps"`
	RecommendedFPS   int     `json:"recommended_fps"` // 60 if hardware is strong enough, 30 otherwise
	MaxAllowedFPS    int     `json:"max_allowed_fps"` // 60 if capable, 30 if low-spec
	TierSummary      string  `json:"tier_summary"`
}

// HostStatus summarizes the host machine identity, hardware capability, and display layout.
type HostStatus struct {
	DeviceID    string        `json:"device_id"`
	Hostname    string        `json:"hostname"`
	Version     string        `json:"version,omitempty"`
	OS          string        `json:"os"`
	Arch        string        `json:"arch"`
	LocalIPs    []string      `json:"local_ips"`
	ListenPort  int           `json:"listen_port"`
	Displays    []DisplayInfo `json:"displays"`
	CaptureMode string        `json:"capture_mode"`
	Hardware    HardwareSpec  `json:"hardware"`
}

// ScreenConfig updates streaming quality, FPS, and active monitor.
type ScreenConfig struct {
	DisplayIndex int  `json:"display_index"`
	FPS          int  `json:"fps"`
	Quality      int  `json:"quality"` // JPEG quality 20-95
	MaxWidth     int  `json:"max_width"`
	Paused       bool `json:"paused"`
}

// ScreenFrame carries metadata when JSON framing is used; binary frames use a fast 13-byte header + JPEG payload.
type ScreenFrame struct {
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	DisplayIndex int    `json:"display_index"`
	Format       string `json:"format"`
	DataBase64   string `json:"data_base64,omitempty"`
}

// MouseMoveEvent uses normalized coordinates [0.0 .. 1.0] so scaling works cleanly across screen sizes.
type MouseMoveEvent struct {
	X            float64 `json:"x"`
	Y            float64 `json:"y"`
	DisplayIndex int     `json:"display_index"`
}

// MouseButtonEvent represents mouse press, release, or click.
type MouseButtonEvent struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Button string  `json:"button"` // "left", "right", "middle"
	Action string  `json:"action"` // "down", "up", "click", "dblclick"
}

// MouseScrollEvent represents wheel scrolling.
type MouseScrollEvent struct {
	DeltaX int `json:"delta_x"`
	DeltaY int `json:"delta_y"`
}

// KeyEvent represents a keyboard press or text input.
type KeyEvent struct {
	Key       string   `json:"key"`
	Code      string   `json:"code"`
	Action    string   `json:"action"` // "down", "up", "press", "text"
	Modifiers []string `json:"modifiers,omitempty"`
}

// TermExecRequest runs a shell command on the host when permitted.
type TermExecRequest struct {
	Command string `json:"command"`
	Cwd     string `json:"cwd,omitempty"`
}

// TermOutputResponse returns command output to the controller.
type TermOutputResponse struct {
	Command  string `json:"command"`
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
	Cwd      string `json:"cwd"`
}

// FileEntry describes a file or folder in the remote file manager.
type FileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"is_dir"`
	ModTime int64  `json:"mod_time"`
}

// FileListRequest asks for directory contents on the remote machine.
type FileListRequest struct {
	Path string `json:"path"`
}

// FileListResponse returns directory contents.
type FileListResponse struct {
	Path    string      `json:"path"`
	Entries []FileEntry `json:"entries"`
	Error   string      `json:"error,omitempty"`
}

// FileTransferPayload transfers a file (chunked or whole up to limit) with integrity verification.
type FileTransferPayload struct {
	TargetDir  string `json:"target_dir,omitempty"`
	FilePath   string `json:"file_path,omitempty"`
	FileName   string `json:"file_name"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256,omitempty"`
	DataBase64 string `json:"data_base64"`
	Error      string `json:"error,omitempty"`
}

// ChatMessage exchanges instant text messages between Controller and Host operator.
type ChatMessage struct {
	Sender string `json:"sender"`
	Text   string `json:"text"`
}

// PeerBeacon is broadcast on the LAN via UDP and reported by Relay servers for peer discovery.
type PeerBeacon struct {
	DeviceID   string   `json:"device_id"`
	Hostname   string   `json:"hostname"`
	OS         string   `json:"os"`
	Arch       string   `json:"arch"`
	Address    string   `json:"address"`
	Port       int      `json:"port"`
	Source     string   `json:"source"` // "lan" or "wan"
	LastSeenMs int64    `json:"last_seen_ms"`
	LocalIPs   []string `json:"local_ips,omitempty"`
}
