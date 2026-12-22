'use strict';
const $ = id => document.getElementById(id);
const video = $('v'), audio = $('a'), isMac = /Mac/.test(navigator.platform);
let pc, ctl, moves, seq = 0, retry = 0, timer, live = false, statTimer, lastStat;

// ---- languages ----
// Texts live in locales/*.json, shared with the settings window. English fills
// any gaps in a translation.

let text = {}, english = {}, languages = ['en'], language = 'en', loginMode = 'both';
const t = (key, ...args) => (text[key] ?? english[key] ?? key).replace(/\{(\d)\}/g, (_, n) => args[n]);
const load = async l => (await fetch(`/locales/${l}.json`)).json();

async function setLanguage(l) {
  text = l === 'en' ? english : await load(l);
  language = document.documentElement.lang = l;
  for (const el of document.querySelectorAll('[data-i18n]')) el.textContent = t(el.dataset.i18n);
  for (const el of document.querySelectorAll('[data-i18n-label]')) el.title = el.placeholder = el.ariaLabel = t(el.dataset.i18nLabel);
  for (const el of document.querySelectorAll('.language')) el.value = l;
  setMode(loginMode);
  tick();
  labelButtons();
}

async function initLanguage(list) {
  languages = list;
  english = await load('en');
  const names = await Promise.all(list.map(async l => (l === 'en' ? english : await load(l))['language.name']));
  for (const el of document.querySelectorAll('.language')) {
    list.forEach((l, i) => el.add(new Option(names[i], l)));
    el.onchange = () => { localStorage.setItem('language', el.value); setLanguage(el.value); };
  }
  const wanted = [localStorage.getItem('language'), ...navigator.languages.map(l => l.split('-')[0])];
  await setLanguage(wanted.find(l => list.includes(l)) ?? 'en');
}

// ---- signing in and connecting ----

const post = (url, body) => fetch(url, {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body ?? {})});

// Who signed in here last: {user, name, picture, method}. Kept in this browser
// only; the PC does not tell visitors whose account it is.
let who = JSON.parse(localStorage.getItem('who') ?? 'null'), method = who?.method ?? 'windows';

// The fields depend on the sign-in methods allowed on the computer.
function setMode(mode) {
  loginMode = mode;
  if (mode !== 'both') method = mode;
  const win = method === 'windows', known = !!(who && (!win || who.user));
  $('user').hidden = !win || known;
  $('user').required = win;
  $('user').value = win && known ? who.user : win ? $('user').value : '';
  $('who').textContent = known ? who.name : win ? t('web.other_user') : 'WinBeam';
  $('picture').hidden = !(known && who.picture);
  if (known && who.picture) $('picture').src = who.picture;
  $('pw').placeholder = $('pw').ariaLabel = $('pw').title = t(win ? 'web.password' : 'web.option.password');
  $('hint').textContent = t('web.hint.' + method);
  $('options').hidden = mode !== 'both';
  for (const b of $('options').querySelectorAll('button')) b.ariaPressed = b.value === method;
  $('other').hidden = !known;
}

const focusField = () => ($('user').hidden || $('user').value ? $('pw') : $('user')).focus();

for (const b of $('options').querySelectorAll('button')) b.onclick = () => { method = b.value; $('err').textContent = ''; setMode(loginMode); focusField(); };
$('other').onclick = () => { who = null; localStorage.removeItem('who'); $('user').value = $('pw').value = ''; setMode(loginMode); focusField(); };

// First the clock, then the form, as in Windows.
function openLock() {
  $('login').classList.add('open');
  $('form').hidden = false;
  focusField();
}
$('lock').onclick = openLock;
addEventListener('keydown', e => {
  if ($('login').hidden || $('login').classList.contains('open') || e.ctrlKey || e.metaKey || e.altKey || e.key === 'Tab' || e.key === 'Shift') return;
  e.preventDefault();
  openLock();
});

function tick() {
  const now = new Date(), l = navigator.language.startsWith(language) ? navigator.language : language;
  $('clock').textContent = new Intl.DateTimeFormat(l, {hour: 'numeric', minute: '2-digit'}).formatToParts(now).filter(p => p.type !== 'dayPeriod').map(p => p.value).join('').trim();
  $('date').textContent = now.toLocaleDateString(l, {weekday: 'long', day: 'numeric', month: 'long'});
}
setInterval(tick, 1000);

$('wall').onload = () => $('wall').classList.add('ready');

