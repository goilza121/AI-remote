package gui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/crypto"
	"github.com/goilza121/AI-remote/internal/protocol"
	"github.com/gorilla/websocket"
)

// remoteScreenWidget renders live decoded JPEG frames directly onto Fyne's OpenGL canvas
// and captures hover, left/right mouse buttons, wheel scroll, and keyboard input natively.
type remoteScreenWidget struct {
	widget.BaseWidget
	img          *canvas.Image
	onMouseMove  func(normX, normY float64)
	onMouseBtn   func(normX, normY float64, btn, action string)
	onScroll     func(dx, dy int)
	onKey        func(keyName string, action string)
	onFocusClick func()
	lastMove     time.Time
}

var (
	_ desktop.Hoverable = (*remoteScreenWidget)(nil)
	_ desktop.Mouseable = (*remoteScreenWidget)(nil)
	_ fyne.Focusable    = (*remoteScreenWidget)(nil)
	_ fyne.Scrollable   = (*remoteScreenWidget)(nil)
	_ fyne.Tappable     = (*remoteScreenWidget)(nil)
	_ fyne.SecondaryTappable = (*remoteScreenWidget)(nil)
)

func newRemoteScreenWidget() *remoteScreenWidget {
	placeholder := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	cImg := canvas.NewImageFromImage(placeholder)
	cImg.FillMode = canvas.ImageFillContain
	cImg.ScaleMode = canvas.ImageScaleFastest

	w := &remoteScreenWidget{img: cImg}
	w.ExtendBaseWidget(w)
	return w
}

func (w *remoteScreenWidget) CreateRenderer() fyne.WidgetRenderer {
	bg := canvas.NewRectangle(color.NRGBA{R: 7, G: 10, B: 15, A: 255})
	return widget.NewSimpleRenderer(container.NewStack(bg, w.img))
}

func (w *remoteScreenWidget) SetFrame(decoded image.Image) {
	w.img.Image = decoded
	w.img.Refresh()
}

func (w *remoteScreenWidget) normCoords(pos fyne.Position) (float64, float64) {
	sz := w.Size()
	if sz.Width <= 0 || sz.Height <= 0 {
		return 0.5, 0.5
	}
	imgBounds := image.Rect(0, 0, 1280, 720)
	if w.img.Image != nil {
		imgBounds = w.img.Image.Bounds()
	}
	iw := float32(imgBounds.Dx())
	ih := float32(imgBounds.Dy())
	if iw <= 0 || ih <= 0 {
		return 0.5, 0.5
	}

	// Account for ImageFillContain letterbox/pillarbox margins so clicks land pixel-accurately!
	scale := sz.Width / iw
	if sz.Height/ih < scale {
		scale = sz.Height / ih
	}
	drawW := iw * scale
	drawH := ih * scale
	offX := (sz.Width - drawW) / 2
	offY := (sz.Height - drawH) / 2

	nx := float64((pos.X - offX) / drawW)
	ny := float64((pos.Y - offY) / drawH)
	if nx < 0 {
		nx = 0
	} else if nx > 1 {
		nx = 1
	}
	if ny < 0 {
		ny = 0
	} else if ny > 1 {
		ny = 1
	}
	return nx, ny
}

func (w *remoteScreenWidget) MouseIn(*desktop.MouseEvent) {}
func (w *remoteScreenWidget) MouseOut()                   {}

func (w *remoteScreenWidget) MouseMoved(ev *desktop.MouseEvent) {
	if time.Since(w.lastMove) < 28*time.Millisecond {
		return
	}
	w.lastMove = time.Now()
	if w.onMouseMove != nil {
		nx, ny := w.normCoords(ev.Position)
		w.onMouseMove(nx, ny)
	}
}

func (w *remoteScreenWidget) MouseDown(ev *desktop.MouseEvent) {
	if w.onFocusClick != nil {
		w.onFocusClick()
	}
	if w.onMouseBtn != nil {
		nx, ny := w.normCoords(ev.Position)
		w.onMouseBtn(nx, ny, mapFyneBtn(ev.Button), "down")
	}
}

func (w *remoteScreenWidget) MouseUp(ev *desktop.MouseEvent) {
	if w.onMouseBtn != nil {
		nx, ny := w.normCoords(ev.Position)
		w.onMouseBtn(nx, ny, mapFyneBtn(ev.Button), "up")
	}
}

