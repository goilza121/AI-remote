# AI-Remote (Unified Host & Controller)

โปรแกรมรีโมททางไกลแบบครบวงจร (**รวมทั้งฝั่งผู้ควบคุม Controller และฝั่งผู้ถูกควบคุม Host ไว้ในโปรแกรมตัวเดียว**) รองรับทั้งการเชื่อมต่อความหน่วงต่ำในเครือข่ายเดียวกัน (**LAN Direct**) และการเชื่อมต่อข้ามเครือข่ายอินเทอร์เน็ต (**WAN Relay Tunnel**) พร้อมระบบรับ-ส่งไฟล์, ซิงค์ Clipboard และ Remote Terminal

---

## จุดเด่นของระบบ (Key Features)

1. **รวมผู้ควบคุม + ผู้ถูกควบคุมในไฟล์เดียว (Single-Binary Unified App):**
   ติดตั้งลงเครื่องเดียว สามารถใช้ทั้ง **เปิดรับให้คนอื่นรีโมทเข้ามา** (ด้วยรหัสเครื่อง 9 หลัก + PIN 6 หลัก) และ **รีโมทออกไปควบคุมเครื่องอื่น** ได้ทันทีโดยไม่ต้องพึ่งไลบรารีภายนอก
2. **สลับเส้นทาง LAN / WAN อัตโนมัติ (Smart Auto-Routing):**
   * **ในเครือข่าย (LAN):** ค้นหาเครื่องอัตโนมัติผ่าน UDP Broadcast (`Port 41899`) หรือระบุ `IP:Port` ตรงเพื่อความเร็วสูงสุด
   * **นอกเครือข่าย (WAN):** เชื่อมต่อผ่าน `AI-Remote Relay Server` ด้วยรหัสเครื่อง 9 หลัก ทะลุ NAT / Firewall ได้โดยไม่ต้องทำ Port Forwarding ที่ Router
3. **ความปลอดภัยครบครัน (Security & Permissions):**
   * รหัสผ่านชั่วคราว 6 หลัก (`One-Time PIN`) กดสุ่มใหม่ได้ตลอดเวลา
   * รหัสผ่านถาวร (`Unattended Access`) เก็บแบบ Salted SHA-256 Hash สำหรับรีโมทเข้าเครื่องที่ไม่มีคนเฝ้า
   * กำหนดสิทธิ์รายฟีเจอร์ได้ (เปิด/ปิด การคุมเมาส์คีย์บอร์ด, โหมดดูจออย่างเดียว, การโอนไฟล์, Terminal) พร้อม `Security Audit Log`
4. **เครื่องมือทำงานระยะไกลครบชุด:**
   * สตรีมหน้าจอแบบ Binary JPEG ความหน่วงต่ำ ปรับคุณภาพ/FPS ได้ตามความเร็วเน็ต
   * รับ-ส่งไฟล์ไปกลับพร้อมตรวจสอบความถูกต้องด้วย `SHA-256`
   * `Remote Terminal` และ `Clipboard Sync + Live Chat`
   * มีโหมด `Virtual HD Desktop` อัตโนมัติเมื่อรันบนเซิร์ฟเวอร์ที่ไม่มีหน้าจอจริง (Headless Linux / Cloud VM) เพื่อใช้ทดสอบระบบได้ทันที

---

## วิธีติดตั้งโปรแกรมสำเร็จรูป (Ready-to-Install Packages)

รันคำสั่งสร้างชุดติดตั้งสำหรับทุกระบบปฏิบัติการไว้ที่โฟลเดอร์ `dist/`:

```bash
chmod +x scripts/build-packages.sh
./scripts/build-packages.sh
```

ไฟล์พร้อมติดตั้งที่จะได้รับใน `dist/`:

