package gui

import (
	"context"
	"encoding/json"
	"fmt"
	"image/color"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/widget"
	"github.com/goilza121/AI-remote/internal/agent"
	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/protocol"
	"github.com/gorilla/websocket"
)

// DesktopApp manages the AnyDesk-style Native Desktop GUI, System Tray, Host Approval popups, and GitHub Auto-Updater.
type DesktopApp struct {
	node       *agent.Node
	fyneApp    fyne.App
	mainWin    fyne.Window
	hasSysTray bool

	// Left Sidebar ("โต๊ะทำงานนี้ / This Desk")
	myIDText       *canvas.Text
	myPINText      *canvas.Text
	pinHidden      bool
	hostMetaLbl    *widget.Label
	netStatusLbl   *widget.Label
	incomingBox    *fyne.Container
	updateBtn      *widget.Button

	// Right Main Pane ("รีโมทไปยังเครื่องอื่น / Remote Desk")
	targetEntry    *widget.Entry
	targetPINEntry *widget.Entry
	routeSelect    *widget.Select
	connectBtn     *widget.Button
	connectMsgLbl  *widget.Label

	peersMu        sync.Mutex
	peers          []protocol.PeerBeacon
	recentTargets  []string
	peersGrid      *fyne.Container
	recentBox      *fyne.Container

	// Audit Log & Approval tracking
	auditListLbl   *widget.Label
	shownApprovals map[string]bool
}

// Run launches the Native Desktop GUI event loop (blocks until the user quits from System Tray or menu).
func Run(ctx context.Context, node *agent.Node) {
	fApp := app.NewWithID("com.goilza121.airemote")
	fApp.Settings().SetTheme(&AIRemoteTheme{})
	fApp.SetIcon(AppIcon())

	meta := node.Updater().Meta()
	winTitle := fmt.Sprintf("AI-Remote v%s — โปรแกรมรีโมทควบคุมระยะไกล (Native Desktop)", meta.Version)
	win := fApp.NewWindow(winTitle)
	win.SetIcon(AppIcon())
	win.Resize(fyne.NewSize(1120, 730))
	win.CenterOnScreen()

	da := &DesktopApp{
		node:           node,
		fyneApp:        fApp,
		mainWin:        win,
		shownApprovals: make(map[string]bool),
	}

	da.setupSystemTray()
	win.SetContent(da.buildMainLayout())

	// Minimize to System Tray on Window [X] close (just like AnyDesk!) when System Tray is available
	win.SetCloseIntercept(func() {
		if da.hasSysTray {
			win.Hide()
		} else {
			fApp.Quit()
		}
	})

	go da.backgroundSyncLoop(ctx)
	go func() {
		time.Sleep(1800 * time.Millisecond)
		da.silentUpdateCheck()
	}()

	win.ShowAndRun()
}

func (da *DesktopApp) setupSystemTray() {
	if runtime.GOOS == "linux" && os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return
	}
	desk, ok := da.fyneApp.(desktop.App)
	if !ok {
		return
	}
	cfg := da.node.AuthManager().GetConfig()
	openItem := fyne.NewMenuItem("เปิดหน้าต่าง AI-Remote ("+auth.FormatID(cfg.DeviceID)+")", func() {
		da.mainWin.Show()
		da.mainWin.RequestFocus()
	})
	rotateItem := fyne.NewMenuItem("สุ่มรหัส One-Time PIN ใหม่", func() {
		da.node.AuthManager().RotatePIN()
		da.refreshUIState()
	})
	updateItem := fyne.NewMenuItem("ตรวจสอบอัปเดตจาก GitHub", func() {
		da.mainWin.Show()
		da.openUpdateDialog()
	})
	quitItem := fyne.NewMenuItem("ออกจากโปรแกรม AI-Remote", func() {
		da.fyneApp.Quit()
	})
	quitItem.IsQuit = true

	menu := fyne.NewMenu("AI-Remote", openItem, fyne.NewMenuItemSeparator(), rotateItem, updateItem, fyne.NewMenuItemSeparator(), quitItem)
	desk.SetSystemTrayIcon(AppIcon())
	desk.SetSystemTrayMenu(menu)
	da.hasSysTray = true
}

