import { KEYMAP } from './keymap.js';

const $ = (s) => document.querySelector(s);
const KIND_VIDEO = 1, KIND_AUDIO = 2;
const EV = { KEY: 1, REL: 2, ABS: 3, BTN: 4, SCROLL: 5, PAD: 6, PADOFF: 7, TEXT: 8 };
// macOS browsers report Caps Lock oddly (some send keydown when it turns on
// and keyup when it turns off, some both on every press). The host expects
// one press per toggle, so the page follows the Caps Lock state instead.
const MAC_CLIENT = /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent);

// ---------- settings ----------
const defaults = { res: '1920x1080', fps: '60', bitrate: 20, codec: 'h264', audio: true, relmouse: false };
const settings = Object.assign({}, defaults, JSON.parse(localStorage.getItem('remote.settings') || '{}'));
function bindSettings() {
  for (const id of ['res', 'fps', 'codec']) {
    $('#' + id).value = settings[id];
    $('#' + id).onchange = (e) => save(id, e.target.value);
  }
  for (const id of ['audio', 'relmouse']) {
    $('#' + id).checked = settings[id];
    $('#' + id).onchange = (e) => save(id, e.target.checked);
  }
  const br = $('#bitrate');
  br.value = settings.bitrate;
  const show = () => ($('#bitrateOut').textContent = br.value + ' Mbps');
  show();
  br.oninput = () => { show(); save('bitrate', +br.value); };
}
function save(k, v) { settings[k] = v; localStorage.setItem('remote.settings', JSON.stringify(settings)); }

// ---------- host list ----------
let peersTimer;
let apiToken = ''; // guards the file endpoints, readable only by this page
const peerOS = {};
async function refreshPeers() {
  try {
    const r = await fetch('/api/peers');
    const data = await r.json();
    apiToken = data.token || apiToken;
    for (const p of data.peers || []) peerOS[p.name] = p.os;
    const s = data.self;
    $('#self').innerHTML = s && s.name ? `这台电脑：<b>${esc(s.name)}</b>（${esc(s.ip)}）` : '正在加入网络…';
    const hosts = (data.peers || []).filter((p) => p.host);
    $('#empty').hidden = hosts.length > 0;
    waker.look(hosts);
    showHosts(hosts);
  } catch (e) {
    $('#self').textContent = '客户端已经关闭，请重新打开 Remote';
  }
}
// Cards stay in place between updates: the keyboard focus survives, and a
// screen that lights up or goes dark is seen doing so.
const cards = new Map(); // host key -> button
function showHosts(hosts) {
  const box = $('#hosts');
  hosts.forEach((p, i) => {
    let b = cards.get(p.key);
    if (!b) cards.set(p.key, (b = newCard()));
    fillCard(b, p);
    if (box.children[i] !== b) box.insertBefore(b, box.children[i] || null);
  });
  const known = new Set(hosts.map((p) => p.key));
  for (const [k, b] of cards) if (!known.has(k)) { b.remove(); cards.delete(k); }
}
function newCard() {
  const b = document.createElement('button');
  b.innerHTML = `<span class="glass"><span class="glass-top"><span class="os"></span><span class="ip"></span></span>
    <span><span class="glass-name"></span><span class="glass-say">${icon('power')}<span class="say"></span></span></span></span>`;
  return b;
}
function fillCard(b, p) {
  const waking = waker.waiting.has(p.name);
  const canWake = !p.online && !!p.wake?.length;
  const ms = Math.round((p.path?.latency || 0) / 1e6);
  const say = p.online ? (p.path?.direct ? `可以连接，延迟 ${ms < 1 ? '不到 1' : ms} 毫秒` : '可以连接')
    : waking ? `正在唤醒… ${waker.seconds(p.name)} 秒`
    : canWake ? (p.os === 'darwin' ? '离线，点击唤醒' : '离线，点击开机') : '离线';
  const set = (sel, text) => { const e = b.querySelector(sel); if (e.textContent !== text) e.textContent = text; };
  set('.os', osName(p.os));
  set('.ip', p.ip || '');
  set('.glass-name', p.name);
  set('.say', say);
  b.querySelector('.i').toggleAttribute('hidden', !canWake || waking);
  b.className = 'monitor host' + (p.online ? ' on' : waking ? ' waking' : canWake ? ' can-wake' : '');
  b.disabled = !p.online && (!canWake || waking);
  b.title = p.online ? `连接 ${p.name}` : canWake ? '通过网络唤醒这台主机（睡眠，或者关机且主板支持）' : '';
  b.onclick = () => (p.online ? startSession(p.name) : waker.wake(p));
}
// ---------- waking hosts (Wake-on-LAN) ----------
const waker = {
  waiting: new Map(), // host name -> when it was called
  LIMIT: 180e3,
  seconds(name) { return Math.round((Date.now() - this.waiting.get(name)) / 1000); },
  say(text, bad) {
    const n = $('#wakeNote');
    n.textContent = text; n.hidden = !text; n.classList.toggle('bad', !!bad);
  },
  async wake(p) {
    this.waiting.set(p.name, Date.now());
    this.say(`正在唤醒 ${p.name}…`);
    refreshPeers();
    try {
      const r = await fetch('/api/wake?' + qs({ host: p.name }), { method: 'POST', headers: { 'X-Remote-Token': apiToken } });
      if (!r.ok) throw new Error('没能发出唤醒信号：' + (await r.text()).trim());
      const d = await r.json();
      if (!d.reached) {
        throw new Error(`没有设备能唤醒 ${p.name}：唤醒信号只能从它所在的局域网里发出，那里要有一台开着的、加入了网络的设备。`);
      }
      const from = [...(d.here ? ['本机'] : []), ...(d.coordinator ? ['协调服务器'] : []), ...(d.via || [])].join('、');
      if (this.waiting.has(p.name)) this.say(`已从 ${from} 发出唤醒信号，正在等 ${p.name} 上线。从睡眠中醒来要几秒，开机要一两分钟。`);
    } catch (e) {
      this.waiting.delete(p.name);
      this.say(e.message, true);
    }
    refreshPeers();
  },
  // look is called with every new list of hosts.
  look(hosts) {
    for (const [name, since] of this.waiting) {
      const p = hosts.find((h) => h.name === name);
      if (p?.online) {
        this.waiting.delete(name);
        this.say(`${name} 已上线，点一下就能连接。`);
      } else if (Date.now() - since > this.LIMIT) {
        this.waiting.delete(name);
        this.say(`${name} 没有反应。请检查它的网线和电源，以及网络唤醒设置：` + (p?.os === 'darwin'
          ? 'Mac 只能从睡眠中唤醒，关机后不行；笔记本要接着电源。'
          : '关机后也要能唤醒的话，主板 BIOS 里的 Wake on LAN 要打开。'), true);
      }
    }
  },
};
const icon = (name, cls = '') => `<svg class="i ${cls}" aria-hidden="true"><use href="#i-${name}"/></svg>`;
const osName = (o) => ({ windows: 'Windows', linux: 'Linux', darwin: 'macOS' }[o] || o || '');
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