func (w *remoteScreenWidget) Tapped(ev *fyne.PointEvent) {
	if w.onFocusClick != nil {
		w.onFocusClick()
	}
}

func (w *remoteScreenWidget) TappedSecondary(ev *fyne.PointEvent) {
	if w.onFocusClick != nil {
		w.onFocusClick()
	}
	if w.onMouseBtn != nil {
		nx, ny := w.normCoords(ev.Position)
		w.onMouseBtn(nx, ny, "right", "click")
	}
}

func (w *remoteScreenWidget) Scrolled(ev *fyne.ScrollEvent) {
	if w.onScroll != nil {
		dx, dy := 0, 0
		if ev.Scrolled.DY < 0 {
			dy = 1
		} else if ev.Scrolled.DY > 0 {
			dy = -1
		}
		w.onScroll(dx, dy)
	}
}

func (w *remoteScreenWidget) FocusGained() {}
func (w *remoteScreenWidget) FocusLost()   {}

func (w *remoteScreenWidget) TypedRune(r rune) {
	if w.onKey != nil {
		w.onKey(string(r), "down")
	}
}

func (w *remoteScreenWidget) TypedKey(ev *fyne.KeyEvent) {
	if w.onKey == nil {
		return
	}
	mapped := mapFyneKey(ev.Name)
	if mapped != "" {
		w.onKey(mapped, "down")
	}
}

func mapFyneBtn(b desktop.MouseButton) string {
	switch b {
	case desktop.MouseButtonSecondary:
		return "right"
	case desktop.MouseButtonTertiary:
		return "middle"
	default:
		return "left"
	}
}

func mapFyneKey(k fyne.KeyName) string {
	switch k {
	case fyne.KeyReturn, fyne.KeyEnter:
		return "Enter"
	case fyne.KeyBackspace:
		return "Backspace"
	case fyne.KeyTab:
		return "Tab"
	case fyne.KeyEscape:
		return "Escape"
	case fyne.KeyUp:
		return "ArrowUp"
	case fyne.KeyDown:
		return "ArrowDown"
	case fyne.KeyLeft:
		return "ArrowLeft"
	case fyne.KeyRight:
		return "ArrowRight"
	case fyne.KeyDelete:
		return "Delete"
	case fyne.KeyHome:
		return "Home"
	case fyne.KeyEnd:
		return "End"
	case fyne.KeyPageUp:
		return "PageUp"
	case fyne.KeyPageDown:
		return "PageDown"
	default:
		return ""
	}
}

// RemoteSessionWindow opens a dedicated AnyDesk-style Native Remote Desktop window for an active E2EE session.
type RemoteSessionWindow struct {
	fyneApp       fyne.App
	win           fyne.Window
	secConn       *crypto.SecureConn
	authResp      protocol.AuthResponse
	routeLabel    string
	myAlias       string
	closed        atomic.Bool
	displayIdx    int

	screenWidget  *remoteScreenWidget
	telemetryLbl  *widget.Label
	framesCount   atomic.Int64

	// Drawer / Utility state
	drawerBox     *fyne.Container
	currentDir    string
	filePathEntry *widget.Entry
	fileEntries   []protocol.FileEntry
	fileListW     *widget.List
	fileStatusLbl *widget.Label

	termOutput    *widget.Entry
	termCwd       string
	chatOutput    *widget.Entry
	mu            sync.Mutex
}

func openRemoteSessionWindow(fyneApp fyne.App, secConn *crypto.SecureConn, authResp protocol.AuthResponse, routeLabel string, myAlias string) *RemoteSessionWindow {
	hostVer := authResp.Host.Version
	if hostVer == "" {
		hostVer = "0.3.0-old"
	}
	title := fmt.Sprintf("AI-Remote — %s (%s) [Host v%s]  |  E2EE %s  [%s]",
		authResp.Host.Hostname,
		auth.FormatID(authResp.Host.DeviceID),
		hostVer,
		authResp.E2EEFingerprint,
		routeLabel,
	)
	win := fyneApp.NewWindow(title)
	win.SetIcon(AppIcon())
	win.Resize(fyne.NewSize(1220, 780))

	sw := &RemoteSessionWindow{
		fyneApp:    fyneApp,
		win:        win,
		secConn:    secConn,
		authResp:   authResp,
		routeLabel: routeLabel,
		myAlias:    myAlias,
	}
	sw.buildUI()
	go sw.readLoop()
	go sw.telemetryLoop()

	win.SetOnClosed(func() {
		sw.closeSession()
	})
	win.Show()
	win.Canvas().Focus(sw.screenWidget)
	return sw
}

