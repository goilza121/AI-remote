/* AI-Remote Unified Host + Controller Client Runtime */
(() => {
  'use strict';

  const state = {
    myStatus: null,
    pinHidden: false,
    peers: [],
    ws: null,
    connected: false,
    remoteHost: null,
    remotePerms: null,
    currentDir: '',
    termCwd: '',
    frameCounter: 0,
    fpsLastTick: performance.now(),
    pingInterval: null,
    lastMoveSent: 0,
  };

  const el = (id) => document.getElementById(id);

  function showToast(text) {
    const box = el('toast-container');
    const node = document.createElement('div');
    node.className = 'toast';
    node.textContent = text;
    box.appendChild(node);
    setTimeout(() => node.remove(), 3200);
  }

  function formatDeviceID(raw) {
    const digits = String(raw || '').replace(/\D/g, '');
    if (digits.length !== 9) return raw || '---';
    return `${digits.slice(0, 3)} ${digits.slice(3, 6)} ${digits.slice(6, 9)}`;
  }

  function formatBytes(bytes) {
    if (!bytes || bytes < 1024) return `${bytes || 0} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  }

  function switchView(viewName) {
    document.querySelectorAll('.view-panel').forEach((p) => {
      p.classList.toggle('active', p.id === `view-${viewName}`);
    });
    document.querySelectorAll('.nav-item').forEach((btn) => {
      btn.classList.toggle('active', btn.dataset.view === viewName);
    });
    if (viewName === 'session') {
      setTimeout(() => el('remote-stage').focus(), 60);
    }
  }

  // Navigation bindings
  document.querySelectorAll('.nav-item').forEach((btn) => {
    btn.addEventListener('click', () => switchView(btn.dataset.view));
  });

  // Poll local Host status & audit logs
  async function refreshStatus() {
    try {
      const res = await fetch('/api/status');
      if (!res.ok) return;
      const data = await res.json();
      state.myStatus = data;

      el('my-device-id').textContent = data.formatted_id;
      el('my-session-pin').textContent = state.pinHidden ? '••••••' : data.session_pin;
      el('host-alias-label').textContent = `${data.alias} (${data.os}/${data.arch})`;

      const ips = (data.local_ips || []).map((ip) => `${ip}:${data.listen_port}`);
      el('host-ip-label').textContent = ips.length ? ips.join(', ') : `127.0.0.1:${data.listen_port}`;

      el('unattended-state-label').textContent = data.has_permanent_pass
        ? 'เปิดใช้งานแล้ว (พร้อมรีโมทอัตโนมัติ)'
        : 'ยังไม่เปิดใช้ (ใช้รหัส PIN)';

      el('capture-mode-badge').textContent =
        data.capture_mode === 'native' ? 'หน้าจอจริง (Native OS)' : 'หน้าจอจำลองทดสอบ (Virtual HD)';

      // WAN indicator
      const wanLed = el('wan-status-indicator');
      const wanLbl = el('wan-status-label');
      if (data.relay_connected) {
        wanLed.className = 'status-led online';
        wanLbl.textContent = 'WAN Relay: ออนไลน์';
      } else if (data.relay_url) {
        wanLed.className = 'status-led warn';
        wanLbl.textContent = 'WAN Relay: กำลังเชื่อมต่อ...';
      } else {
        wanLed.className = 'status-led';
        wanLbl.textContent = 'WAN Relay: โหมด LAN / Embedded';
      }

      renderIncomingSessions(data.active_sessions || []);
      renderAuditLogs(data.audit_logs || []);

      // Populate settings form once if unfocused
      if (document.activeElement !== el('setting-alias') && !el('setting-alias').dataset.loaded) {
        el('setting-alias').value = data.alias || '';
        el('setting-relay-url').value = data.relay_url || '';
        if (data.permissions) {
          el('perm-control').checked = !!data.permissions.allow_control;
          el('perm-files').checked = !!data.permissions.allow_files;
          el('perm-terminal').checked = !!data.permissions.allow_terminal;
          el('perm-clipboard').checked = !!data.permissions.allow_clipboard;
        }
        el('setting-alias').dataset.loaded = '1';
      }
    } catch (_) {
      // ignore transient poll error
    }
  }

  function renderIncomingSessions(list) {
    el('incoming-count').textContent = String(list.length);
    const wrap = el('incoming-sessions-list');
    if (!list.length) {
      wrap.innerHTML = '<p class="empty-hint">ยังไม่มีผู้ควบคุมเชื่อมต่อเข้ามา</p>';
      return;
    }
    wrap.innerHTML = '';
    list.forEach((sess) => {
      const row = document.createElement('div');
      row.className = 'incoming-item';
      const info = document.createElement('span');
      info.textContent = `${sess.controller_name || 'Controller'} (${sess.transport.toUpperCase()})`;
      const kickBtn = document.createElement('button');
      kickBtn.className = 'btn btn-danger btn-sm';
      kickBtn.type = 'button';
      kickBtn.textContent = 'ตัดสิทธิ์';
      kickBtn.addEventListener('click', async () => {
        await fetch('/api/sessions/kick', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ session_id: sess.session_id }),
        });
        refreshStatus();
      });
      row.append(info, kickBtn);
      wrap.appendChild(row);
    });
  }

  function renderAuditLogs(logs) {
    const box = el('audit-log-list');
    if (!logs.length) {
      box.innerHTML = '<p class="empty-hint">ยังไม่มีประวัติการเชื่อมต่อ</p>';
      return;
    }
    box.innerHTML = '';
    logs.slice(0, 20).forEach((item) => {
      const row = document.createElement('div');
      row.className = 'audit-row';
      const timeStr = new Date(item.ts).toLocaleTimeString('th-TH');
      const left = document.createElement('span');
      left.textContent = `[${item.direction === 'incoming' ? 'รับเข้า' : 'เชื่อมออก'}] ${item.peer_name || item.peer_id} — ${item.status}`;
      const right = document.createElement('span');
      right.style.color = 'var(--text-muted)';
      right.textContent = timeStr;
      row.append(left, right);
      box.appendChild(row);
    });
  }

  // Poll LAN & WAN peers
  async function refreshPeers() {
    try {
      const res = await fetch('/api/peers');
      if (!res.ok) return;
      const data = await res.json();
      state.peers = data.peers || [];
      el('peer-count-badge').textContent = String(state.peers.length);
      renderPeerLists();
    } catch (_) {
      // ignore
    }
  }

  function renderPeerLists() {
    const quick = el('quick-peers-container');
    const full = el('devices-directory-list');

    if (!state.peers.length) {
      const emptyHTML = '<p class="empty-hint">ยังไม่พบเครื่องอื่นในวง LAN หรือบน WAN Relay (คุณสามารถกดปุ่ม "ทดสอบรีโมทเครื่องตัวเอง" ด้านบนเพื่อทดสอบระบบได้ทันที)</p>';
      quick.innerHTML = emptyHTML;
      full.innerHTML = emptyHTML;
      return;
    }

    const buildPeerCard = (p) => {
      const row = document.createElement('div');
      row.className = 'peer-row';

      const main = document.createElement('div');
      main.className = 'peer-main';

      const title = document.createElement('span');
      title.className = 'peer-title';
      title.textContent = `${p.hostname} (${p.os}/${p.arch})`;

      const sub = document.createElement('span');
      sub.className = 'peer-sub';
      sub.textContent = `ID: ${formatDeviceID(p.device_id)}${p.address ? ` • ${p.address}:${p.port}` : ''}`;

      main.append(title, sub);

      const right = document.createElement('div');
      right.className = 'inline-actions';

      const badge = document.createElement('span');
      badge.className = `source-badge ${p.source === 'lan' ? 'source-lan' : 'source-wan'}`;
      badge.textContent = p.source === 'lan' ? 'LAN DIRECT' : 'WAN RELAY';

      const pickBtn = document.createElement('button');
      pickBtn.type = 'button';
      pickBtn.className = 'btn btn-secondary btn-sm';
      pickBtn.textContent = 'เลือกเครื่องนี้';
      pickBtn.addEventListener('click', () => {
        el('input-target-id').value = formatDeviceID(p.device_id);
        switchView('home');
        el('input-target-pin').focus();
      });

      right.append(badge, pickBtn);
      row.append(main, right);
      return row;
    };

    quick.innerHTML = '';
    full.innerHTML = '';
    state.peers.forEach((p) => {
      quick.appendChild(buildPeerCard(p));
      full.appendChild(buildPeerCard(p));
    });
  }

  // Host actions (Copy ID, Hide/Rotate PIN, Quick Self-Test)
  el('btn-copy-id').addEventListener('click', async () => {
    if (!state.myStatus) return;
    try {
      await navigator.clipboard.writeText(state.myStatus.formatted_id);
      showToast('คัดลอกรหัสประจำเครื่องแล้ว');
    } catch (_) {
      showToast(`รหัสเครื่อง: ${state.myStatus.formatted_id}`);
    }
  });

  el('btn-toggle-pin').addEventListener('click', () => {
    state.pinHidden = !state.pinHidden;
    el('btn-toggle-pin').textContent = state.pinHidden ? 'แสดง' : 'ซ่อน';
    if (state.myStatus) {
      el('my-session-pin').textContent = state.pinHidden ? '••••••' : state.myStatus.session_pin;
    }
  });

  el('btn-rotate-pin').addEventListener('click', async () => {
    const res = await fetch('/api/pin/rotate', { method: 'POST' });
    if (res.ok) {
      await refreshStatus();
      showToast('สุ่มรหัส One-Time PIN ใหม่เรียบร้อย');
    }
  });

  el('btn-self-test').addEventListener('click', () => {
    if (!state.myStatus) return;
    el('input-target-id').value = state.myStatus.formatted_id;
    el('input-target-pin').value = state.myStatus.session_pin;
    startRemoteSession(state.myStatus.formatted_id, state.myStatus.session_pin, 'auto');
  });

  el('btn-refresh-peers').addEventListener('click', refreshPeers);
  el('btn-refresh-devices-page').addEventListener('click', refreshPeers);

  // Settings & Permanent Password forms
  el('settings-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const payload = {
      alias: el('setting-alias').value.trim(),
      relay_url: el('setting-relay-url').value.trim(),
      permissions: {
        allow_control: el('perm-control').checked,
        allow_files: el('perm-files').checked,
        allow_terminal: el('perm-terminal').checked,
        allow_clipboard: el('perm-clipboard').checked,
      },
    };
    const res = await fetch('/api/settings', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });
    if (res.ok) {
      el('settings-save-feedback').textContent = 'บันทึกเรียบร้อยแล้ว';
      setTimeout(() => (el('settings-save-feedback').textContent = ''), 2500);
      refreshStatus();
      setTimeout(refreshPeers, 800);
    }
  });

  el('password-form').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const pw = el('setting-permanent-pass').value;
    const res = await fetch('/api/password', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ password: pw }),
    });
    if (res.ok) {
      el('setting-permanent-pass').value = '';
      el('password-save-feedback').textContent = pw ? 'เปิดใช้รหัสผ่านถาวรแล้ว' : 'ปิดรหัสผ่านถาวรแล้ว';
      setTimeout(() => (el('password-save-feedback').textContent = ''), 2500);
      refreshStatus();
    }
  });

  // Connect Form Submission
  el('connect-form').addEventListener('submit', (ev) => {
    ev.preventDefault();
    const target = el('input-target-id').value.trim();
    const pin = el('input-target-pin').value.trim();
    const mode = el('select-route-mode').value;
    startRemoteSession(target, pin, mode);
  });

  function sendWS(type, payload) {
    if (!state.ws || state.ws.readyState !== WebSocket.OPEN) return;
    state.ws.send(
      JSON.stringify({
        type,
        ts: Date.now(),
        payload,
      })
    );
  }

  function setConnectError(msg) {
    const banner = el('connect-error-banner');
    if (!msg) {
      banner.classList.add('hidden');
      banner.textContent = '';
    } else {
      banner.textContent = msg;
      banner.classList.remove('hidden');
    }
  }

  function startRemoteSession(target, pin, mode) {
    disconnectSession(false);
    setConnectError('');

    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const wsURL = `${proto}//${location.host}/ws/controller?target=${encodeURIComponent(target)}&mode=${encodeURIComponent(mode)}`;
    const ws = new WebSocket(wsURL);
    ws.binaryType = 'arraybuffer';
    state.ws = ws;

    const btn = el('btn-connect-submit');
    btn.disabled = true;
    btn.textContent = 'กำลังเชื่อมต่อเครื่องปลายทาง...';

    ws.addEventListener('open', () => {
      sendWS('auth_request', {
        target_id: target,
        pin,
        controller_name: state.myStatus ? state.myStatus.alias : 'Web Controller',
        controller_id: state.myStatus ? state.myStatus.device_id : '000000000',
      });
    });

    ws.addEventListener('message', (ev) => {
      if (ev.data instanceof ArrayBuffer) {
        renderBinaryScreenFrame(ev.data);
        return;
      }
      try {
        const env = JSON.parse(ev.data);
        handleControlEnvelope(env);
      } catch (_) {
        // ignore malformed message
      }
    });

    ws.addEventListener('close', () => {
      btn.disabled = false;
      btn.textContent = 'เชื่อมต่อและเริ่มควบคุมหน้าจอ';
      if (state.connected) {
        showToast('สิ้นสุดเซสชันรีโมทแล้ว');
        disconnectSession(false);
      }
    });

    ws.addEventListener('error', () => {
      btn.disabled = false;
      btn.textContent = 'เชื่อมต่อและเริ่มควบคุมหน้าจอ';
    });
  }

  function handleControlEnvelope(env) {
    const p = env.payload || {};
    switch (env.type) {
      case 'auth_response': {
        const btn = el('btn-connect-submit');
        btn.disabled = false;
        btn.textContent = 'เชื่อมต่อและเริ่มควบคุมหน้าจอ';

        if (!p.accepted) {
          setConnectError(p.reason || 'การยืนยันตัวตนถูกปฏิเสธ');
          disconnectSession(false);
          return;
        }

        state.connected = true;
        state.remoteHost = p.host;
        state.remotePerms = p.permissions;

        el('nav-btn-session').classList.remove('hidden');
        el('session-host-title').textContent = `${p.host.hostname} (${formatDeviceID(p.host.device_id)})`;
        el('session-overlay-msg').classList.remove('hidden');

        // Populate monitors
        const sel = el('session-display-select');
        sel.innerHTML = '';
        (p.host.displays || []).forEach((d) => {
          const opt = document.createElement('option');
          opt.value = String(d.index);
          opt.textContent = d.name;
          sel.appendChild(opt);
        });

        switchView('session');
        startSessionTelemetry();
        showToast(`เชื่อมต่อกับ ${p.host.hostname} สำเร็จ`);
        break;
      }

      case 'pong': {
        if (typeof env.payload === 'number') {
          const rtt = Math.max(1, Date.now() - env.payload);
          el('session-latency-badge').textContent = `${rtt} ms`;
        }
        break;
      }

      case 'file_list_response': {
        renderRemoteFiles(p);
        break;
      }

      case 'file_upload': {
        if (p.error) {
          el('file-transfer-status').textContent = `อัปโหลดล้มเหลว: ${p.error}`;
        } else {
          el('file-transfer-status').textContent = `ส่งไฟล์ ${p.file_name} สำเร็จ!`;
          requestRemoteDir(state.currentDir);
        }
        break;
      }

      case 'file_download_resp': {
        if (p.error) {
          showToast(`ดาวน์โหลดไม่สำเร็จ: ${p.error}`);
          return;
        }
        const bin = atob(p.data_base64);
        const bytes = new Uint8Array(bin.length);
        for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
        const blob = new Blob([bytes]);
        const url = URL.createObjectURL(blob);
        const a = document.createElement('a');
        a.href = url;
        a.download = p.file_name || 'download.bin';
        a.click();
        setTimeout(() => URL.revokeObjectURL(url), 3000);
        showToast(`ดาวน์โหลดไฟล์ ${p.file_name} เรียบร้อย`);
        break;
      }

      case 'term_output': {
        state.termCwd = p.cwd || state.termCwd;
        const term = el('terminal-output');
        term.textContent += `\n$ ${p.command}\n${p.output || '(no output)'}\n[exit ${p.exit_code}]\n`;
        term.scrollTop = term.scrollHeight;
        break;
      }

      case 'chat': {
        appendChatLine(p.sender || 'Remote', p.text || '');
        break;
      }
    }
  }

  // Fast binary JPEG decoder onto HTML5 Canvas
  const canvas = el('remote-canvas');
  const ctx2d = canvas.getContext('2d');
  let frameRenderBusy = false;

  async function renderBinaryScreenFrame(buffer) {
    const view = new DataView(buffer);
    if (view.byteLength <= 13 || view.getUint8(0) !== 0xa1) return;

    const width = view.getUint16(1, false);
    const height = view.getUint16(3, false);
    state.frameCounter++;

    if (frameRenderBusy) return;
    frameRenderBusy = true;

    try {
      const jpegSlice = new Uint8Array(buffer, 13);
      const blob = new Blob([jpegSlice], { type: 'image/jpeg' });
      const bitmap = await createImageBitmap(blob);
      if (canvas.width !== width || canvas.height !== height) {
        canvas.width = width;
        canvas.height = height;
      }
      ctx2d.drawImage(bitmap, 0, 0);
      bitmap.close();
      el('session-overlay-msg').classList.add('hidden');
    } catch (_) {
      // ignore corrupted frame
    } finally {
      frameRenderBusy = false;
    }
  }

  function startSessionTelemetry() {
    if (state.pingInterval) clearInterval(state.pingInterval);
    state.frameCounter = 0;
    state.fpsLastTick = performance.now();

    state.pingInterval = setInterval(() => {
      if (!state.connected) return;
      sendWS('ping', null);
      const now = performance.now();
      const elapsedSec = (now - state.fpsLastTick) / 1000;
      if (elapsedSec > 0) {
        const fps = Math.round(state.frameCounter / elapsedSec);
        el('session-fps-badge').textContent = `${fps} FPS`;
      }
      state.frameCounter = 0;
      state.fpsLastTick = now;
    }, 1500);
  }

  function disconnectSession(notifyPeer = true) {
    if (notifyPeer && state.connected) {
      sendWS('disconnect', null);
    }
    state.connected = false;
    if (state.pingInterval) {
      clearInterval(state.pingInterval);
      state.pingInterval = null;
    }
    if (state.ws) {
      try {
        state.ws.close();
      } catch (_) {}
      state.ws = null;
    }
    el('nav-btn-session').classList.add('hidden');
    el('session-drawer').classList.add('hidden');
    switchView('home');
    refreshStatus();
  }

  el('btn-disconnect').addEventListener('click', () => disconnectSession(true));

  // Stream Display & Quality adjustments
  function pushStreamConfig() {
    const preset = el('session-quality-select').value;
    let fps = 15;
    let quality = 68;
    let maxWidth = 1280;
    if (preset === 'high') {
      fps = 20;
      quality = 84;
      maxWidth = 1920;
    } else if (preset === 'saver') {
      fps = 8;
      quality = 48;
      maxWidth = 1024;
    }
    sendWS('screen_config', {
      display_index: parseInt(el('session-display-select').value || '0', 10),
      fps,
      quality,
      max_width: maxWidth,
      paused: false,
    });
  }

  el('session-display-select').addEventListener('change', pushStreamConfig);
  el('session-quality-select').addEventListener('change', pushStreamConfig);

  el('btn-fullscreen').addEventListener('click', () => {
    const stage = el('remote-stage');
    if (!document.fullscreenElement) {
      stage.requestFullscreen?.();
    } else {
      document.exitFullscreen?.();
    }
  });

  // Mouse & Keyboard events over Remote Canvas
  function getNormalizedCoords(ev) {
    const rect = canvas.getBoundingClientRect();
    if (!rect.width || !rect.height) return { x: 0, y: 0 };
    const x = Math.min(1, Math.max(0, (ev.clientX - rect.left) / rect.width));
    const y = Math.min(1, Math.max(0, (ev.clientY - rect.top) / rect.height));
    return { x, y };
  }

  function buttonName(btnCode) {
    if (btnCode === 2) return 'right';
    if (btnCode === 1) return 'middle';
    return 'left';
  }

  canvas.addEventListener('mousemove', (ev) => {
    if (!state.connected) return;
    const now = performance.now();
    if (now - state.lastMoveSent < 30) return;
    state.lastMoveSent = now;
    const { x, y } = getNormalizedCoords(ev);
    sendWS('mouse_move', {
      x,
      y,
      display_index: parseInt(el('session-display-select').value || '0', 10),
    });
  });

  canvas.addEventListener('mousedown', (ev) => {
    if (!state.connected) return;
    el('remote-stage').focus();
    const { x, y } = getNormalizedCoords(ev);
    sendWS('mouse_button', { x, y, button: buttonName(ev.button), action: 'down' });
  });

  canvas.addEventListener('mouseup', (ev) => {
    if (!state.connected) return;
    const { x, y } = getNormalizedCoords(ev);
    sendWS('mouse_button', { x, y, button: buttonName(ev.button), action: 'up' });
  });

  canvas.addEventListener('contextmenu', (ev) => {
    if (state.connected) ev.preventDefault();
  });

  canvas.addEventListener(
    'wheel',
    (ev) => {
      if (!state.connected) return;
      ev.preventDefault();
      sendWS('mouse_scroll', {
        delta_x: Math.sign(ev.deltaX),
        delta_y: Math.sign(ev.deltaY),
      });
    },
    { passive: false }
  );

  el('remote-stage').addEventListener('keydown', (ev) => {
    if (!state.connected) return;
    // Do not hijack typing inside drawer inputs
    if (['INPUT', 'TEXTAREA', 'SELECT'].includes(document.activeElement?.tagName)) return;
    ev.preventDefault();
    sendWS('key_event', {
      key: ev.key,
      code: ev.code,
      action: 'down',
    });
  });

  // Side Drawer Switching (Files / Terminal / Clipboard & Chat)
  function openDrawer(tab) {
    el('session-drawer').classList.remove('hidden');
    ['files', 'terminal', 'clipboard'].forEach((t) => {
      el(`drawer-tab-${t}`).classList.toggle('hidden', t !== tab);
      el(`btn-drawer-${t}`).classList.toggle('active', t === tab);
    });
    const titles = {
      files: 'จัดการและรับ-ส่งไฟล์ระยะไกล',
      terminal: 'Remote Shell / Terminal',
      clipboard: 'Clipboard Sync & แชท',
    };
    el('drawer-title').textContent = titles[tab] || 'เครื่องมือรีโมท';
    if (tab === 'files' && !state.currentDir) {
      requestRemoteDir('');
    }
  }

  el('btn-drawer-files').addEventListener('click', () => openDrawer('files'));
  el('btn-drawer-terminal').addEventListener('click', () => openDrawer('terminal'));
  el('btn-drawer-clipboard').addEventListener('click', () => openDrawer('clipboard'));
  el('btn-close-drawer').addEventListener('click', () => {
    el('session-drawer').classList.add('hidden');
    ['files', 'terminal', 'clipboard'].forEach((t) => el(`btn-drawer-${t}`).classList.remove('active'));
  });

  // Remote File Manager logic
  function requestRemoteDir(path) {
    sendWS('file_list_request', { path });
  }

  el('btn-browse-path').addEventListener('click', () => {
    requestRemoteDir(el('remote-path-input').value.trim());
  });

  el('btn-parent-path').addEventListener('click', () => {
    if (!state.currentDir) return;
    const normalized = state.currentDir.replace(/\\/g, '/');
    const idx = normalized.lastIndexOf('/');
    const parent = idx > 0 ? normalized.slice(0, idx) : '/';
    requestRemoteDir(parent);
  });

  function renderRemoteFiles(resp) {
    const listBox = el('remote-file-list');
    if (resp.error) {
      listBox.innerHTML = `<div class="file-entry"><span style="color:var(--danger)">${resp.error}</span></div>`;
      return;
    }
    state.currentDir = resp.path;
    el('remote-path-input').value = resp.path;

    const entries = resp.entries || [];
    if (!entries.length) {
      listBox.innerHTML = '<div class="file-entry"><span class="empty-hint">โฟลเดอร์ว่างเปล่า</span></div>';
      return;
    }

    listBox.innerHTML = '';
    entries.forEach((item) => {
      const row = document.createElement('div');
      row.className = 'file-entry';

      const nameBtn = document.createElement('button');
      nameBtn.type = 'button';
      nameBtn.className = `file-name-btn ${item.is_dir ? 'is-dir' : ''}`;
      nameBtn.textContent = item.is_dir ? `[DIR] ${item.name}` : item.name;

      if (item.is_dir) {
        nameBtn.addEventListener('click', () => requestRemoteDir(item.path));
        row.appendChild(nameBtn);
      } else {
        const dlBtn = document.createElement('button');
        dlBtn.type = 'button';
        dlBtn.className = 'icon-action';
        dlBtn.textContent = `ดาวน์โหลด (${formatBytes(item.size)})`;
        dlBtn.addEventListener('click', () => {
          sendWS('file_download_req', { path: item.path });
        });
        row.append(nameBtn, dlBtn);
      }
      listBox.appendChild(row);
    });
  }

  el('file-upload-input').addEventListener('change', async (ev) => {
    const file = ev.target.files?.[0];
    if (!file) return;
    el('file-transfer-status').textContent = `กำลังส่ง ${file.name}...`;

    const buf = await file.arrayBuffer();
    const bytes = new Uint8Array(buf);
    let binary = '';
    const chunk = 0x8000;
    for (let i = 0; i < bytes.length; i += chunk) {
      binary += String.fromCharCode.apply(null, bytes.subarray(i, i + chunk));
    }
    const b64 = btoa(binary);

    sendWS('file_upload', {
      target_dir: state.currentDir,
      file_name: file.name,
      size: file.size,
      data_base64: b64,
    });
    ev.target.value = '';
  });

  // Remote Terminal logic
  el('terminal-form').addEventListener('submit', (ev) => {
    ev.preventDefault();
    const cmd = el('terminal-cmd-input').value.trim();
    if (!cmd) return;
    sendWS('term_exec', { command: cmd, cwd: state.termCwd });
    el('terminal-cmd-input').value = '';
  });

  // Clipboard & Chat logic
  el('btn-push-clipboard').addEventListener('click', () => {
    const text = el('clipboard-sync-text').value;
    if (!text) return;
    sendWS('clipboard', { text });
    showToast('ซิงค์ข้อความไปยัง Clipboard ปลายทางแล้ว');
  });

  function appendChatLine(sender, text) {
    const box = el('chat-log');
    const line = document.createElement('div');
    line.innerHTML = `<strong></strong>: <span></span>`;
    line.querySelector('strong').textContent = sender;
    line.querySelector('span').textContent = text;
    box.appendChild(line);
    box.scrollTop = box.scrollHeight;
  }

  el('chat-form').addEventListener('submit', (ev) => {
    ev.preventDefault();
    const txt = el('chat-input').value.trim();
    if (!txt) return;
    const me = state.myStatus ? state.myStatus.alias : 'Controller';
    sendWS('chat', { sender: me, text: txt });
    el('chat-input').value = '';
  });

  // Initial load & periodic polling
  refreshStatus();
  refreshPeers();
  setInterval(refreshStatus, 3000);
  setInterval(refreshPeers, 4500);
})();