func (da *DesktopApp) buildMainLayout() fyne.CanvasObject {
	leftDeskPane := da.buildThisDeskSidebar()
	rightTabs := container.NewAppTabs(
		container.NewTabItem("รีโมทไปยังเครื่องอื่น (Remote Desk)", da.buildRemoteDeskPane()),
		container.NewTabItem("ตั้งค่า & ความปลอดภัย (Security)", da.buildSettingsPane()),
	)

	split := container.NewHSplit(leftDeskPane, container.NewPadded(rightTabs))
	split.Offset = 0.34
	return split
}

// buildThisDeskSidebar builds the left AnyDesk-style "This Desk / โต๊ะทำงานนี้" identity panel.
func (da *DesktopApp) buildThisDeskSidebar() fyne.CanvasObject {
	cfg := da.node.AuthManager().GetConfig()

	headerTitle := canvas.NewText("โต๊ะทำงานของคุณ (This Desk)", color.NRGBA{R: 52, G: 211, B: 153, A: 255})
	headerTitle.TextStyle = fyne.TextStyle{Bold: true}
	headerTitle.TextSize = 15.5

	subHint := widget.NewLabel("ส่งรหัส 9 หลักและ PIN นี้ให้ผู้ที่คุณอนุญาตให้รีโมทเข้าเครื่อง")
	subHint.Wrapping = fyne.TextWrapWord

	// Big prominent 9-digit AnyDesk-style address
	da.myIDText = canvas.NewText(auth.FormatID(cfg.DeviceID), color.NRGBA{R: 248, G: 250, B: 252, A: 255})
	da.myIDText.TextStyle = fyne.TextStyle{Bold: true}
	da.myIDText.TextSize = 30

	copyIDBtn := widget.NewButton("คัดลอกรหัสเครื่อง", func() {
		c := da.node.AuthManager().GetConfig()
		da.mainWin.Clipboard().SetContent(auth.FormatID(c.DeviceID))
		da.connectMsgLbl.SetText("✓ คัดลอกรหัสเครื่อง " + auth.FormatID(c.DeviceID) + " แล้ว")
	})

	idCardBg := canvas.NewRectangle(color.NRGBA{R: 11, G: 16, B: 24, A: 255})
	idCardBg.CornerRadius = 9
	idCardBg.StrokeColor = color.NRGBA{R: 45, G: 65, B: 90, A: 255}
	idCardBg.StrokeWidth = 1
	idCard := container.NewStack(
		idCardBg,
		container.NewPadded(container.NewVBox(
			widget.NewLabel("รหัสประจำเครื่องนี้ (Your Address)"),
			da.myIDText,
			copyIDBtn,
		)),
	)

	// One-Time PIN Card
	da.myPINText = canvas.NewText(cfg.SessionPIN, color.NRGBA{R: 56, G: 189, B: 248, A: 255})
	da.myPINText.TextStyle = fyne.TextStyle{Bold: true}
	da.myPINText.TextSize = 24

	var togglePINBtn *widget.Button
	togglePINBtn = widget.NewButton("ซ่อน", func() {
		da.pinHidden = !da.pinHidden
		if da.pinHidden {
			togglePINBtn.SetText("แสดง")
		} else {
			togglePINBtn.SetText("ซ่อน")
		}
		da.refreshUIState()
	})
	rotatePINBtn := widget.NewButton("สุ่ม PIN ใหม่", func() {
		da.node.AuthManager().RotatePIN()
		da.refreshUIState()
	})

	pinCardBg := canvas.NewRectangle(color.NRGBA{R: 11, G: 16, B: 24, A: 255})
	pinCardBg.CornerRadius = 9
	pinCardBg.StrokeColor = color.NRGBA{R: 45, G: 65, B: 90, A: 255}
	pinCardBg.StrokeWidth = 1
	pinCard := container.NewStack(
		pinCardBg,
		container.NewPadded(container.NewVBox(
			widget.NewLabel("รหัสผ่านชั่วคราว (One-Time PIN)"),
			container.NewBorder(nil, nil, nil, container.NewHBox(togglePINBtn, rotatePINBtn), da.myPINText),
		)),
	)

	da.hostMetaLbl = widget.NewLabel("")
	da.hostMetaLbl.Wrapping = fyne.TextWrapWord

	da.netStatusLbl = widget.NewLabel("● LAN พร้อมใช้งาน  |  [E2EE] X25519+AES-256")
	da.netStatusLbl.Wrapping = fyne.TextWrapWord

	da.incomingBox = container.NewVBox()

	da.updateBtn = widget.NewButton("เช็ก & อัปเดตโปรแกรม (GitHub)", func() {
		da.openUpdateDialog()
	})

	selfTestBtn := widget.NewButton("ทดสอบรีโมทเครื่องตัวเอง (Quick Test)", func() {
		c := da.node.AuthManager().GetConfig()
		da.targetEntry.SetText(auth.FormatID(c.DeviceID))
		da.targetPINEntry.SetText(c.SessionPIN)
		da.initiateConnection()
	})

	sidebarBg := canvas.NewRectangle(color.NRGBA{R: 20, G: 29, B: 42, A: 255})
	content := container.NewPadded(container.NewVBox(
		headerTitle,
		subHint,
		idCard,
		pinCard,
		da.hostMetaLbl,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("ผู้ที่กำลังรีโมทเข้ามา:", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		da.incomingBox,
		layout.NewSpacer(),
		selfTestBtn,
		da.updateBtn,
		widget.NewSeparator(),
		da.netStatusLbl,
	))

	return container.NewStack(sidebarBg, content)
}

// buildRemoteDeskPane builds the right AnyDesk-style "Remote Desk" address bar + discovered LAN/WAN cards.
func (da *DesktopApp) buildRemoteDeskPane() fyne.CanvasObject {
	title := canvas.NewText("โต๊ะทำงานระยะไกล (Remote Desk)", color.NRGBA{R: 56, G: 189, B: 248, A: 255})
	title.TextStyle = fyne.TextStyle{Bold: true}
	title.TextSize = 19

	desc := widget.NewLabel("กรอกรหัสเครื่องปลายทาง 9 หลัก (ระบบจะค้นหาในวง LAN อัตโนมัติ หรือทะลุออก WAN Relay) หรือใส่ IP:Port โดยตรง")
	desc.Wrapping = fyne.TextWrapWord

	da.targetEntry = widget.NewEntry()
	da.targetEntry.SetPlaceHolder("รหัสเครื่อง 9 หลัก เช่น 482 910 335 หรือ 192.168.1.25:7080")

	da.targetPINEntry = widget.NewPasswordEntry()
	da.targetPINEntry.SetPlaceHolder("รหัส PIN 6 หลัก หรือรหัสผ่านถาวร")

	routeLabels := []string{
		"อัตโนมัติ (LAN ก่อน -> WAN Relay)",
		"เฉพาะในเครือข่าย (LAN / Direct IP)",
		"บังคับผ่านนอกเครือข่าย (WAN Relay)",
	}
	da.routeSelect = widget.NewSelect(routeLabels, nil)
	da.routeSelect.Selected = routeLabels[0]

	da.connectMsgLbl = widget.NewLabel("")
	da.connectMsgLbl.Wrapping = fyne.TextWrapWord

	da.connectBtn = widget.NewButton("เชื่อมต่อเข้าควบคุมหน้าจอ (Connect)", func() {
		da.initiateConnection()
	})
	da.connectBtn.Importance = widget.HighImportance
	da.targetEntry.OnSubmitted = func(string) { da.targetPINEntry.FocusGained() }
	da.targetPINEntry.OnSubmitted = func(string) { da.initiateConnection() }

	connectCardBg := canvas.NewRectangle(color.NRGBA{R: 21, G: 30, B: 43, A: 255})
	connectCardBg.CornerRadius = 10
	connectCardBg.StrokeColor = color.NRGBA{R: 46, G: 64, B: 88, A: 255}
	connectCardBg.StrokeWidth = 1

	connectCard := container.NewStack(
		connectCardBg,
		container.NewPadded(container.NewVBox(
			title,
			desc,
			widget.NewLabelWithStyle("รหัสเครื่องปลายทาง (Remote Address)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			da.targetEntry,
			container.NewGridWithColumns(2,
				container.NewVBox(widget.NewLabel("รหัส PIN / รหัสผ่านปลายทาง"), da.targetPINEntry),
				container.NewVBox(widget.NewLabel("โหมดเครือข่าย"), da.routeSelect),
			),
			da.connectBtn,
			da.connectMsgLbl,
		)),
	)

	// Discovered LAN & WAN Desks Grid (like AnyDesk Discovered section)
	da.peersGrid = container.NewVBox(widget.NewLabel("กำลังสแกนหาเครื่องในวง LAN และบน WAN Relay..."))
	scanBtn := widget.NewButton("สแกนใหม่", func() {
		go da.refreshPeers()
	})

	da.recentBox = container.NewHBox()

	discoveredSection := container.NewVBox(
		container.NewBorder(nil, nil,
			widget.NewLabelWithStyle("เครื่องที่ตรวจพบในเครือข่าย (Discovered Desks — คลิกเพื่อเลือก)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
			scanBtn,
		),
		da.peersGrid,
	)

	scroll := container.NewVScroll(container.NewVBox(
		connectCard,
		widget.NewSeparator(),
		discoveredSection,
	))
	return scroll
}

// buildSettingsPane builds the Native Security, Unattended Password, WAN Relay, and Audit Log tab.
func (da *DesktopApp) buildSettingsPane() fyne.CanvasObject {
	cfg := da.node.AuthManager().GetConfig()

	aliasEntry := widget.NewEntry()
	aliasEntry.SetText(cfg.Alias)

	relayEntry := widget.NewEntry()
	relayEntry.SetPlaceHolder("เช่น ws://your-vps-ip:7090 (เว้นว่างได้หากใช้ในวง LAN)")
	relayEntry.SetText(cfg.RelayURL)

	reqApprovalChk := widget.NewCheck("บังคับให้เจ้าของเครื่องกดปุ่ม 'อนุญาต (Accept)' ทุกครั้งที่มีคนใช้รหัส PIN ขอรีโมทเข้ามา", nil)
	reqApprovalChk.Checked = cfg.RequireApproval

	autoRotateChk := widget.NewCheck("สุ่มรหัส One-Time PIN ใหม่อัตโนมัติทันทีหลังจบเซสชันรีโมท", nil)
	autoRotateChk.Checked = cfg.AutoRotatePIN

	permControlChk := widget.NewCheck("อนุญาตให้ผู้รีโมทควบคุมเมาส์และคีย์บอร์ด (เอาออกหากต้องการให้ดูจอได้อย่างเดียว)", nil)
	permControlChk.Checked = cfg.Permissions.AllowControl

	permFilesChk := widget.NewCheck("อนุญาตให้ผู้รีโมทรับ-ส่งไฟล์", nil)
	permFilesChk.Checked = cfg.Permissions.AllowFiles

	permTermChk := widget.NewCheck("อนุญาตให้ผู้รีโมทใช้งาน Remote Terminal", nil)
	permTermChk.Checked = cfg.Permissions.AllowTerminal

	permClipChk := widget.NewCheck("อนุญาตให้ซิงค์ข้อความ Clipboard", nil)
	permClipChk.Checked = cfg.Permissions.AllowClipboard

	saveStatus := widget.NewLabel("")
	saveBtn := widget.NewButton("บันทึกการตั้งค่าความปลอดภัย & เครือข่าย", func() {
		prevRelay := da.node.AuthManager().GetConfig().RelayURL
		err := da.node.AuthManager().UpdateSettings(
			aliasEntry.Text,
			relayEntry.Text,
			protocol.PermConfig{
				AllowControl:   permControlChk.Checked,
				AllowFiles:     permFilesChk.Checked,
				AllowTerminal:  permTermChk.Checked,
				AllowClipboard: permClipChk.Checked,
			},
			reqApprovalChk.Checked,
			autoRotateChk.Checked,
		)
		if err != nil {
			saveStatus.SetText("บันทึกไม่สำเร็จ: " + err.Error())
			return
		}
		if strings.TrimSpace(prevRelay) != strings.TrimSpace(relayEntry.Text) {
			da.node.RestartRelayWorker(context.Background())
		}
		saveStatus.SetText("✓ บันทึกการตั้งค่าเรียบร้อยแล้ว")
		da.refreshUIState()
	})
	saveBtn.Importance = widget.HighImportance

	// Permanent Unattended Password Section
	permPassEntry := widget.NewPasswordEntry()
	permPassEntry.SetPlaceHolder("ตั้งรหัสผ่านถาวรอย่างน้อย 6 ตัวอักษร (เว้นว่างเพื่อปิดโหมด Unattended)")
	passBtn := widget.NewButton("อัปเดตรหัสผ่านถาวร (Unattended Access)", func() {
		pw := permPassEntry.Text
		if err := da.node.AuthManager().SetPermanentPassword(pw); err != nil {
			dialog.ShowError(err, da.mainWin)
			return
		}
		permPassEntry.SetText("")
		if strings.TrimSpace(pw) == "" {
			saveStatus.SetText("✓ ปิดรหัสผ่านถาวรแล้ว")
		} else {
			saveStatus.SetText("✓ เปิดใช้งานรหัสผ่านถาวร (เข้ารหัส 120,000 รอบ) เรียบร้อยแล้ว")
		}
		da.refreshUIState()
	})

	da.auditListLbl = widget.NewLabel("ยังไม่มีประวัติการเชื่อมต่อ")
	da.auditListLbl.Wrapping = fyne.TextWrapWord

	return container.NewVScroll(container.NewVBox(
		widget.NewLabelWithStyle("ข้อมูลเครื่อง & เซิร์ฟเวอร์ตัวกลางข้ามเครือข่าย (WAN Relay)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		widget.NewLabel("ชื่อเครื่อง (Alias):"),
		aliasEntry,
		widget.NewLabel("WAN Relay Server URL (สำหรับรีโมทข้ามอินเทอร์เน็ต):"),
		relayEntry,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("นโยบายความปลอดภัยและสิทธิ์การเข้าถึง (Host Security & Permissions)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		reqApprovalChk,
		autoRotateChk,
		permControlChk,
		permFilesChk,
		permTermChk,
		permClipChk,
		container.NewHBox(saveBtn, saveStatus),
		widget.NewSeparator(),
		widget.NewLabelWithStyle("รหัสผ่านถาวรสำหรับเข้าเครื่องโดยไม่มีคนกดรับ (Unattended Password)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		permPassEntry,
		passBtn,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("ประวัติการเชื่อมต่อล่าสุด (Security Audit Log)", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		da.auditListLbl,
	))
}

func (da *DesktopApp) initiateConnection() {
	target := strings.TrimSpace(da.targetEntry.Text)
	pin := strings.TrimSpace(da.targetPINEntry.Text)
	if target == "" || pin == "" {
		da.connectMsgLbl.SetText("⚠ กรุณากรอกรหัสเครื่องปลายทางและรหัส PIN ให้ครบถ้วน")
		return
	}

	mode := "auto"
	if strings.Contains(da.routeSelect.Selected, "เฉพาะในเครือข่าย") {
		mode = "lan"
	} else if strings.Contains(da.routeSelect.Selected, "บังคับผ่านนอกเครือข่าย") {
		mode = "wan"
	}

	da.connectBtn.Disable()
	da.connectMsgLbl.SetText("[E2EE] กำลังสร้างอุโมงค์เข้ารหัส X25519 + AES-256-GCM ไปยัง " + target + "...")

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		secConn, routeLabel, err := da.node.DialEncryptedRemote(ctx, target, mode)
		if err != nil {
			uiDo(func() {
				da.connectBtn.Enable()
				da.connectMsgLbl.SetText("✕ เชื่อมต่อไม่สำเร็จ: " + err.Error())
			})
			return
		}

		myCfg := da.node.AuthManager().GetConfig()
		authPayload := protocol.NewEnvelope(protocol.MsgAuthRequest, protocol.AuthRequest{
			TargetID:       target,
			PIN:            pin,
			ControllerName: myCfg.Alias,
			ControllerID:   myCfg.DeviceID,
		})
		rawAuth, _ := json.Marshal(authPayload)
		if err := secConn.WriteMessage(websocket.TextMessage, rawAuth); err != nil {
			_ = secConn.Close()
			uiDo(func() {
				da.connectBtn.Enable()
				da.connectMsgLbl.SetText("✕ ส่งคำขอยืนยันตัวตนล้มเหลว: " + err.Error())
			})
			return
		}

		// Wait for auth_pending / auth_response
		for {
			_ = secConn.SetReadDeadline(time.Now().Add(50 * time.Second))
			mt, data, err := secConn.ReadMessage()
			_ = secConn.SetReadDeadline(time.Time{})
			if err != nil {
				_ = secConn.Close()
				uiDo(func() {
					da.connectBtn.Enable()
					da.connectMsgLbl.SetText("✕ การเชื่อมต่อถูกตัดระหว่างยืนยันตัวตน: " + err.Error())
				})
				return
			}
			if mt != websocket.TextMessage {
				continue
			}
			var env protocol.Envelope
			if json.Unmarshal(data, &env) != nil {
				continue
			}
			rawP, _ := json.Marshal(env.Payload)

			if env.Type == protocol.MsgAuthPending {
				uiDo(func() {
					da.connectMsgLbl.SetText("● รอเจ้าของเครื่องปลายทางกดปุ่ม 'อนุญาต (Accept)'...")
				})
				continue
			}

			if env.Type == protocol.MsgAuthResponse {
				var ar protocol.AuthResponse
				_ = json.Unmarshal(rawP, &ar)
				if !ar.Accepted {
					_ = secConn.Close()
					uiDo(func() {
						da.connectBtn.Enable()
						da.connectMsgLbl.SetText("✕ ปฏิเสธการเชื่อมต่อ: " + ar.Reason)
					})
					return
				}

				uiDo(func() {
					da.connectBtn.Enable()
					da.connectMsgLbl.SetText(fmt.Sprintf("✓ เชื่อมต่อกับ %s สำเร็จ (%s)", ar.Host.Hostname, routeLabel))
					openRemoteSessionWindow(da.fyneApp, secConn, ar, routeLabel, myCfg.Alias)
				})
				return
			}
		}
	}()
}

func (da *DesktopApp) backgroundSyncLoop(ctx context.Context) {
	da.refreshUIState()
	da.refreshPeers()

	uiTicker := time.NewTicker(2 * time.Second)
	peerTicker := time.NewTicker(4 * time.Second)
	defer uiTicker.Stop()
	defer peerTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-uiTicker.C:
			da.refreshUIState()
		case <-peerTicker.C:
			da.refreshPeers()
		}
	}
}

func (da *DesktopApp) refreshUIState() {
	cfg := da.node.AuthManager().GetConfig()
	ips := auth.LocalIPv4Addresses()
	port := da.node.ListenPort()
	ipDisplay := fmt.Sprintf("127.0.0.1:%d", port)
	if len(ips) > 0 {
		ipDisplay = fmt.Sprintf("%s:%d", ips[0], port)
	}
	unattendedTxt := "ปิด"
	if da.node.AuthManager().HasPermanentPassword() {
		unattendedTxt = "เปิดใช้งานแล้ว"
	}

	wanTxt := "WAN Relay: โหมด LAN"
	if da.node.RelayConnected() {
		wanTxt = "● WAN Relay: ออนไลน์"
	} else if cfg.RelayURL != "" {
		wanTxt = "● WAN Relay: กำลังเชื่อม..."
	}

	activeList := da.node.ActiveSessions()
	pendingList := da.node.PendingApprovals()
	logs := da.node.AuthManager().GetAuditLogs()

	uiDo(func() {
		da.myIDText.Text = auth.FormatID(cfg.DeviceID)
		da.myIDText.Refresh()

		if da.pinHidden {
			da.myPINText.Text = "• • • • • •"
		} else {
			da.myPINText.Text = cfg.SessionPIN
		}
		da.myPINText.Refresh()

		meta := da.node.Updater().Meta()
		hw := da.node.HardwareProfile()
		da.hostMetaLbl.SetText(fmt.Sprintf("เวอร์ชัน: v%s (%s)  |  %s\nLAN IP: %s  |  รหัสผ่านถาวร: %s\nสเปกภาพ: %s",
			meta.Version, meta.Commit, cfg.Alias, ipDisplay, unattendedTxt, hw.TierSummary))

		da.netStatusLbl.SetText(fmt.Sprintf("● LAN พร้อม  |  %s\n[E2EE] X25519 + AES-256-GCM", wanTxt))

		// Active incoming sessions
		da.incomingBox.Objects = nil
		if len(activeList) == 0 {
			da.incomingBox.Add(widget.NewLabel("ไม่มีผู้ควบคุมเชื่อมต่ออยู่"))
		} else {
			for _, s := range activeList {
				sess := s
				kickBtn := widget.NewButton("เตะออก", func() {
					da.node.KickSession(sess.SessionID)
					da.refreshUIState()
				})
				kickBtn.Importance = widget.DangerImportance
				row := container.NewBorder(nil, nil, nil, kickBtn,
					widget.NewLabel(fmt.Sprintf("%s [%s]", sess.ControllerName, sess.E2EEFingerprint)))
				da.incomingBox.Add(row)
			}
		}
		da.incomingBox.Refresh()

		// Native Host Approval Popup Dialog
		for _, p := range pendingList {
			if da.shownApprovals[p.RequestID] {
				continue
			}
			da.shownApprovals[p.RequestID] = true
			req := p
			da.mainWin.Show()
			da.mainWin.RequestFocus()
			msg := fmt.Sprintf("เครื่อง '%s' (ID: %s)\nช่องทาง: %s\nลายนิ้วมือเข้ารหัส E2EE: %s\n\nต้องการอนุญาตให้เข้ามาควบคุมหน้าจอเครื่องนี้หรือไม่?",
				req.ControllerName, auth.FormatID(req.ControllerID), strings.ToUpper(req.Transport), req.E2EEFingerprint)
			dialog.ShowConfirm("คำขอรีโมทเข้าควบคุมเครื่องนี้", msg, func(accept bool) {
				da.node.RespondApproval(req.RequestID, accept)
			}, da.mainWin)
		}

		// Audit Logs text
		if len(logs) == 0 {
			da.auditListLbl.SetText("ยังไม่มีประวัติการเชื่อมต่อ")
		} else {
			var sb strings.Builder
			limit := len(logs)
			if limit > 12 {
				limit = 12
			}
			for i := 0; i < limit; i++ {
				item := logs[i]
				tStr := time.UnixMilli(item.Timestamp).Format("15:04:05")
				dir := "รับเข้า"
				if item.Direction == "outgoing" {
					dir = "เชื่อมออก"
				}
				sb.WriteString(fmt.Sprintf("[%s] (%s) %s — %s  %s\n", tStr, dir, item.PeerName, item.Status, item.Detail))
			}
			da.auditListLbl.SetText(sb.String())
		}
	})
}

func (da *DesktopApp) refreshPeers() {
	found := da.node.DiscoverPeers()
	da.peersMu.Lock()
	da.peers = found
	da.peersMu.Unlock()

	uiDo(func() {
		da.peersGrid.Objects = nil
		if len(found) == 0 {
			da.peersGrid.Add(widget.NewLabel("ยังไม่พบเครื่องอื่นในวง LAN หรือบน WAN Relay (กดปุ่ม 'ทดสอบรีโมทเครื่องตัวเอง' ทางซ้ายเพื่อทดสอบระบบได้ทันที)"))
			da.peersGrid.Refresh()
			return
		}

		for _, peer := range found {
			p := peer
			srcTag := "LAN DIRECT"
			if p.Source == "wan" {
				srcTag = "WAN RELAY"
			}
			selectBtn := widget.NewButton("เลือกเชื่อมต่อ", func() {
				da.targetEntry.SetText(auth.FormatID(p.DeviceID))
				da.mainWin.Canvas().Focus(da.targetPINEntry)
			})
			selectBtn.Importance = widget.HighImportance

			cardBg := canvas.NewRectangle(color.NRGBA{R: 21, G: 30, B: 43, A: 255})
			cardBg.CornerRadius = 8
			cardBg.StrokeColor = color.NRGBA{R: 45, G: 62, B: 84, A: 255}
			cardBg.StrokeWidth = 1

			title := widget.NewLabelWithStyle(fmt.Sprintf("%s (%s/%s)  •  [%s]", p.Hostname, p.OS, p.Arch, srcTag),
				fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			sub := widget.NewLabel(fmt.Sprintf("รหัสเครื่อง: %s   %s", auth.FormatID(p.DeviceID), p.Address))

			card := container.NewStack(
				cardBg,
				container.NewPadded(container.NewBorder(nil, nil, nil, selectBtn, container.NewVBox(title, sub))),
			)
			da.peersGrid.Add(card)
		}
		da.peersGrid.Refresh()
	})
}

func (da *DesktopApp) silentUpdateCheck() {
	info, err := da.node.Updater().Check()
	if err != nil {
		return
	}
	if info.UpdateAvailable {
		uiDo(func() {
			da.updateBtn.SetText("● มีอัปเดตใหม่บน GitHub! กดเพื่ออัปเดต")
			da.updateBtn.Importance = widget.HighImportance
			da.updateBtn.Refresh()
		})
	}
}

func (da *DesktopApp) openUpdateDialog() {
	statusLbl := widget.NewLabel("กำลังตรวจสอบเวอร์ชันล่าสุดจาก GitHub (goilza121/AI-remote)...")
	statusLbl.Wrapping = fyne.TextWrapWord

	meta := da.node.Updater().Meta()
	detailLbl := widget.NewLabel(fmt.Sprintf("เวอร์ชันเครื่องนี้: v%s (%s)", meta.Version, meta.Commit))
	detailLbl.Wrapping = fyne.TextWrapWord

	var applyBtn *widget.Button
	applyBtn = widget.NewButton("ดาวน์โหลด & อัปเดตโปรแกรมอัตโนมัติ", nil)
	applyBtn.Importance = widget.HighImportance
	applyBtn.Hide()

	openGHBtn := widget.NewButton("เปิดหน้า GitHub Releases", func() {
		if u, err := url.Parse("https://github.com/goilza121/AI-remote/releases"); err == nil {
			_ = da.fyneApp.OpenURL(u)
		}
	})

	box := container.NewVBox(statusLbl, widget.NewSeparator(), detailLbl, container.NewHBox(openGHBtn, applyBtn))
	dlg := dialog.NewCustom("อัปเดตซอฟต์แวร์ AI-Remote", "ปิด", box, da.mainWin)
	dlg.Resize(fyne.NewSize(520, 290))
	dlg.Show()

	go func() {
		res, err := da.node.Updater().Check()
		uiDo(func() {
			if err != nil {
				statusLbl.SetText("ตรวจสอบอัปเดตไม่สำเร็จ: " + err.Error())
				return
			}
			statusLbl.SetText(res.Message)
			detailLbl.SetText(fmt.Sprintf("เวอร์ชันเครื่องนี้ : %s (%s)\nเวอร์ชันบน GitHub : %s (%s)\nการแก้ไขล่าสุด : %s",
				res.CurrentVersion, res.CurrentCommit, res.LatestVersion, res.LatestCommit, res.CommitMessage))

			if res.UpdateAvailable && res.CanSelfUpdate {
				applyBtn.OnTapped = func() {
					applyBtn.Disable()
					statusLbl.SetText("กำลังดาวน์โหลดไฟล์อัปเดต ตรวจสอบ SHA-256 และรีสตาร์ทโปรแกรมใหม่...")
					go func() {
						ap, aErr := da.node.Updater().Apply(true)
						uiDo(func() {
							if aErr != nil {
								applyBtn.Enable()
								statusLbl.SetText("อัปเดตไม่สำเร็จ: " + aErr.Error())
								return
							}
							statusLbl.SetText(ap.Message)
						})
					}()
				}
				applyBtn.Show()
			}
		})
	}()
}