func (sw *RemoteSessionWindow) sendEnvelope(t protocol.MessageType, payload any) {
	if sw.closed.Load() {
		return
	}
	raw, err := json.Marshal(protocol.NewEnvelope(t, payload))
	if err != nil {
		return
	}
	_ = sw.secConn.WriteMessage(websocket.TextMessage, raw)
}

func (sw *RemoteSessionWindow) closeSession() {
	if sw.closed.Swap(true) {
		return
	}
	raw, _ := json.Marshal(protocol.NewEnvelope(protocol.MsgDisconnect, nil))
	_ = sw.secConn.WriteMessage(websocket.TextMessage, raw)
	_ = sw.secConn.Close()
}

func (sw *RemoteSessionWindow) buildUI() {
	sw.screenWidget = newRemoteScreenWidget()
	sw.screenWidget.onFocusClick = func() {
		sw.win.Canvas().Focus(sw.screenWidget)
	}
	sw.screenWidget.onMouseMove = func(nx, ny float64) {
		sw.sendEnvelope(protocol.MsgMouseMove, protocol.MouseMoveEvent{
			X:            nx,
			Y:            ny,
			DisplayIndex: sw.displayIdx,
		})
	}
	sw.screenWidget.onMouseBtn = func(nx, ny float64, btn, action string) {
		sw.sendEnvelope(protocol.MsgMouseButton, protocol.MouseButtonEvent{
			X:      nx,
			Y:      ny,
			Button: btn,
			Action: action,
		})
	}
	sw.screenWidget.onScroll = func(dx, dy int) {
		sw.sendEnvelope(protocol.MsgMouseScroll, protocol.MouseScrollEvent{
			DeltaX: dx,
			DeltaY: dy,
		})
	}
	sw.screenWidget.onKey = func(keyName, action string) {
		sw.sendEnvelope(protocol.MsgKeyEvent, protocol.KeyEvent{
			Key:    keyName,
			Code:   keyName,
			Action: action,
		})
	}

	// Top AnyDesk-style Compact Control Bar
	e2eeText := fmt.Sprintf("[E2EE] E2EE %s  •  -- ms  •  -- FPS", sw.authResp.E2EEFingerprint)
	sw.telemetryLbl = widget.NewLabelWithStyle(e2eeText, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})

	displayOpts := make([]string, 0, len(sw.authResp.Host.Displays))
	for _, d := range sw.authResp.Host.Displays {
		displayOpts = append(displayOpts, d.Name)
	}
	if len(displayOpts) == 0 {
		displayOpts = []string{"Display 1"}
	}
	displaySelect := widget.NewSelect(displayOpts, nil)
	displaySelect.Selected = displayOpts[0]

	qualityOpts := []string{"สมดุล (15 FPS)", "คมชัดสูง (20 FPS / HQ)", "ประหยัดเน็ต (8 FPS)"}
	qualitySelect := widget.NewSelect(qualityOpts, nil)
	qualitySelect.Selected = qualityOpts[0]

	pushStreamCfg := func() {
		idx := 0
		for i, name := range displayOpts {
			if name == displaySelect.Selected {
				idx = i
				break
			}
		}
		sw.displayIdx = idx
		fps, qual, maxW := 15, 68, 1280
		switch qualitySelect.Selected {
		case qualityOpts[1]:
			fps, qual, maxW = 20, 84, 1920
		case qualityOpts[2]:
			fps, qual, maxW = 8, 48, 1024
		}
		sw.sendEnvelope(protocol.MsgScreenConfig, protocol.ScreenConfig{
			DisplayIndex: idx,
			FPS:          fps,
			Quality:      qual,
			MaxWidth:     maxW,
		})
	}
	displaySelect.OnChanged = func(string) { pushStreamCfg() }
	qualitySelect.OnChanged = func(string) { pushStreamCfg() }

	// Side Utility Drawer (Files / Terminal / Clipboard & Chat)
	sw.drawerBox = sw.buildUtilityDrawer()
	sw.drawerBox.Hide()

	toggleDrawerBtn := widget.NewButton("เครื่องมือ (ไฟล์ / Terminal / แชท)", func() {
		if sw.drawerBox.Visible() {
			sw.drawerBox.Hide()
		} else {
			sw.drawerBox.Show()
			if sw.currentDir == "" {
				sw.sendEnvelope(protocol.MsgFileListRequest, protocol.FileListRequest{Path: ""})
			}
		}
	})

	fullBtn := widget.NewButton("เต็มจอ", func() {
		sw.win.SetFullScreen(!sw.win.FullScreen())
	})

	disconnectBtn := widget.NewButton("ตัดการเชื่อมต่อ", func() {
		sw.win.Close()
	})
	disconnectBtn.Importance = widget.DangerImportance

	toolbar := container.NewBorder(
		nil,
		widget.NewSeparator(),
		sw.telemetryLbl,
		container.NewHBox(
			displaySelect,
			qualitySelect,
			toggleDrawerBtn,
			fullBtn,
			disconnectBtn,
		),
	)

	body := container.NewBorder(nil, nil, nil, sw.drawerBox, sw.screenWidget)
	sw.win.SetContent(container.NewBorder(toolbar, nil, nil, nil, body))
}

