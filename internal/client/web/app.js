import { KEYMAP } from './keymap.js';

const $ = (s) => document.querySelector(s);
const KIND_VIDEO = 1, KIND_AUDIO = 2;
const EV = { KEY: 1, REL: 2, ABS: 3, BTN: 4, SCROLL: 5, PAD: 6, PADOFF: 7 };
// macOS browsers report Caps Lock as keydown when it turns on and keyup when
// it turns off; the host expects one press per toggle.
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
async function refreshPeers() {
  try {
    const r = await fetch('/api/peers');
    const data = await r.json();
    const s = data.self;
    $('#self').innerHTML = s && s.name ? `本机 <b>${esc(s.name)}</b> · ${esc(s.ip)}` : '正在加入网络…';
    const hosts = (data.peers || []).filter((p) => p.host);
    $('#empty').hidden = hosts.length > 0;
    const box = $('#hosts');
    box.replaceChildren(...hosts.map(hostCard));
  } catch (e) {
    $('#self').textContent = '本地客户端未响应';
  }
}
function hostCard(p) {
  const b = document.createElement('button');
  b.className = 'host';
  b.disabled = !p.online;
  const path = !p.online ? '' : p.path && p.path.direct
    ? `<span class="tag direct">直连 ${Math.round(p.path.latency / 1e6)} ms</span>`
    : `<span class="tag">可连接</span>`;
  b.innerHTML = `<div class="name"><span class="dot ${p.online ? 'on' : ''}"></span>${esc(p.name)}</div>
    <div class="meta">${esc(p.ip)} · ${esc(osName(p.os))}</div><div>${p.online ? path : '<span class="tag">离线</span>'}</div>`;
  b.onclick = () => startSession(p.name);
  return b;
}
const osName = (o) => ({ windows: 'Windows', linux: 'Linux', darwin: 'macOS' }[o] || o || '');
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

// ---------- session ----------
let sess = null;