// ---------- session ----------
let sess = null;

async function startSession(hostName) {
  let codec = settings.codec;
  if (codec === 'h264' && !(await h264Supported())) {
    codec = 'jpeg';
    toast('这里不能解码 H.264，已改用 JPEG 兼容模式。更新系统后画面会更流畅。', 8000);
  }
  const [w, h] = settings.res.split('x').map(Number);
  sess = new Session(hostName, {
    codec, width: w, height: h, fps: +settings.fps, bitrate_kbps: settings.bitrate * 1000, quality: 70,
  }, settings.audio, settings.relmouse);
}

async function h264Supported() {
  if (!('VideoDecoder' in window)) return false;
  try {
    const r = await VideoDecoder.isConfigSupported({ codec: 'avc1.42E01F' });
    return r.supported;
  } catch { return false; }
}

class Session {
  constructor(host, video, audio, relMouse) {
    this.host = host;
    this.relMouse = relMouse;
    this.canvas = $('#screen');
    this.ctx2d = this.canvas.getContext('2d', { alpha: false, desynchronized: true });
    this.held = new Set();
    this.btns = new Set();
    this.stats = { decoded: 0, decodeMs: 0, net: {} };
    this.pending = new Map(); // pts -> receive time (decode latency)
    $('#home').hidden = true;
    $('#stream').hidden = false;
    $('#streamName').textContent = host;
    this.setStatus(reconnect.until ? '连接断开，正在重新连接…' : '正在连接 ' + host + '…');
    this.updateMouseBtn();
    clearInterval(peersTimer);

    if (audio) {
      try { this.audio = new AudioPlayer(); } catch (e) { console.warn('audio disabled', e); }
    }
    this.video = video.codec === 'h264' ? new H264Player(this) : new JPEGPlayer(this);

    const ws = (this.ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/session`));
    ws.binaryType = 'arraybuffer';
    const display = (settings.displays || {})[host] || 0;
    ws.onopen = () => ws.send(JSON.stringify({ type: 'connect', host, video, audio, display, pcm: !!this.audio?.pcm }));
    ws.onmessage = (e) => (typeof e.data === 'string' ? this.onControl(JSON.parse(e.data)) : this.onData(e.data));
    ws.onclose = () => this.end(this.lastError || '连接已关闭');

    this.installInput();
    this.statsTimer = setInterval(() => this.renderStats(), 1000);
    this.showStats = false;
    $('#btnStats').setAttribute('aria-pressed', false);
  }

  send(obj) { if (this.ws.readyState === 1) this.ws.send(JSON.stringify(obj)); }
  setStatus(s) { $('#status').textContent = s || ''; }

  onControl(m) {
    switch (m.type) {
      case 'status': break;
      case 'hello':
        $('#streamName').textContent = m.host;
        this.setStatus(m.paired ? '正在启动串流…' : '');
        this.features = new Set(m.features || []);
        this.onHello(m);
        break;
      case 'clipboard': this.gotClipboard(m.text); break;
      case 'pair_required': pinDialog.open(this); break;
      case 'pair_failed': pinDialog.error(explain(m.error) || 'PIN 不对'); break;
      case 'paired': pinDialog.close(); this.setStatus('配对成功，正在启动串流…'); break;
      case 'started': this.setStatus('等待画面…'); break;
      case 'stats': this.stats.net = m; break;
      case 'notice': this.setNotice(m.notice); break;
      case 'error': this.lastError = m.error; this.setStatus(explain(m.error)); break;
    }
  }

  onData(buf) {
    const dv = new DataView(buf);
    const kind = dv.getUint8(0);
    if (kind === KIND_VIDEO) {
      const flags = dv.getUint8(1);
      const pts = Number(dv.getBigUint64(6));
      const data = new Uint8Array(buf, 14);
      this.video.push((flags & 1) === 1, pts, data);
    } else if (kind === KIND_AUDIO && this.audio) {
      this.audio.push(new Uint8Array(buf, 14), Number(dv.getBigUint64(6)));
    }
  }

  // The host can say why the picture stands still.
  setNotice(code) {
    if (code === 'input_permission') {
      toast('主机还没有“辅助功能”权限，键盘和鼠标不起作用。请在那台 Mac 的 系统设置 → 隐私与安全性 → 辅助功能 里打开 Remote。', 12000);
      return;
    }
    const text = {
      secure_desktop: '主机正显示锁屏、登录界面或管理员确认框，现在的运行方式看不到它。\n在主机上处理完会自动恢复；想远程也能操作，请在主机上用 remote install host 装成系统服务。',
      screen_permission: '主机还没有“屏幕录制”权限，看不到画面。\n请在那台 Mac 的 系统设置 → 隐私与安全性 → 屏幕录制（录屏与系统录音）里打开 Remote，打开后会自动恢复。',
    }[code] || '';
    $('#notice').textContent = text;
    $('#notice').hidden = !text;
  }

  requestKeyframe() { this.send({ type: 'idr' }); }

  onHello(m) {
    const ds = m.displays || [], sel = $('#display');
    sel.hidden = ds.length < 2;
    sel.replaceChildren(new Option('默认显示器', 0), ...ds.map((d, i) =>
      new Option(`显示器 ${i + 1}（${d.primary ? '主，' : ''}${d.w}×${d.h}）`, i + 1)));
    sel.value = m.display > 0 && m.display <= ds.length ? m.display : 0;
    sel.onchange = () => this.switchDisplay(+sel.value);
    buildKeysMenu(this, peerOS[this.host], this.features);
    $('#btnClip').hidden = !this.features.has('clipboard');
    $('#btnFiles').hidden = !this.features.has('files');
    if (this.features.has('clipboard')) this.startClipboard();
  }

  switchDisplay(n) {
    save('displays', Object.assign({}, settings.displays, { [this.host]: n }));
    this.releaseAll();
    this.video.reset();
    this.setStatus('正在切换显示器…');
    this.send({ type: 'display', display: n });
    this.canvas.focus();
  }

  // ----- clipboard -----
  // Chromium browsers let a focused page read the clipboard once the user
  // allowed it, so changes sync both ways on their own. Elsewhere reading
  // needs a click: the toolbar button sends the local clipboard.
  async startClipboard() {
    this.clipLast = null;
    this.clipPending = null;
    let auto = false;
    try { auto = (await navigator.permissions.query({ name: 'clipboard-read' })).state !== 'denied'; } catch {}
    if (!navigator.clipboard?.readText) auto = false;
    this.clipAuto = auto;
    const tick = () => { if (document.hasFocus()) { if (this.clipAuto) this.pushClipboard(); this.flushClipboard(); } };
    window.addEventListener('focus', tick);
    this.cleanup.push(() => window.removeEventListener('focus', tick));
    this.clipTimer = setInterval(tick, 1000);
  }
  async pushClipboard(manual) {
    try {
      const t = await navigator.clipboard.readText();
      if (t && t.length <= 512 * 1024 && (manual || t !== this.clipLast)) {
        this.clipLast = t;
        this.send({ type: 'clipboard', text: t });
        if (manual) toast('已把本机剪贴板发送到主机');
      }
    } catch (e) {
      if (manual) toast('不能读取剪贴板：' + e.message);
      else this.clipAuto = false; // denied: stop asking every second
    }
  }
  gotClipboard(t) {
    if (t === this.clipLast) return;
    this.clipLast = t;
    this.clipPending = t;
    this.flushClipboard();
  }
  async flushClipboard() {
    const t = this.clipPending;
    if (t == null || !document.hasFocus()) return;
    try { await navigator.clipboard.writeText(t); if (this.clipPending === t) this.clipPending = null; } catch {}
  }

  draw(src, w, h, pts) {
    if (this.canvas.width !== w || this.canvas.height !== h) {
      this.canvas.width = w;
      this.canvas.height = h;
    }
    this.ctx2d.drawImage(src, 0, 0, w, h);
    this.stats.decoded++;
    if (!this.streamed) { this.streamed = true; reconnect.done(); }
    const t = this.pending.get(pts);
    if (t !== undefined) {
      this.stats.decodeMs = this.stats.decodeMs * 0.9 + (performance.now() - t) * 0.1;
      this.pending.delete(pts);
    }
    if (this.pending.size > 200) this.pending.clear();
    if ($('#status').textContent) this.setStatus('');
  }

  renderStats() {
    const n = this.stats.net, el = $('#stats');
    const fps = this.stats.decoded; this.stats.decoded = 0;
    el.hidden = !this.showStats;
    if (!this.showStats) return;
    const rows = [
      ['主机', this.host],
      ['路径', n.path === 'relay' ? '中继' : (n.path || '-').replace('direct', '直连')],
      ['往返延迟', n.rtt_ms != null ? n.rtt_ms.toFixed(1) + ' ms' : '-'],
      ['帧率', `收到 ${n.fps != null ? n.fps.toFixed(0) : '-'}，显示 ${fps}`],
      ['码率', n.kbps != null ? (n.kbps / 1000).toFixed(1) + ' Mbps' : '-'],
      ['解码耗时', this.stats.decodeMs.toFixed(1) + ' ms'],
      ['FEC 修复', `${n.recovered ?? 0}，丢帧 ${n.lost ?? 0}，跳过 ${n.skipped ?? 0}`],
      ['画面', `${this.canvas.width}×${this.canvas.height}，${this.video.codecName || ''}`],
    ];
    el.innerHTML = rows.map(([k, v]) => `<span>${k}</span><span>${esc(v)}</span>`).join('');
  }

  // ----- input -----
  sendInput(bytes) { if (this.ws.readyState === 1) this.ws.send(bytes); }

  ev(type, fill, len) {
    const b = new Uint8Array(2 + len);
    b[0] = 1 + len; b[1] = type;
    fill(new DataView(b.buffer, 2));
    this.sendInput(b);
  }
  key(code, down) {
    if (down) this.held.add(code); else this.held.delete(code);
    this.ev(EV.KEY, (d) => { d.setUint16(0, code); d.setUint8(2, down ? 1 : 0); }, 3);
  }
  tap(code) { this.key(code, true); this.key(code, false); }
  // syncCaps presses Caps Lock on the host when the local state changed.
  syncCaps(e) {
    const on = e.getModifierState('CapsLock');
    if (on !== (this.capsSent || false)) { this.capsSent = on; this.tap(58); }
  }
  // combo presses keys in order and releases them in reverse.
  combo(codes) {
    this.releaseAll();
    codes.forEach((c) => this.key(c, true));
    [...codes].reverse().forEach((c) => this.key(c, false));
  }
  // typeText sends text as characters (works with any host keyboard layout).
  typeText(text) {
    const enc = new TextEncoder();
    let chunk = '';
    const flush = () => {
      if (!chunk) return;
      const b = enc.encode(chunk);
      this.ev(EV.TEXT, (d) => b.forEach((v, i) => d.setUint8(i, v)), b.length);
      chunk = '';
    };
    for (const ch of text.replace(/\0/g, '')) {
      if (enc.encode(chunk + ch).length > 250) flush();
      chunk += ch;
    }
    flush();
  }
  button(btn, down) {
    if (down) this.btns.add(btn); else this.btns.delete(btn);
    this.ev(EV.BTN, (d) => { d.setUint8(0, btn); d.setUint8(1, down ? 1 : 0); }, 2);
  }
  releaseAll() {
    for (const k of [...this.held]) this.key(k, false);
    for (const b of [...this.btns]) this.button(b, false);
  }

  absPos(e) {
    const r = this.canvas.getBoundingClientRect();
    const cw = this.canvas.width || 16, ch = this.canvas.height || 9;
    const s = Math.min(r.width / cw, r.height / ch);
    const vw = cw * s, vh = ch * s, ox = r.left + (r.width - vw) / 2, oy = r.top + (r.height - vh) / 2;
    const x = Math.min(Math.max((e.clientX - ox) / vw, 0), 1), y = Math.min(Math.max((e.clientY - oy) / vh, 0), 1);
    return [Math.round(x * 65535), Math.round(y * 65535)];
  }

  installInput() {
    const c = this.canvas, on = (t, ev, fn, o) => { t.addEventListener(ev, fn, o); this.cleanup.push(() => t.removeEventListener(ev, fn, o)); };
    this.cleanup = [];
    let lastMove = 0;

    on(window, 'keydown', (e) => {
      if (modalOpen()) return;
      if (e.ctrlKey && e.altKey && e.shiftKey && this.hotkey(e.code)) { e.preventDefault(); return; }
      const code = KEYMAP[e.code];
      if (code === 58 && MAC_CLIENT) { e.preventDefault(); this.syncCaps(e); return; }
      if (code) { e.preventDefault(); if (!e.repeat || this.held.has(code)) this.key(code, true); }
    });
    on(window, 'keyup', (e) => {
      if (modalOpen()) return;
      const code = KEYMAP[e.code];
      if (code === 58 && MAC_CLIENT) { e.preventDefault(); this.syncCaps(e); return; }
      if (code) { e.preventDefault(); if (this.held.has(code)) this.key(code, false); }
    });
    on(window, 'blur', () => this.releaseAll());
    on(document, 'visibilitychange', () => { if (document.hidden) this.releaseAll(); });

    on(c, 'mousemove', (e) => {
      if (this.relMouse) {
        if (document.pointerLockElement !== c) return;
        const dx = Math.max(-32768, Math.min(32767, e.movementX)), dy = Math.max(-32768, Math.min(32767, e.movementY));
        if (dx || dy) this.ev(EV.REL, (d) => { d.setInt16(0, dx); d.setInt16(2, dy); }, 4);
      } else {
        const now = performance.now();
        if (now - lastMove < 4) return; // ~250 Hz is plenty
        lastMove = now;
        const [x, y] = this.absPos(e);
        this.ev(EV.ABS, (d) => { d.setUint16(0, x); d.setUint16(2, y); }, 4);
      }
    });
    on(c, 'mousedown', (e) => {
      e.preventDefault();
      c.focus();
      if (this.relMouse && document.pointerLockElement !== c) { c.requestPointerLock({ unadjustedMovement: true })?.catch?.(() => c.requestPointerLock()); return; }
      const map = [0, 1, 2, 3, 4];
      if (map[e.button] !== undefined) this.button(map[e.button], true);
    });
    on(window, 'mouseup', (e) => { if ([0, 1, 2, 3, 4].includes(e.button) && this.btns.has(e.button)) this.button(e.button, false); });
    on(c, 'contextmenu', (e) => e.preventDefault());
    on(c, 'wheel', (e) => {
      e.preventDefault();
      const unit = e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? 800 : 1; // lines / pages -> px
      const k = 1.2; // ~100px per notch in browsers -> 120 per notch on the wire
      const dx = Math.round(e.deltaX * unit * k), dy = Math.round(-e.deltaY * unit * k);
      const cl = (v) => Math.max(-32768, Math.min(32767, v));
      if (dx || dy) this.ev(EV.SCROLL, (d) => { d.setInt16(0, cl(dx)); d.setInt16(2, cl(dy)); }, 4);
    }, { passive: false });

    // Touch: act as an absolute mouse (tap = click, drag = drag).
    on(c, 'touchstart', (e) => {
      e.preventDefault();
      const t = e.changedTouches[0], [x, y] = this.absPos(t);
      this.ev(EV.ABS, (d) => { d.setUint16(0, x); d.setUint16(2, y); }, 4);
      this.button(0, true);
    }, { passive: false });
    on(c, 'touchmove', (e) => {
      e.preventDefault();
      const [x, y] = this.absPos(e.changedTouches[0]);
      this.ev(EV.ABS, (d) => { d.setUint16(0, x); d.setUint16(2, y); }, 4);
    }, { passive: false });
    on(c, 'touchend', (e) => { e.preventDefault(); this.button(0, false); }, { passive: false });

    // Gamepads (W3C standard mapping), polled.
    this.padState = [];
    this.padTimer = setInterval(() => this.pollPads(), 8);

    // Toolbar.
    $('#btnQuit').onclick = () => { reconnect.cancel(); this.stop(); };
    $('#btnStats').onclick = () => this.toggleStats();
    $('#btnFull').onclick = () => this.toggleFullscreen();
    $('#btnMouse').onclick = () => this.toggleMouse();
    $('#btnKeys').onclick = (e) => { e.stopPropagation(); toggleKeysMenu(); };
    on(window, 'mousedown', (e) => { if (!$('#keysMenu').contains(e.target) && !$('#btnKeys').contains(e.target)) toggleKeysMenu(false); });
    // Touch screens have no pointer to move to the top edge.
    $('#barGrip').onclick = () => $('#bar').classList.add('pinned');
    on(c, 'touchstart', () => { toggleKeysMenu(false); $('#bar').classList.remove('show'); });
    $('#btnFiles').onclick = () => { this.releaseAll(); fileBrowser.open(this); };
    // Drop files on the picture: upload to the host's Downloads folder.
    on(c, 'dragover', (e) => { if (this.features?.has('files')) { e.preventDefault(); e.dataTransfer.dropEffect = 'copy'; } });
    on(c, 'drop', (e) => {
      e.preventDefault();
      if (this.features?.has('files') && e.dataTransfer.files.length) uploadFiles(this.host, '', [...e.dataTransfer.files]);
    });
    $('#btnClip').onclick = async () => { await this.pushClipboard(true); this.flushClipboard(); c.focus(); };
    let barTimer;
    on(window, 'mousemove', (e) => {
      if (document.pointerLockElement) return;
      const bar = $('#bar');
      if (e.clientY < 60) { bar.classList.add('show'); clearTimeout(barTimer); barTimer = setTimeout(() => bar.classList.remove('show'), 1500); }
    });
    c.tabIndex = 0;
    c.focus();
  }

  pollPads() {
    const pads = navigator.getGamepads ? navigator.getGamepads() : [];
    for (let i = 0; i < 4; i++) {
      const p = pads[i];
      if (!p || !p.connected) {
        if (this.padState[i]) { this.padState[i] = null; this.ev(EV.PADOFF, (d) => d.setUint8(0, i), 1); }
        continue;
      }
      let buttons = 0;
      p.buttons.forEach((b, j) => { if (b.pressed && j < 17) buttons |= 1 << j; });
      const ax = (v) => Math.max(-32768, Math.min(32767, Math.round((v || 0) * 32767)));
      const dz = (v) => (Math.abs(v || 0) < 0.08 ? 0 : v);
      const st = [buttons >>> 0, ax(dz(p.axes[0])), ax(dz(p.axes[1])), ax(dz(p.axes[2])), ax(dz(p.axes[3])),
        Math.round((p.buttons[6]?.value || 0) * 255), Math.round((p.buttons[7]?.value || 0) * 255)];
      const key = st.join(',');
      if (this.padState[i] === key) continue;
      this.padState[i] = key;
      this.ev(EV.PAD, (d) => {
        d.setUint8(0, i); d.setUint32(1, st[0]);
        d.setInt16(5, st[1]); d.setInt16(7, st[2]); d.setInt16(9, st[3]); d.setInt16(11, st[4]);
        d.setUint8(13, st[5]); d.setUint8(14, st[6]);
      }, 15);
    }
  }

  hotkey(code) {
    switch (code) {
      case 'KeyQ': this.releaseAll(); this.stop(); return true;
      case 'KeyS': this.releaseAll(); this.toggleStats(); return true;
      case 'KeyM': this.releaseAll(); this.toggleMouse(); return true;
      case 'KeyX': this.releaseAll(); this.toggleFullscreen(); return true;
    }
    return false;
  }
  toggleStats() { this.showStats = !this.showStats; $('#btnStats').setAttribute('aria-pressed', this.showStats); this.renderStats(); }
  toggleMouse() {
    this.relMouse = !this.relMouse;
    if (!this.relMouse && document.pointerLockElement) document.exitPointerLock();
    this.updateMouseBtn();
    if (this.relMouse) toast('点一下画面，锁定指针');
  }
  updateMouseBtn() {
    $('#mouseMode').textContent = this.relMouse ? '游戏鼠标' : '普通鼠标';
    $('#btnMouse').setAttribute('aria-pressed', this.relMouse);
    $('#stream').classList.toggle('relmouse', this.relMouse);
  }
  async toggleFullscreen() {
    if (document.fullscreenElement) { document.exitFullscreen(); return; }
    await $('#stream').requestFullscreen().catch(() => {});
    // Capture system keys (Esc, Alt+Tab-like, Win) where the browser allows it.
    if (navigator.keyboard && navigator.keyboard.lock) navigator.keyboard.lock().catch(() => {});
  }

  stop() { this.quit = true; this.send({ type: 'stop' }); this.ws.close(); }

  end(reason) {
    if (this.ended) return;
    this.ended = true;
    this.releaseAll();
    this.cleanup.forEach((f) => f());
    clearInterval(this.padTimer);
    clearInterval(this.statsTimer);
    clearInterval(this.clipTimer);
    this.video.close();
    this.audio?.close();
    pinDialog.close();
    fileBrowser.close();
    askDialog.close();
    toggleKeysMenu(false);
    this.setNotice('');
    sess = null;
    if (reconnect.after(this, reason)) return;
    if (document.pointerLockElement) document.exitPointerLock();
    if (document.fullscreenElement) document.exitFullscreen();
    $('#stream').hidden = true;
    $('#home').hidden = false;
    refreshPeers();
    clearInterval(peersTimer);
    peersTimer = setInterval(refreshPeers, 3000);
    if (reason && reason !== '连接已关闭') ask({ title: `和 ${this.host} 的连接结束了`, text: explain(reason), ok: '知道了', cancel: false });
  }
}

// ---------- reconnecting ----------
// A stream that breaks off (the network changed, the host restarted or
// another user took over its screen) is picked up again by itself for two
// minutes. The last picture stays up meanwhile.
const reconnect = {
  until: 0, timer: 0,
  // after decides what happens when a session has ended; true: another one
  // is on its way.
  after(s, reason) {
    if (s.quit) { this.done(); return false; }
    const lost = reason === 'connection to host lost' || reason === '连接已关闭';
    if (s.streamed && lost) this.until = Date.now() + 120000;
    if (!reason || !this.until || Date.now() > this.until || !(lost || /^(cannot reach host|unknown host|bad hello)/.test(reason))) {
      this.done();
      return false;
    }
    s.setStatus('连接断开，正在重新连接…');
    this.timer = setTimeout(() => { this.timer = 0; startSession(s.host); }, s.streamed ? 500 : 2000);
    return true;
  },
  done() { this.until = 0; clearTimeout(this.timer); this.timer = 0; },
  // cancel gives up waiting for the next attempt.
  cancel() {
    if (!this.timer) return;
    this.done();
    if (document.fullscreenElement) document.exitFullscreen();
    $('#stream').hidden = true;
    $('#home').hidden = false;
    refreshPeers();
    clearInterval(peersTimer);
    peersTimer = setInterval(refreshPeers, 3000);
  },
};

// ---------- video ----------
class H264Player {
  constructor(s) {
    this.s = s; this.dec = null; this.codec = ''; this.waitKey = true;
  }
  get codecName() { return 'H.264 ' + this.codec; }
  configure(codec) {
    if (this.dec && this.dec.state !== 'closed') this.dec.close();
    this.codec = codec;
    this.dec = new VideoDecoder({
      output: (f) => { this.s.draw(f, f.displayWidth, f.displayHeight, f.timestamp); f.close(); },
      error: (e) => { console.warn('decoder error', e); this.waitKey = true; this.dec = null; this.s.requestKeyframe(); },
    });
    this.dec.configure({ codec, optimizeForLatency: true, hardwareAcceleration: 'no-preference' });
  }
  push(key, pts, data) {
    if (key) {
      const c = spsCodec(data);
      if (c && (!this.dec || this.dec.state === 'closed' || c !== this.codec)) this.configure(c);
    }
    if (!this.dec || this.dec.state !== 'configured') return;
    if (this.waitKey && !key) return;
    if (!key && this.dec.decodeQueueSize > 4) { this.waitKey = true; this.s.requestKeyframe(); return; }
    this.waitKey = false;
    this.s.pending.set(pts, performance.now());
    this.dec.decode(new EncodedVideoChunk({ type: key ? 'key' : 'delta', timestamp: pts, data }));
  }
  close() { if (this.dec && this.dec.state !== 'closed') this.dec.close(); }
  reset() { this.close(); this.dec = null; this.codec = ''; this.waitKey = true; }
}

// avc1.PPCCLL from the SPS NAL in an Annex B keyframe.
function spsCodec(b) {
  for (let i = 0; i + 7 < b.length; i++) {
    if (b[i] === 0 && b[i + 1] === 0 && b[i + 2] === 1 && (b[i + 3] & 0x1f) === 7) {
      const h = (v) => v.toString(16).padStart(2, '0');
      return 'avc1.' + h(b[i + 4]) + h(b[i + 5]) + h(b[i + 6]);
    }
  }
  return null;
}

class JPEGPlayer {
  constructor(s) { this.s = s; this.busy = 0; }
  get codecName() { return 'JPEG'; }
  push(key, pts, data) {
    if (this.busy > 2) return;
    this.busy++;
    this.s.pending.set(pts, performance.now());
    createImageBitmap(new Blob([data], { type: 'image/jpeg' }))
      .then((bmp) => { this.s.draw(bmp, bmp.width, bmp.height, pts); bmp.close(); })
      .catch(() => {})
      .finally(() => this.busy--);
  }
  close() {}
  reset() {}
}

// ---------- audio ----------
class AudioPlayer {
  constructor() {
    // Without a decoder in the page our program decodes: 32-bit samples then.
    this.pcm = !('AudioDecoder' in window);
    this.ctx = new AudioContext({ sampleRate: 48000, latencyHint: 'interactive' });
    this.next = 0;
    if (this.pcm) return;
    this.dec = new AudioDecoder({ output: (d) => this.play(d), error: (e) => console.warn('audio', e) });
    this.dec.configure({ codec: 'opus', sampleRate: 48000, numberOfChannels: 2 });
  }
  push(data, pts) {
    if (this.pcm) return this.playPCM(data);
    if (this.dec.state !== 'configured') return;
    this.dec.decode(new EncodedAudioChunk({ type: 'key', timestamp: pts, data }));
  }
  play(d) {
    const n = d.numberOfFrames, ch = d.numberOfChannels;
    const buf = this.ctx.createBuffer(ch, n, d.sampleRate);
    for (let c = 0; c < ch; c++) {
      const tmp = new Float32Array(n);
      d.copyTo(tmp, { planeIndex: c, format: 'f32-planar' });
      buf.copyToChannel(tmp, c);
    }
    d.close();
    this.queue(buf);
  }
  playPCM(data) {
    const n = data.byteLength >> 3, v = new DataView(data.buffer, data.byteOffset);
    const buf = this.ctx.createBuffer(2, n, 48000), l = buf.getChannelData(0), r = buf.getChannelData(1);
    for (let i = 0; i < n; i++) { l[i] = v.getFloat32(i * 8, true); r[i] = v.getFloat32(i * 8 + 4, true); }
    this.queue(buf);
  }
  queue(buf) {
    const now = this.ctx.currentTime;
    // Small jitter buffer; resync if we drift too far behind or ahead.
    if (this.next < now + 0.01 || this.next > now + 0.25) this.next = now + 0.04;
    const src = this.ctx.createBufferSource();
    src.buffer = buf;
    src.connect(this.ctx.destination);
    src.start(this.next);
    this.next += buf.duration;
  }
  close() { try { this.dec?.close(); } catch {} this.ctx.close(); }
}

// ---------- toast ----------
let toastTimer;
function toast(msg, ms = 2500) {
  const t = $('#toast');
  t.textContent = msg;
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (t.hidden = true), ms);
}

// The program's own window reports finished downloads this way.
addEventListener('remote-toast', (e) => toast(e.detail, 5000));

// ---------- shortcut menu ----------
// evdev codes
const K = { CTRL: 29, ALT: 56, SHIFT: 42, META: 125, TAB: 15, ESC: 1, F4: 62, SPACE: 57, UP: 103,
  D: 32, E: 18, R: 19, S: 31, T: 20, Q: 16, W: 17, N3: 4, N4: 5, PRINT: 99 };
const SHORTCUTS = {
  windows: [
    ['开始菜单', 'Win', [K.META]], ['切换窗口', 'Alt+Tab', [K.ALT, K.TAB]], ['任务视图', 'Win+Tab', [K.META, K.TAB]],
    ['显示桌面', 'Win+D', [K.META, K.D]], ['文件资源管理器', 'Win+E', [K.META, K.E]], ['运行', 'Win+R', [K.META, K.R]],
    ['任务管理器', 'Ctrl+Shift+Esc', [K.CTRL, K.SHIFT, K.ESC]], ['关闭窗口', 'Alt+F4', [K.ALT, K.F4]],
    ['截图', 'Win+Shift+S', [K.META, K.SHIFT, K.S]],
  ],
  darwin: [
    ['聚焦搜索', '⌘ 空格', [K.META, K.SPACE]], ['切换应用', '⌘ Tab', [K.META, K.TAB]], ['调度中心', '⌃ ↑', [K.CTRL, K.UP]],
    ['关闭窗口', '⌘ W', [K.META, K.W]], ['退出应用', '⌘ Q', [K.META, K.Q]], ['强制退出', '⌥ ⌘ Esc', [K.META, K.ALT, K.ESC]],
    ['截取全屏', '⇧ ⌘ 3', [K.META, K.SHIFT, K.N3]], ['截取区域', '⇧ ⌘ 4', [K.META, K.SHIFT, K.N4]],
  ],
  linux: [
    ['活动 / 开始', 'Super', [K.META]], ['切换窗口', 'Alt+Tab', [K.ALT, K.TAB]], ['关闭窗口', 'Alt+F4', [K.ALT, K.F4]],
    ['终端', 'Ctrl+Alt+T', [K.CTRL, K.ALT, K.T]], ['截图', 'PrtSc', [K.PRINT]],
  ],
};
function buildKeysMenu(s, os, features) {
  const items = (SHORTCUTS[os] || SHORTCUTS.windows).map(([label, keys, codes]) => {
    const b = document.createElement('button');
    b.innerHTML = `<span>${esc(label)}</span><kbd>${esc(keys)}</kbd>`;
    b.onclick = () => { s.combo(codes); toggleKeysMenu(false); s.canvas.focus(); };
    return b;
  });
  if (features.has('sas')) {
    const b = document.createElement('button');
    b.innerHTML = '<span>安全界面（登录、改密码）</span><kbd>Ctrl+Alt+Del</kbd>';
    b.onclick = () => { s.send({ type: 'action', action: 'sas' }); toggleKeysMenu(false); s.canvas.focus(); };
    items.unshift(b);
  }
  if (features.has('lock')) {
    const b = document.createElement('button');
    b.innerHTML = `<span>锁定主机屏幕</span><kbd>${icon('lock')}</kbd>`;
    b.onclick = async () => {
      toggleKeysMenu(false);
      // Unlocking needs the lock screen, which a host running as a normal
      // user cannot see or control on Windows.
      const warn = os === 'windows'
        ? '锁定后不能远程解锁：主机现在是以普通方式运行的，看不到 Windows 的锁屏。装成系统服务就可以。'
        : '锁定后可能不能远程解锁，要看主机的系统在锁屏时让不让抓屏和输入。';
      if (!features.has('secure') && !(await ask({ title: `锁定 ${s.host} 的屏幕？`, text: warn, ok: '锁定' }))) return;
      s.canvas.focus();
      s.send({ type: 'action', action: 'lock' });
      toast('已请求锁定主机屏幕');
    };
    items.push(b);
  }
  if (features.has('text')) items.push(typeTextButton(s));
  $('#keysMenu').replaceChildren(...items);
  $('#btnKeys').hidden = false;
}
function typeTextButton(s) {
  const t = document.createElement('button');
  t.innerHTML = `<span>输入文字…</span><kbd>${icon('text')}</kbd>`;
  t.onclick = async () => {
    toggleKeysMenu(false);
    s.releaseAll();
    const text = await ask({ title: '在主机上输入文字', text: '不受主机的键盘布局和输入法影响。', ok: '输入', input: true });
    if (text) s.typeText(text);
  };
  return t;
}
function toggleKeysMenu(show) {
  const m = $('#keysMenu');
  m.hidden = show === undefined ? !m.hidden : !show;
  $('#bar').classList.toggle('pinned', !m.hidden);
  if (!m.hidden) { // below its button, but inside the window
    const x = $('#btnKeys').getBoundingClientRect().left;
    m.style.left = Math.max(8, Math.min(x, innerWidth - m.offsetWidth - 8)) + 'px';
  }
}

// ---------- files ----------
const modalOpen = () => pinDialog.isOpen() || fileBrowser.isOpen() || askDialog.isOpen();
const fmtSize = (n) => n >= 1 << 30 ? (n / (1 << 30)).toFixed(1) + ' GB' : n >= 1 << 20 ? (n / (1 << 20)).toFixed(1) + ' MB'
  : n >= 1024 ? (n / 1024).toFixed(1) + ' KB' : n + ' B';
const qs = (o) => new URLSearchParams(o).toString();

let uploading = Promise.resolve();
// uploadFiles sends files one after another to a host directory ('' = the
// host's Downloads folder), showing progress.
function uploadFiles(host, dir, list) {
  for (const f of list) {
    uploading = uploading.then(() => new Promise((done) => {
      const xhr = new XMLHttpRequest();
      xhr.open('POST', '/api/files/put?' + qs({ host, path: dir, name: f.name }));
      xhr.setRequestHeader('X-Remote-Token', apiToken);
      const show = (msg) => { toast(msg, 4000); fileBrowser.status(msg); };
      xhr.upload.onprogress = (e) => show(`上传 ${f.name}：${Math.floor((e.loaded / (e.total || 1)) * 100)}%`);
      xhr.onload = () => {
        let r = {};
        try { r = JSON.parse(xhr.responseText); } catch {}
        show(xhr.status === 200 ? `已上传到主机：${r.path}` : `上传 ${f.name} 失败：${r.error || xhr.statusText}`);
        if (xhr.status === 200) fileBrowser.refresh();
        done();
      };
      xhr.onerror = () => { show(`上传 ${f.name} 失败`); done(); };
      xhr.send(f);
    }));
  }
}

const fileBrowser = {
  sess: null, cur: null,
  isOpen() { return $('#filesDialog').open; },
  open(s) {
    if (this.sess !== s) { this.cur = null; $('#filesList').replaceChildren(); }
    this.sess = s;
    $('#filesDialog').showModal();
    if (!this.cur) this.load('', '');
  },
  close() { if (this.isOpen()) $('#filesDialog').close(); this.sess?.canvas.focus(); },
  status(msg) { $('#filesStatus').textContent = msg; },
  refresh() { if (this.cur && this.isOpen()) this.load(this.cur.path, ''); },
  async load(path, name) {
    if (!this.sess) return;
    this.status('正在读取…');
    try {
      const r = await fetch('/api/files/list?' + qs({ host: this.sess.host, path, name }), { headers: { 'X-Remote-Token': apiToken } });
      const d = await r.json();
      if (!r.ok) throw new Error(d.error || r.statusText);
      this.cur = d;
      this.render(d);
      this.status(`${d.entries.length} 项。点文件下载；把文件拖到这里上传。`);
    } catch (e) {
      this.status('无法打开：' + e.message);
    }
  },
  render(d) {
    const shown = d.path === '/' && d.parent === '' && d.entries.some((e) => /^[A-Z]:\\$/.test(e.name)) ? '此电脑' : d.path;
    // An LTR span inside the RTL box: long paths are cut on the left, the
    // current folder stays visible, and slashes keep their place.
    $('#filesPath').innerHTML = `<span dir="ltr">${esc(shown)}</span>`;
    $('#filesPath').title = shown;
    $('#filesUp').disabled = !d.parent;
    const rows = d.entries.map((e) => {
      const row = document.createElement(e.dir ? 'button' : 'a');
      row.className = 'frow';
      const when = e.mtime ? new Date(e.mtime * 1000).toLocaleString() : '';
      row.innerHTML = `${e.dir ? icon('folder', 'dir') : icon('file')}<span class="fname">${esc(e.name)}</span>
        <span class="fsize">${e.dir ? '' : fmtSize(e.size)}</span><span class="fdate">${esc(when)}</span>`;
      if (e.dir) row.onclick = () => this.load(d.path, e.name);
      else {
        row.href = '/api/files/get?' + qs({ host: this.sess.host, path: d.path, name: e.name, token: apiToken });
        row.download = e.name;
        row.title = '下载到本机';
      }
      return row;
    });
    $('#filesList').replaceChildren(...rows);
    $('#filesList').scrollTop = 0;
  },
};
$('#filesUp').onclick = () => fileBrowser.cur?.parent && fileBrowser.load(fileBrowser.cur.parent, '');
$('#filesHome').onclick = () => fileBrowser.load('', '');
$('#filesClose').onclick = () => fileBrowser.close();
$('#filesUpload').onclick = () => $('#filesInput').click();
$('#filesInput').onchange = (e) => {
  const dir = fileBrowser.cur?.path === '/' ? '' : fileBrowser.cur?.path || '';
  uploadFiles(fileBrowser.sess.host, dir, [...e.target.files]);
  e.target.value = '';
};
$('#filesDialog').addEventListener('dragover', (e) => { e.preventDefault(); e.dataTransfer.dropEffect = 'copy'; });
$('#filesDialog').addEventListener('drop', (e) => {
  e.preventDefault();
  const dir = fileBrowser.cur?.path === '/' ? '' : fileBrowser.cur?.path || '';
  if (e.dataTransfer.files.length && fileBrowser.sess) uploadFiles(fileBrowser.sess.host, dir, [...e.dataTransfer.files]);
});
$('#filesDialog').addEventListener('close', () => fileBrowser.sess?.canvas.focus());

// ---------- questions and messages ----------
// ask shows a small dialog. It resolves to true (or the text typed) when
// confirmed and to null otherwise.
const askDialog = {
  done: null,
  isOpen() { return $('#askDialog').open; },
  close(result = null) {
    if (!this.isOpen()) return;
    $('#askDialog').close();
    const done = this.done;
    this.done = null;
    sess?.canvas.focus();
    done?.(result);
  },
};
function ask({ title, text = '', ok, cancel = true, input = false }) {
  askDialog.close();
  $('#askTitle').textContent = title;
  $('#askText').textContent = text;
  $('#askOK').textContent = ok;
  $('#askCancel').hidden = !cancel;
  $('#askInput').hidden = !input;
  $('#askInput').value = '';
  $('#askDialog').showModal();
  $(input ? '#askInput' : '#askOK').focus();
  return new Promise((done) => (askDialog.done = done));
}
$('#askForm').onsubmit = (e) => { e.preventDefault(); askDialog.close($('#askInput').hidden ? true : $('#askInput').value); };
$('#askCancel').onclick = () => askDialog.close();
$('#askDialog').addEventListener('cancel', (e) => { e.preventDefault(); askDialog.close(); });

// explain puts the messages of the host and the network code in plain words.
const EXPLAIN = [
  [/^another client started streaming/, '另一台设备开始控制这台主机了。同一时间只能有一台。'],
  [/^cannot reach host/, '连不上这台主机。请确认它开着、连着网络。'],
  [/^unknown host/, '网络里没有这台主机。'],
  [/^connection to host lost/, '和主机的连接断了，没能恢复。请确认主机开着、连着网络。'],
  [/^bad hello/, '主机的回应看不懂。请把两边都更新到最新版。'],
  [/^not paired/, '还没有和这台主机配对，请重新连接。'],
  [/^wrong PIN, too many/, '输错太多次，这个 PIN 已经作废。请点“换一个 PIN”。'],
  [/^wrong PIN/, 'PIN 不对，请再看一下主机屏幕。'],
  [/^no pairing in progress/, '这个 PIN 已经过期。请点“换一个 PIN”。'],
  [/^too many wrong PINs: pairing is locked/, '输错太多次，配对已锁定。请重新启动主机上的 Remote。'],
  [/^too many wrong PINs/, '输错太多次，请一小时后再试。'],
  [/^too many PIN requests/, '请求 PIN 太频繁，请稍后再试。'],
  [/^h264 needs ffmpeg/, '主机上没有 ffmpeg，不能用 H.264。请在“画面和声音”里把编码改成 JPEG，或者在主机上换用自带 ffmpeg 的版本。'],
  [/needs ffmpeg/, '主机上没有 ffmpeg，抓不到画面。请在主机上换用自带 ffmpeg 的版本。'],
];
const explain = (msg) => EXPLAIN.find(([re]) => re.test(msg || ''))?.[1] || msg || '';

// ---------- pairing dialog ----------
const pinDialog = {
  sess: null,
  isOpen() { return $('#pinDialog').open; },
  open(s) {
    this.sess = s;
    s.setStatus('');
    $('#pinHost').textContent = s.host;
    $('#pinErr').textContent = '';
    $('#pin').value = '';
    $('#pinDialog').showModal();
    $('#pin').focus();
  },
  error(msg) { $('#pinErr').textContent = msg; $('#pin').select(); },
  close() { if (this.isOpen()) $('#pinDialog').close(); },
};
$('#pinForm').onsubmit = (e) => {
  e.preventDefault();
  pinDialog.sess?.send({ type: 'pin', pin: $('#pin').value });
};
$('#pinNew').onclick = () => { pinDialog.sess?.send({ type: 'repin' }); $('#pinErr').textContent = '新的 PIN 已显示在主机屏幕上。30 秒内重复请求，看到的是同一个。'; };
$('#pinCancel').onclick = () => { pinDialog.close(); pinDialog.sess?.stop(); };
$('#pinDialog').addEventListener('cancel', (e) => { e.preventDefault(); pinDialog.sess?.stop(); pinDialog.close(); });

// ---------- boot ----------
bindSettings();
refreshPeers();
peersTimer = setInterval(refreshPeers, 3000);
const auto = new URLSearchParams(location.search).get('connect');
if (auto) startSession(auto);