func (sw *RemoteSessionWindow) buildUtilityDrawer() *fyne.Container {
	// Tab 1: Remote File Manager
	sw.filePathEntry = widget.NewEntry()
	sw.filePathEntry.SetPlaceHolder("/home/user")
	sw.fileStatusLbl = widget.NewLabel("")

	browseBtn := widget.NewButton("เปิด", func() {
		sw.sendEnvelope(protocol.MsgFileListRequest, protocol.FileListRequest{
			Path: strings.TrimSpace(sw.filePathEntry.Text),
		})
	})
	upBtn := widget.NewButton("ขึ้น 1 ระดับ", func() {
		if sw.currentDir == "" {
			return
		}
		parent := filepath.Dir(sw.currentDir)
		sw.sendEnvelope(protocol.MsgFileListRequest, protocol.FileListRequest{Path: parent})
	})

	uploadBtn := widget.NewButton("อัปโหลดไฟล์ไปปลายทาง...", func() {
		fd := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
			if err != nil || reader == nil {
				return
			}
			defer reader.Close()
			data, rErr := io.ReadAll(io.LimitReader(reader, 32*1024*1024))
			if rErr != nil {
				sw.fileStatusLbl.SetText("อ่านไฟล์ไม่สำเร็จ: " + rErr.Error())
				return
			}
			name := reader.URI().Name()
			sw.fileStatusLbl.SetText("กำลังส่ง " + name + "...")
			sw.sendEnvelope(protocol.MsgFileUpload, protocol.FileTransferPayload{
				TargetDir:  sw.currentDir,
				FileName:   name,
				Size:       int64(len(data)),
				DataBase64: base64.StdEncoding.EncodeToString(data),
			})
		}, sw.win)
		fd.Show()
	})
	uploadBtn.Importance = widget.HighImportance

	sw.fileListW = widget.NewList(
		func() int {
			sw.mu.Lock()
			defer sw.mu.Unlock()
			return len(sw.fileEntries)
		},
		func() fyne.CanvasObject {
			return container.NewBorder(nil, nil, nil, widget.NewButton("เปิด/โหลด", nil), widget.NewLabel("filename"))
		},
		func(id widget.ListItemID, obj fyne.CanvasObject) {
			sw.mu.Lock()
			if id < 0 || id >= len(sw.fileEntries) {
				sw.mu.Unlock()
				return
			}
			entry := sw.fileEntries[id]
			sw.mu.Unlock()

			box := obj.(*fyne.Container)
			var lbl *widget.Label
			var btn *widget.Button
			for _, child := range box.Objects {
				switch v := child.(type) {
				case *widget.Label:
					lbl = v
				case *widget.Button:
					btn = v
				}
			}
			if entry.IsDir {
				lbl.SetText("[โฟลเดอร์] " + entry.Name)
				btn.SetText("เปิด")
				btn.OnTapped = func() {
					sw.sendEnvelope(protocol.MsgFileListRequest, protocol.FileListRequest{Path: entry.Path})
				}
			} else {
				lbl.SetText(fmt.Sprintf("%s (%d KB)", entry.Name, (entry.Size+1023)/1024))
				btn.SetText("ดาวน์โหลด")
				btn.OnTapped = func() {
					sw.sendEnvelope(protocol.MsgFileDownloadReq, map[string]string{"path": entry.Path})
				}
			}
		},
	)

	filesTab := container.NewBorder(
		container.NewVBox(
			container.NewBorder(nil, nil, nil, container.NewHBox(browseBtn, upBtn), sw.filePathEntry),
			uploadBtn,
			sw.fileStatusLbl,
		),
		nil, nil, nil,
		sw.fileListW,
	)

	// Tab 2: Remote Terminal
	sw.termOutput = widget.NewMultiLineEntry()
	sw.termOutput.SetText("พร้อมรันคำสั่งบนเครื่องปลายทาง...\n")
	termCmd := widget.NewEntry()
	termCmd.SetPlaceHolder("พิมพ์คำสั่ง เช่น dir หรือ ls -la")
	runCmd := func() {
		cmd := strings.TrimSpace(termCmd.Text)
		if cmd == "" {
			return
		}
		sw.sendEnvelope(protocol.MsgTermExec, protocol.TermExecRequest{
			Command: cmd,
			Cwd:     sw.termCwd,
		})
		termCmd.SetText("")
	}
	termCmd.OnSubmitted = func(string) { runCmd() }
	termBtn := widget.NewButton("รัน", runCmd)
	termBtn.Importance = widget.HighImportance

	termTab := container.NewBorder(
		nil,
		container.NewBorder(nil, nil, nil, termBtn, termCmd),
		nil, nil,
		sw.termOutput,
	)

	// Tab 3: Clipboard & Chat
	clipEntry := widget.NewMultiLineEntry()
	clipEntry.SetPlaceHolder("วางข้อความที่ต้องการส่งไป Clipboard เครื่องปลายทาง...")
	pushClipBtn := widget.NewButton("ส่งเข้า Clipboard ปลายทาง", func() {
		if clipEntry.Text != "" {
			sw.sendEnvelope(protocol.MsgClipboard, map[string]string{"text": clipEntry.Text})
			sw.fileStatusLbl.SetText("ซิงค์ Clipboard แล้ว")
		}
	})

	sw.chatOutput = widget.NewMultiLineEntry()
	chatInput := widget.NewEntry()
	chatInput.SetPlaceHolder("พิมพ์แชทด่วน...")
	sendChat := func() {
		txt := strings.TrimSpace(chatInput.Text)
		if txt == "" {
			return
		}
		sw.sendEnvelope(protocol.MsgChat, protocol.ChatMessage{
			Sender: sw.myAlias,
			Text:   txt,
		})
		chatInput.SetText("")
	}
	chatInput.OnSubmitted = func(string) { sendChat() }
	chatTab := container.NewBorder(
		container.NewVBox(widget.NewLabel("ซิงค์ Clipboard"), clipEntry, pushClipBtn, widget.NewSeparator(), widget.NewLabel("แชทสด")),
		container.NewBorder(nil, nil, nil, widget.NewButton("ส่ง", sendChat), chatInput),
		nil, nil,
		sw.chatOutput,
	)

	tabs := container.NewAppTabs(
		container.NewTabItem("รับ-ส่งไฟล์", filesTab),
		container.NewTabItem("Terminal", termTab),
		container.NewTabItem("Clipboard & แชท", chatTab),
	)

	bg := canvas.NewRectangle(color.NRGBA{R: 20, G: 28, B: 40, A: 255})
	bg.SetMinSize(fyne.NewSize(370, 0))
	return container.NewStack(bg, container.NewPadded(tabs))
}