async function showLogin(msg = '') {
  stop();
  $('wall').src = '/api/lockscreen';
  $('login').classList.remove('open');
  $('login').hidden = false; $('form').hidden = $('stage').hidden = $('bar').hidden = true;
  $('err').textContent = msg;
  tick();
  if (msg) openLock(); else $('lock').focus({focusVisible: false});
  try { setMode((await (await fetch('/api/status')).json()).login); } catch {}
  if (msg) focusField();
}

// Remember who signed in, so that the next visit greets them like Windows does.
async function remember(user) {
  try {
    const me = await (await fetch('/api/me')).json();
    const self = !user || user.split('\\').pop().toLowerCase() === me.account.toLowerCase();
    who = {user: user || (me.method === 'windows' ? me.account : who?.user ?? ''), name: self ? me.name : user, picture: self ? me.picture : '', method: me.method};
    method = who.method;
    localStorage.setItem('who', JSON.stringify(who));
  } catch {} // only cosmetic
}

$('form').onsubmit = async e => {
  e.preventDefault();
  $('go').disabled = true; $('err').textContent = '';
  try {
    const user = method === 'windows' ? $('user').value.trim() : '';
    const r = await post('/api/login', {user, password: user ? $('pw').value : $('pw').value.trim()});
    if (r.ok) { $('pw').value = ''; remember(user); connect(); }
    else if (r.status === 429) $('err').textContent = t('web.too_many', r.headers.get('Retry-After'));
    else if (r.status === 401) $('err').textContent = t('error.' + (await r.text()).trim());
    else $('err').textContent = t('web.server_error');
    if (!r.ok) $('pw').select();
  } catch { $('err').textContent = t('web.offline'); }
  $('go').disabled = false;
};

function stop() {
  clearTimeout(timer); clearInterval(statTimer);
  live = false; lastStat = null;
  if (pc) { pc.onconnectionstatechange = null; pc.close(); pc = null; }
  ctl = moves = null;
}

function again() {
  stop();
  $('status').textContent = t('web.reconnecting');
  timer = setTimeout(connect, Math.min(500 * 2 ** retry++, 5000));
}

async function connect() {
  stop();
  $('login').hidden = true; $('stage').hidden = $('bar').hidden = false;
  $('status').textContent ||= t('web.connecting');
  const p = pc = new RTCPeerConnection();
  ctl = p.createDataChannel('control');
  moves = p.createDataChannel('moves', {ordered: false, maxRetransmits: 0});
  seq = 0;
  ctl.onmessage = e => onMessage(JSON.parse(e.data));
  ctl.onopen = () => sendQuality();
  for (const k of ['video', 'audio']) p.addTransceiver(k, {direction: 'recvonly'});
  p.ontrack = ({track, receiver}) => {
    // Separate streams, so the picture never waits for the sound.
    if ('jitterBufferTarget' in receiver) receiver.jitterBufferTarget = track.kind === 'video' ? 0 : 40;
    const el = track.kind === 'video' ? video : audio;
    el.srcObject = new MediaStream([track]);
    el.play().catch(() => {});
  };
  p.onconnectionstatechange = () => {
    if (p !== pc) return;
    if (p.connectionState === 'connected') { retry = 0; live = true; statTimer = setInterval(stats, 1000); }
    if (p.connectionState === 'failed' || p.connectionState === 'disconnected') again();
  };
  try {
    await p.setLocalDescription();
    // Stereo sound has to be asked for.
    const sdp = p.localDescription.sdp.replace(/useinbandfec=1/g, 'useinbandfec=1;stereo=1');
    const r = await post('/api/connect', {type: 'offer', sdp});
    if (p !== pc) return;
    if (r.status === 401) return showLogin(t('web.sign_in_again'));
    if (!r.ok) throw new Error(r.status);
    await p.setRemoteDescription(await r.json());
    timer = setTimeout(() => { if (p === pc && !live) again(); }, 10000);
  } catch { if (p === pc) again(); }
}

video.onplaying = () => { $('status').textContent = ''; };

async function stats() {
  if (!pc) return;
  for (const s of (await pc.getStats()).values()) {
    if (s.type !== 'inbound-rtp' || s.kind !== 'video') continue;
    if (lastStat) {
      const dt = (s.timestamp - lastStat.timestamp) / 1000, n = s.framesDecoded - lastStat.framesDecoded;
      const buf = (s.jitterBufferDelay - lastStat.jitterBufferDelay) / Math.max(1, s.jitterBufferEmittedCount - lastStat.jitterBufferEmittedCount);
      $('stats').textContent = t('web.stats', Math.round(n / dt), ((s.bytesReceived - lastStat.bytesReceived) * 8e-6 / dt).toLocaleString(language, {minimumFractionDigits: 1, maximumFractionDigits: 1}), Math.round(buf * 1000));
    }
    lastStat = s;
  }
}