| ระบบปฏิบัติการ | ไฟล์พร้อมติดตั้ง | วิธีติดตั้งและใช้งาน |
| :--- | :--- | :--- |
| **Windows (64-bit)** | `AI-Remote-Windows-Setup-0.1.0-x64.zip` หรือ `ai-remote-windows-amd64.exe` | แตกไฟล์แล้วดับเบิลคลิก `Install-AI-Remote.bat` (สร้างไอคอนบน Desktop + Start Menu + ตั้งค่า Firewall ให้อัตโนมัติ) หรือเปิด `ai-remote.exe` แบบพกพาได้เลย |
| **Ubuntu / Debian Linux** | `ai-remote_0.1.0_amd64.deb` | รัน `sudo dpkg -i dist/ai-remote_0.1.0_amd64.deb` แล้วเปิดแอป **AI-Remote** จากเมนูโปรแกรม หรือพิมพ์ `ai-remote` |
| **macOS (Apple Silicon / Intel)** | `AI-Remote-macOS-0.1.0-arm64.tar.gz` | แตกไฟล์แล้วรัน `./ai-remote-macos-arm64` |

---

## วิธีตั้งค่าเซิร์ฟเวอร์ตัวกลางสำหรับรีโมทข้ามอินเทอร์เน็ต (WAN Relay)

หากต้องการรีโมทข้ามเครือข่ายจากนอกบ้าน/นอกออฟฟิศ สามารถรัน Relay Server บน VPS หรือ Cloud ด้วย Docker เพียงคำสั่งเดียว:

```bash
cd deploy
docker compose up -d
```

จากนั้นในโปรแกรม **AI-Remote** ไปที่เมนู **ความปลอดภัย & เครือข่าย** แล้วกรอกช่อง `WAN Relay Server URL` เป็น `ws://<IP-ของ-VPS>:7090` ทั้งสองเครื่องก็จะมองเห็นและรีโมทหากันด้วยรหัส 9 หลักได้จากทุกที่ทั่วโลก

---

## โครงสร้างโปรเจกต์ (Project Structure)

```text
AI-remote/
├── cmd/
│   ├── ai-remote/          # โปรแกรมหลัก (Unified Host + Controller + Embedded UI)
│   └── ai-remote-relay/    # เซิร์ฟเวอร์ตัวกลางสำหรับเชื่อมต่อนอกเครือข่าย (WAN Relay)
├── internal/
│   ├── agent/              # ตัวจัดการเซสชัน การสลับเส้นทาง LAN/WAN และ REST APIs
│   ├── auth/               # รหัสเครื่อง 9 หลัก, OTP PIN, Unattended Password, Audit Log
│   ├── capture/            # ระบบจับภาพหน้าจอจริง (Windows/Linux/macOS) + Virtual HD Desktop
│   ├── discovery/          # ระบบค้นหาเครื่องในวง LAN อัตโนมัติ (UDP Broadcast)
│   ├── files/              # ระบบสำรวจโฟลเดอร์และรับ-ส่งไฟล์ระยะไกล
│   ├── input/              # ระบบจำลองการขยับเมาส์ คีย์บอร์ด และซิงค์ Clipboard
│   ├── protocol/           # โครงสร้างข้อมูลและโปรโตคอลการสื่อสารทั้งหมด
│   ├── relay/              # ระบบจับคู่เครื่องและ WebSocket Tunnel ข้าม NAT/Firewall
│   ├── terminal/           # ระบบรันคำสั่ง Remote Shell
│   └── ui/                 # หน้าจอโปรแกรม (HTML/CSS/JS) ที่ฝังรวมใน Binary เดียว
├── installers/             # ไฟล์ติดตั้งสำหรับ Windows (.bat shortcuts) และ Linux (.desktop / systemd)
├── deploy/                 # Dockerfile และ docker-compose.yml สำหรับ WAN Relay Server
├── scripts/                # สคริปต์ Build ตัวติดตั้งทุกแพลตฟอร์มอัตโนมัติ
└── .github/workflows/      # GitHub Actions สร้างไฟล์พร้อมติดตั้งอัตโนมัติทุกครั้งที่ Push/Release
```