func (sw *RemoteSessionWindow) readLoop() {
	defer func() {
		if !sw.closed.Load() {
			sw.closed.Store(true)
			uiDo(func() {
				sw.win.Close()
			})
		}
	}()

	for {
		mt, data, err := sw.secConn.ReadMessage()
		if err != nil {
			return
		}

		if mt == websocket.BinaryMessage {
			if len(data) <= 13 || data[0] != 0xA1 {
				continue
			}
			decoded, err := jpeg.Decode(bytes.NewReader(data[13:]))
			if err != nil {
				continue
			}
			sw.framesCount.Add(1)
			imgCopy := decoded
			uiDo(func() {
				sw.screenWidget.SetFrame(imgCopy)
			})
			continue
		}

		var env protocol.Envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		rawP, _ := json.Marshal(env.Payload)

		switch env.Type {
		case protocol.MsgPong:
			var sentTs int64
			if json.Unmarshal(rawP, &sentTs) == nil && sentTs > 0 {
				rtt := time.Now().UnixMilli() - sentTs
				if rtt < 1 {
					rtt = 1
				}
				fps := sw.framesCount.Swap(0) * 1000 / 1500
				txt := fmt.Sprintf("[E2EE] E2EE %s  •  %d ms  •  %d FPS", sw.authResp.E2EEFingerprint, rtt, fps)
				uiDo(func() {
					sw.telemetryLbl.SetText(txt)
				})
			}

		case protocol.MsgFileListResponse:
			var resp protocol.FileListResponse
			if json.Unmarshal(rawP, &resp) == nil {
				sw.mu.Lock()
				sw.currentDir = resp.Path
				sw.fileEntries = resp.Entries
				sw.mu.Unlock()
				uiDo(func() {
					if resp.Error != "" {
						sw.fileStatusLbl.SetText(resp.Error)
					} else {
						sw.filePathEntry.SetText(resp.Path)
						sw.fileStatusLbl.SetText(fmt.Sprintf("พบ %d รายการ", len(resp.Entries)))
						sw.fileListW.Refresh()
					}
				})
			}

		case protocol.MsgFileUpload:
			var ack struct {
				FileName string `json:"file_name"`
				Error    string `json:"error"`
			}
			if json.Unmarshal(rawP, &ack) == nil {
				uiDo(func() {
					if ack.Error != "" {
						sw.fileStatusLbl.SetText("อัปโหลดผิดพลาด: " + ack.Error)
					} else {
						sw.fileStatusLbl.SetText("ส่งไฟล์ " + ack.FileName + " สำเร็จ!")
						sw.sendEnvelope(protocol.MsgFileListRequest, protocol.FileListRequest{Path: sw.currentDir})
					}
				})
			}

		case protocol.MsgFileDownloadResp:
			var dl protocol.FileTransferPayload
			if json.Unmarshal(rawP, &dl) == nil {
				if dl.Error != "" {
					uiDo(func() {
						dialog.ShowError(fmt.Errorf("%s", dl.Error), sw.win)
					})
					continue
				}
				rawBytes, err := base64.StdEncoding.DecodeString(dl.DataBase64)
				if err != nil {
					continue
				}
				home, _ := os.UserHomeDir()
				saveDir := filepath.Join(home, "Downloads")
				_ = os.MkdirAll(saveDir, 0o755)
				dest := filepath.Join(saveDir, filepath.Base(dl.FileName))
				if err := os.WriteFile(dest, rawBytes, 0o644); err == nil {
					uiDo(func() {
						sw.fileStatusLbl.SetText("บันทึกไว้ที่: " + dest)
						dialog.ShowInformation("ดาวน์โหลดไฟล์สำเร็จ", "บันทึกไฟล์ไว้ที่:\n"+dest, sw.win)
					})
				}
			}

		case protocol.MsgTermOutput:
			var out protocol.TermOutputResponse
			if json.Unmarshal(rawP, &out) == nil {
				sw.termCwd = out.Cwd
				uiDo(func() {
					prev := sw.termOutput.Text
					sw.termOutput.SetText(fmt.Sprintf("%s\n$ %s\n%s\n[exit %d]\n", prev, out.Command, out.Output, out.ExitCode))
					sw.termOutput.CursorRow = strings.Count(sw.termOutput.Text, "\n")
				})
			}

		case protocol.MsgChat:
			var cm protocol.ChatMessage
			if json.Unmarshal(rawP, &cm) == nil {
				uiDo(func() {
					sw.chatOutput.SetText(sw.chatOutput.Text + fmt.Sprintf("%s: %s\n", cm.Sender, cm.Text))
				})
			}
		}
	}
}

func (sw *RemoteSessionWindow) telemetryLoop() {
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		if sw.closed.Load() {
			return
		}
		sw.sendEnvelope(protocol.MsgPing, time.Now().UnixMilli())
	}
}