async function startSession(hostName) {
  let codec = settings.codec;
  if (codec === 'h264' && !(await h264Supported())) {
    codec = 'jpeg';
    alert('这个浏览器不支持 WebCodecs H.264 解码，改用 JPEG 兼容模式。建议使用最新版 Chrome / Edge / Safari。');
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
    this.setStatus('正在连接 ' + host + '…');
    this.updateMouseBtn();
    clearInterval(peersTimer);

    if (audio) {
      try { this.audio = new AudioPlayer(); } catch (e) { console.warn('audio disabled', e); }
    }
    this.video = video.codec === 'h264' ? new H264Player(this) : new JPEGPlayer(this);

    const ws = (this.ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/session`));
    ws.binaryType = 'arraybuffer';
    ws.onopen = () => ws.send(JSON.stringify({ type: 'connect', host, video, audio }));
    ws.onmessage = (e) => (typeof e.data === 'string' ? this.onControl(JSON.parse(e.data)) : this.onData(e.data));
    ws.onclose = () => this.end(this.lastError || '连接已关闭');

    this.installInput();
    this.statsTimer = setInterval(() => this.renderStats(), 1000);
    this.showStats = false;
  }

  send(obj) { if (this.ws.readyState === 1) this.ws.send(JSON.stringify(obj)); }
  setStatus(s) { $('#status').textContent = s || ''; }

  onControl(m) {
    switch (m.type) {
      case 'status': break;
      case 'hello':
        $('#streamName').textContent = m.host;
        this.setStatus(m.paired ? '正在启动串流…' : '');
        break;
      case 'pair_required': pinDialog.open(this); break;
      case 'pair_failed': pinDialog.error(m.error || 'PIN 错误'); break;
      case 'paired': pinDialog.close(); this.setStatus('配对成功，正在启动串流…'); break;
      case 'started': this.setStatus('等待画面…'); break;
      case 'stats': this.stats.net = m; break;
      case 'error': this.lastError = m.error; this.setStatus('错误：' + m.error); break;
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

  requestKeyframe() { this.send({ type: 'idr' }); }

  draw(src, w, h, pts) {
    if (this.canvas.width !== w || this.canvas.height !== h) {
      this.canvas.width = w;
      this.canvas.height = h;
    }
    this.ctx2d.drawImage(src, 0, 0, w, h);
    this.stats.decoded++;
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
      ['帧率', `接收 ${n.fps != null ? n.fps.toFixed(0) : '-'} · 显示 ${fps} fps`],
      ['码率', n.kbps != null ? (n.kbps / 1000).toFixed(1) + ' Mbps' : '-'],
      ['解码耗时', this.stats.decodeMs.toFixed(1) + ' ms'],
      ['FEC 修复', `${n.recovered ?? 0} · 丢帧 ${n.lost ?? 0} · 跳过 ${n.skipped ?? 0}`],
      ['画面', `${this.canvas.width}×${this.canvas.height} · ${this.video.codecName || ''}`],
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
      if (pinDialog.isOpen()) return;
      if (e.ctrlKey && e.altKey && e.shiftKey && this.hotkey(e.code)) { e.preventDefault(); return; }
      const code = KEYMAP[e.code];
      if (code === 58 && MAC_CLIENT) { e.preventDefault(); this.tap(58); return; }
      if (code) { e.preventDefault(); if (!e.repeat || this.held.has(code)) this.key(code, true); }
    });
    on(window, 'keyup', (e) => {
      if (pinDialog.isOpen()) return;
      const code = KEYMAP[e.code];
      if (code === 58 && MAC_CLIENT) { e.preventDefault(); this.tap(58); return; }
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
    $('#btnQuit').onclick = () => this.stop();
    $('#btnStats').onclick = () => this.toggleStats();
    $('#btnFull').onclick = () => this.toggleFullscreen();
    $('#btnMouse').onclick = () => this.toggleMouse();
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
  toggleStats() { this.showStats = !this.showStats; this.renderStats(); }
  toggleMouse() {
    this.relMouse = !this.relMouse;
    if (!this.relMouse && document.pointerLockElement) document.exitPointerLock();
    this.updateMouseBtn();
  }
  updateMouseBtn() {
    $('#btnMouse').textContent = this.relMouse ? '鼠标：游戏（点击画面锁定）' : '鼠标：绝对';
    $('#stream').classList.toggle('relmouse', this.relMouse);
  }
  async toggleFullscreen() {
    if (document.fullscreenElement) { document.exitFullscreen(); return; }
    await $('#stream').requestFullscreen().catch(() => {});
    // Capture system keys (Esc, Alt+Tab-like, Win) where the browser allows it.
    if (navigator.keyboard && navigator.keyboard.lock) navigator.keyboard.lock().catch(() => {});
  }

  stop() { this.send({ type: 'stop' }); this.ws.close(); }

  end(reason) {
    if (this.ended) return;
    this.ended = true;
    this.releaseAll();
    this.cleanup.forEach((f) => f());
    clearInterval(this.padTimer);
    clearInterval(this.statsTimer);
    this.video.close();
    this.audio?.close();
    pinDialog.close();
    if (document.pointerLockElement) document.exitPointerLock();
    if (document.fullscreenElement) document.exitFullscreen();
    $('#stream').hidden = true;
    $('#home').hidden = false;
    sess = null;
    refreshPeers();
    peersTimer = setInterval(refreshPeers, 3000);
    if (reason && reason !== '连接已关闭') setTimeout(() => alert('串流结束：' + reason), 10);
  }
}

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
}

// ---------- audio ----------
class AudioPlayer {
  constructor() {
    if (!('AudioDecoder' in window)) throw new Error('no AudioDecoder');
    this.ctx = new AudioContext({ sampleRate: 48000, latencyHint: 'interactive' });
    this.next = 0;
    this.dec = new AudioDecoder({ output: (d) => this.play(d), error: (e) => console.warn('audio', e) });
    this.dec.configure({ codec: 'opus', sampleRate: 48000, numberOfChannels: 2 });
  }
  push(data, pts) {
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
    const now = this.ctx.currentTime;
    // Small jitter buffer; resync if we drift too far behind or ahead.
    if (this.next < now + 0.01 || this.next > now + 0.25) this.next = now + 0.04;
    const src = this.ctx.createBufferSource();
    src.buffer = buf;
    src.connect(this.ctx.destination);
    src.start(this.next);
    this.next += buf.duration;
  }
  close() { try { this.dec.close(); } catch {} this.ctx.close(); }
}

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
$('#pinNew').onclick = () => { pinDialog.sess?.send({ type: 'repin' }); $('#pinErr').textContent = '已请求 PIN，请看主机屏幕（30 秒内重复请求显示的是同一个 PIN）。'; };
$('#pinCancel').onclick = () => { pinDialog.close(); pinDialog.sess?.stop(); };
$('#pinDialog').addEventListener('cancel', (e) => { e.preventDefault(); pinDialog.sess?.stop(); pinDialog.close(); });

// ---------- boot ----------
bindSettings();
refreshPeers();
peersTimer = setInterval(refreshPeers, 3000);
const auto = new URLSearchParams(location.search).get('connect');
if (auto) startSession(auto);