// ---- messages from the computer ----

let clipIn = '', clipPending = null;
function onMessage(m) {
  if (m.t === 'cur') video.style.cursor = m.png ? `url(data:image/png;base64,${m.png}) ${m.x} ${m.y}, default` : 'none';
  if (m.t === 'clip') { clipIn += m.u; if (m.last) { clipPending = clipIn; clipIn = ''; flushClip(); } }
}
// Safari only allows clipboard writes in response to a click or key, so a
// failed write is retried at the next chance.
function flushClip() {
  if (clipPending === null || !navigator.clipboard) return;
  const t = clipPending;
  navigator.clipboard.writeText(t).then(() => { if (clipPending === t) clipPending = null; }, () => {});
}

// ---- mouse ----

const viewOnly = () => $('view').checked;
const send = o => { if (!viewOnly() && ctl?.readyState === 'open') ctl.send(JSON.stringify(o)); };

function pos(e) {
  const r = video.getBoundingClientRect(), vw = video.videoWidth || 16, vh = video.videoHeight || 9;
  const k = Math.min(r.width / vw, r.height / vh), w = vw * k, h = vh * k;
  const c = v => Math.min(1, Math.max(0, v));
  return {x: c((e.clientX - r.left - (r.width - w) / 2) / w), y: c((e.clientY - r.top - (r.height - h) / 2) / h)};
}
video.onpointermove = e => {
  if (!viewOnly() && moves?.readyState === 'open' && moves.bufferedAmount < 4096) moves.send(JSON.stringify({t: 'm', ...pos(e), s: ++seq}));
};
const button = d => e => {
  e.preventDefault();
  if (d) { closeMenu(); flushClip(); }
  // Ctrl+click is the right button on a Mac, and Ctrl must be released for it.
  let b = e.button;
  if (isMac && b === 0 && (d ? e.ctrlKey : button.right)) { if (d) { send({t: 'k', c: 'ControlLeft', d: false}); send({t: 'k', c: 'ControlRight', d: false}); } b = 2; }
  if (e.button === 0) button.right = d && b === 2;
  send({t: 'b', b, d, ...pos(e), s: ++seq});
};
// While one button is held, further ones only arrive as mousedown/mouseup.
video.onmousedown = button(true);
video.onmouseup = button(false);
video.onpointerdown = e => video.setPointerCapture(e.pointerId);
video.oncontextmenu = e => e.preventDefault();
let wx = 0, wy = 0;
video.addEventListener('wheel', e => {
  e.preventDefault();
  const k = e.deltaMode === 1 ? 40 : 1.2;
  wx += e.deltaX * k; wy += e.deltaY * k;
  const x = Math.trunc(wx), y = Math.trunc(wy);
  if (x || y) { wx -= x; wy -= y; send({t: 'w', x, y}); }
}, {passive: false});

// ---- keyboard ----

const down = new Set();     // keys held down on the Windows side
let altHeld = null;         // Option is waiting: Alt shortcut or special character?
const mapped = c => $('cmd').checked && c.startsWith('Meta') ? c.replace('Meta', 'Control') : c;
const key = (c, d) => { d ? down.add(c) : down.delete(c); send({t: 'k', c, d}); };
const tap = c => { key(c, true); key(c, false); };
const typing = () => !$('login').hidden || ($('bar').contains(document.activeElement) && document.activeElement !== $('tab'));

function releaseAll() { down.clear(); altHeld = null; if (ctl?.readyState === 'open') ctl.send('{"t":"r"}'); }

let pasteTimer;
addEventListener('keydown', e => {
  if (typing() || e.isComposing) return;
  if (clipPending !== null) flushClip();
  const meta = e.code.startsWith('Meta'), alt = e.code.startsWith('Alt');
  const text = [...e.key].length === 1;
  // Pasting: the browser hands over the local clipboard first, then Ctrl+V follows.
  if (e.code === 'KeyV' && (e.metaKey || e.ctrlKey) && !e.altKey && !viewOnly()) {
    clearTimeout(pasteTimer);
    pasteTimer = setTimeout(() => sendPaste(''), 200);
    return;
  }
  e.preventDefault();
  if (isMac && alt) { if (!e.repeat) altHeld = 'AltLeft'; return; }
  if (altHeld) {
    // Option+letter types a character on a Mac (ą, é, ß): send it. The rest is Alt.
    if (text && e.key.charCodeAt(0) > 126 && !e.metaKey && !e.ctrlKey) return send({t: 'u', u: e.key});
    if (!down.has(altHeld)) key(altHeld, true);
  }
  // These two keys are swapped on ISO Mac keyboards, so go by the character.
  if (isMac && text && !e.metaKey && !e.ctrlKey && !e.altKey && (e.code === 'Backquote' || e.code === 'IntlBackslash')) return send({t: 'u', u: e.key});
  if (isMac && e.code === 'CapsLock') return tap('CapsLock');
  // While Cmd is held, macOS does not report other keys being released.
  if (isMac && e.metaKey && !meta && !/^(Shift|Control)/.test(e.code)) return tap(e.code);
  key(mapped(e.code), true);
});
addEventListener('keyup', e => {
  if (typing()) return;
  e.preventDefault();
  if (isMac && e.code.startsWith('Alt')) { if (altHeld && down.has(altHeld)) key(altHeld, false); altHeld = null; return; }
  if (isMac && e.code === 'CapsLock') return tap('CapsLock');
  if (e.code === 'KeyV' && !down.has('KeyV')) return;
  key(mapped(e.code), false);
});
function sendPaste(text) {
  clearTimeout(pasteTimer);
  for (let i = 0; i < text.length; i += 8000) send({t: 'clip', u: text.slice(i, i + 8000), last: i + 8000 >= text.length});
  const held = down.has('ControlLeft') || down.has('ControlRight');
  if (!held) key('ControlLeft', true);
  tap('KeyV');
  if (!held) key('ControlLeft', false);
}
addEventListener('paste', e => {
  if (typing() || viewOnly()) return;
  e.preventDefault();
  sendPaste(e.clipboardData.getData('text/plain').slice(0, 500000));
});
addEventListener('blur', releaseAll);
document.addEventListener('visibilitychange', () => { if (document.hidden) releaseAll(); });

// ---- menu ----

function closeMenu() { $('menu').hidden = true; $('tab').setAttribute('aria-expanded', 'false'); document.activeElement?.blur(); }
$('tab').onclick = () => { const o = $('menu').hidden; $('menu').hidden = !o; $('tab').setAttribute('aria-expanded', o); };
$('full').onclick = async () => {
  closeMenu();
  if (document.fullscreenElement) return document.exitFullscreen();
  await document.documentElement.requestFullscreen();
  navigator.keyboard?.lock?.().catch(() => {}); // Chrome: Cmd+W, Cmd+T and Esc too
};
function labelButtons() {
  $('full').textContent = t(document.fullscreenElement ? 'web.fullscreen_exit' : 'web.fullscreen');
  $('sound').textContent = t(audio.muted ? 'web.unmute' : 'web.mute');
}
document.onfullscreenchange = labelButtons;
$('sound').onclick = () => { audio.muted = !audio.muted; labelButtons(); audio.play().catch(() => {}); };
function sendQuality() { if (ctl?.readyState === 'open') ctl.send(JSON.stringify({t: 'q', q: $('quality').value, fps: +$('fps').value})); }
$('keys').onchange = e => {
  const ks = e.target.value.split(' ').filter(Boolean);
  e.target.value = '';
  closeMenu();
  ks.forEach(k => key(k, true)); ks.reverse().forEach(k => key(k, false));
};
$('view').onchange = releaseAll;
// Only show the sign-in page once the PC has really ended the session.
$('logout').onclick = async () => {
  const r = await post('/api/logout').catch(() => null);
  if (r?.ok) return showLogin();
  const msg = $('status').textContent = t('web.sign_out_failed');
  setTimeout(() => { if ($('status').textContent === msg) $('status').textContent = ''; }, 6000);
};
for (const id of ['quality', 'fps', 'cmd']) {
  const el = $(id), chk = el.type === 'checkbox', saved = localStorage.getItem(id);
  if (chk) el.checked = saved === null ? isMac : saved === '1'; else if ([...el.options].some(o => o.value === saved)) el.value = saved;
  el.addEventListener('change', () => { localStorage.setItem(id, chk ? (el.checked ? '1' : '0') : el.value); if (!chk) sendQuality(); });
}
// Browsers block sound until the first click after a page load.
addEventListener('pointerdown', () => { if (audio.paused) audio.play().catch(() => {}); });

$('cmdLabel').hidden = !isMac;
(async () => {
  const s = await (await fetch('/api/status')).json();
  audio.muted = s.samePC; // or the PC would capture its own sound in a loop
  await initLanguage(s.languages);
  if (!s.signedIn) return showLogin();
  connect();
  if (!who) remember('');
})();
