import { Mic } from './mic.js';
import { Player } from './player.js';
import { LANGUAGES, has, setLanguage, t } from './i18n.js';

const $ = (q, root = document) => root.querySelector(q);
const $$ = (q, root = document) => [...root.querySelectorAll(q)];
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
const root = document.documentElement;
const main = $('#main');

const icon = (d) => `<svg class="i" viewBox="0 0 24 24" aria-hidden="true">${d}</svg>`;
const ICONS = {
  live: icon('<rect x="3" y="4" width="8" height="7" rx="1.5"/><rect x="13" y="4" width="8" height="7" rx="1.5"/><rect x="3" y="13" width="8" height="7" rx="1.5"/><rect x="13" y="13" width="8" height="7" rx="1.5"/>'),
  one: icon('<rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/>'),
  settings: icon('<path d="M4 7h9M19 7h1M4 17h1M11 17h9"/><circle cx="16" cy="7" r="2.6"/><circle cx="8" cy="17" r="2.6"/>'),
  back: icon('<path d="M15 5l-7 7 7 7"/>'),
  next: icon('<path d="M9 5l7 7-7 7"/>'),
  sound: icon('<path d="M4 9v6h4l5 4V5L8 9zM16.500 9a4 4 0 010 6M19 6.500a8 8 0 010 11"/>'),
  mute: icon('<path d="M4 9v6h4l5 4V5L8 9zM17 9l5 6M22 9l-5 6"/>'),
  leave: icon('<path d="M9 4v5H4M15 4v5h5M9 20v-5H4M15 20v-5h5"/>'),
  full: icon('<path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5"/>'),
  photo: icon('<path d="M4 8h3l2-3h6l2 3h3v11H4z"/><circle cx="12" cy="13" r="3.500"/>'),
  mask: icon('<rect x="3" y="4" width="18" height="16" rx="3"/><path d="M3.500 13l8.500-9M5 19.500L19 4.500M12 20l9-9.500"/>'),
  grip: icon('<path d="M5 9.500h14M5 14.500h14"/>'),
  recordings: icon('<rect x="3" y="5" width="18" height="14" rx="3"/><path d="M10.500 9.500v5l4-2.500z"/>'),
  download: icon('<path d="M12 4v11M7 10.500l5 5 5-5M5 20h14"/>'),
  play: icon('<path d="M8 5.500v13l11-6.500z" fill="currentColor"/>'),
  pause: icon('<path d="M8.500 6v12M15.500 6v12" stroke-width="4"/>'),
  prevClip: icon('<path d="M18 6l-9 6 9 6zM6 6v12"/>'),
  nextClip: icon('<path d="M6 6l9 6-9 6zM18 6v12"/>'),
  bell: icon('<path d="M6 16.500V11a6 6 0 0112 0v5.500l1.500 1.500h-15zM10 21h4"/>'),
  mic: icon('<rect x="9" y="3" width="6" height="11" rx="3"/><path d="M5.500 11.500a6.500 6.500 0 0013 0M12 18v3"/>'),
  plus: icon('<path d="M12 5v14M5 12h14"/>'),
};

const DEFAULTS = { theme: 'system', hue: 265, lang: 'auto', clock: 'left', cols: 3, phoneCols: 1 };
const SHAPES = { '16:9': 16 / 9, '4:3': 4 / 3 };
let me = null;
let version = '';
let prefs = { ...DEFAULTS };
let cameras = [];
let places = [];
let users = []; // only for people who can change settings
let keys = []; // the same
let clockShift = 0; // server time minus this device's time
let place = '';
let tab = 'cams';
let sound = false;
let quality = 'main';
let players = [];

/* server */

async function api(method, path, body) {
  let res;
  try {
    res = await fetch('/api/' + path, {
      method,
      headers: body ? { 'Content-Type': 'application/json' } : {},
      body: body && JSON.stringify(body),
    });
  } catch {
    throw new Error('offline');
  }
  const data = await res.json().catch(() => ({}));
  if (res.ok) {
    if (method !== 'GET' && path.startsWith('cameras')) forget(); // maybe another address
    return data;
  }
  if (data.error === 'login_needed' && me) {
    me = null;
    start();
  }
  throw new Error(data.error || 'server');
}

const errorText = (e) => {
  const sub = e.message.startsWith('sub_');
  const key = 'error_' + (sub ? e.message.slice(4) : e.message);
  return (sub ? t('low_address') + ': ' : '') + t(has(key) ? key : 'error_server');
};

let saving;
function setPref(key, value) {
  prefs[key] = value;
  try {
    localStorage.setItem('mirilla', JSON.stringify(prefs));
  } catch {}
  applyPrefs();
  clearTimeout(saving);
  if (me) saving = setTimeout(() => api('PUT', 'prefs', prefs).catch((e) => toast(errorText(e))), 600);
}

function applyPrefs() {
  if (prefs.theme === 'system') delete root.dataset.th;
  else root.dataset.th = prefs.theme;
  root.style.setProperty('--h', Number(prefs.hue));
  main.className = prefs.clock;
}

async function loadCameras() {
  const d = await api('GET', 'cameras');
  clockShift = d.now - Date.now();
  cameras = d.cameras;
  places = d.places;
  users = d.users || [];
  keys = d.keys || [];
  if (me) Object.assign(me, { admin: d.admin, recordings: d.recordings });
}

const placeOf = (c) => places.find((p) => p.id === c.placeId);
const zoneName = (tz) => tz.replaceAll('_', ' ');

/* small pieces */

const segment = (action, current, options, label) =>
  `<div class="seg" role="group" aria-label="${esc(label)}">${options
    .map(([v, text]) => `<button type="button" data-a="${action}" data-v="${esc(v)}" aria-pressed="${String(current) === String(v)}">${esc(text)}</button>`)
    .join('')}</div>`;

let toastTimer;
function toast(text) {
  const e = $('#toast');
  e.textContent = text;
  e.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (e.hidden = true), 4000);
}

let focusAfter;
function dialog(html) {
  focusAfter = document.activeElement;
  const d = $('#dlg');
  d.innerHTML = `<div role="dialog" aria-modal="true" aria-labelledby="dt">${html}</div>`;
  d.hidden = false;
  $('#shell').inert = true;
  $('input,button', d)?.focus();
}
function closeDialog() {
  if (making.id) api('DELETE', 'exports/' + making.id).catch(() => {});
  making.id = '';
  mask = null;
  const own = players.filter((p) => $('#dlg').contains(p.video));
  players = players.filter((p) => !own.includes(p));
  own.forEach((p) => p.stop());
  $('#dlg').hidden = true;
  $('#dlg').innerHTML = '';
  $('#shell').inert = false;
  if (focusAfter?.isConnected) focusAfter.focus();
}

/* what happens while Mirilla is open */

let feed;
function hear() {
  feed?.close();
  feed = null;
  if (!me) return;
  feed = new EventSource('/api/events');
  feed.onmessage = (m) => {
    const e = JSON.parse(m.data);
    if (e.type === 'ring' && e.at !== rung.at) showRing(e);
  };
  // The browser reconnects by itself, except after a refusal.
  feed.onerror = () => {
    if (feed?.readyState === EventSource.CLOSED && me) setTimeout(() => me && hear(), 10_000);
  };
}

let rung = {};
let ringTimer;
function showRing(e) {
  rung = e;
  endRing();
  const box = document.createElement('div');
  box.id = 'ring';
  box.setAttribute('role', 'alert');
  box.innerHTML = `${ICONS.bell}<span><b>${esc(t('ring_title'))}</b><small>${esc(e.name)}</small></span>
    <button class="btn" data-a="endRing">${esc(t('close'))}</button><button class="btn pri" data-a="answer" data-v="${esc(e.camera)}">${esc(t('ring_look'))}</button>
    ${cameras.find((c) => c.id === e.camera)?.talk ? `<button class="btn pri" data-a="answerTalk" data-v="${esc(e.camera)}">${ICONS.mic}${esc(t('talk'))}</button>` : ''}`;
  (document.fullscreenElement || $('#app')).append(box);
  chime();
  ringTimer = setTimeout(endRing, 45_000);
}
function endRing() {
  clearTimeout(ringTimer);
  $('#ring')?.remove();
}

// Browsers only allow sound after somebody has touched the page.
let audio;
addEventListener('pointerdown', () => {
  audio ??= new AudioContext();
  if (audio.state === 'suspended') audio.resume();
});
function chime() {
  if (audio?.state !== 'running') return;
  [[660, 0], [523, 0.5], [660, 1.6], [523, 2.1]].forEach(([pitch, at]) => {
    const [o, g, from] = [audio.createOscillator(), audio.createGain(), audio.currentTime + at];
    o.frequency.value = pitch;
    g.gain.setValueAtTime(0.35, from);
    g.gain.exponentialRampToValueAtTime(0.001, from + 1.2);
    o.connect(g).connect(audio.destination);
    o.start(from);
    o.stop(from + 1.2);
  });
}

/* talking to a visitor */

let call = null; // camera, state and mic
function startTalk(id) {
  call?.mic.stop();
  const mine = { camera: id, state: 'connecting' };
  call = mine;
  mine.mic = new Mic('/api/talk/' + id, (state, error) => {
    mine.state = state;
    if (state === 'off' && call === mine) call = null;
    if (error) toast(errorText(new Error(error)));
    else if (state === 'on') toast(t('talk_on'));
    showTalk();
  });
  // To hear the answer.
  const b = $('.tool [data-a=sound]');
  if (!sound && b && !b.disabled) b.click();
  sound = true;
}
function showTalk() {
  const b = $('#talk');
  if (!b) return;
  const state = call?.camera === b.dataset.v ? call.state : 'off';
  b.dataset.state = state;
  b.setAttribute('aria-pressed', state !== 'off');
  const text = t({ off: 'talk', connecting: 'talk_wait', on: 'talk_stop' }[state]);
  b.setAttribute('aria-label', text);
  b.innerHTML = `${ICONS.mic}<span class="txt">${esc(text)}</span>`;
}

const formats = {};
function clock(tz, at = Date.now() + clockShift) {
  formats[tz] ??= new Intl.DateTimeFormat('en-GB', {
    timeZone: tz, year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
  });
  return formats[tz].format(at).replace(',', '');
}
// A recording shows the time it was made, live video the time now.
const tick = () => $$('.ck').forEach((e) => {
  const { tz, at } = e.dataset;
  e.textContent = !at ? clock(tz) : rec.t == null ? '' : clock(tz, rec.t);
});

/* live pictures */

// Width divided by height: as the camera sends it, and as it should be shown.
const ownShape = (c) => c?.info.width / c?.info.height || SHAPES['16:9'];
const shapeOf = (c) => SHAPES[c.shape] || ownShape(c);
const alike = (a, b) => Math.abs(a / b - 1) < 0.03;
const frame = (box, c, shape = shapeOf(c)) => box.style.setProperty('--shape', shape);

const picture = (c, name) => `
  <video ${alike(ownShape(c), shapeOf(c)) ? 'class="near"' : ''} muted playsinline></video><canvas class="still" hidden></canvas>
  <span class="wait"></span><span class="msg" hidden></span>
  <span class="ck" data-tz="${esc(c.tz)}"></span>
  ${name ? `<span class="nm"><span>${esc(c.name)}</span><span class="tag" ${c.moving ? '' : 'hidden'}>${esc(t('movement'))}</span></span>` : ''}`;

// Seen only in full screen, for people without a keyboard.
const leave = () => `<button class="btn ic leave" data-a="full" aria-label="${esc(t('leave_full'))}">${ICONS.leave}</button>`;

let resting; // timer that hides the button and the pointer in full screen
let woke = false; // this touch only brought them back
function wake(e) {
  const box = document.fullscreenElement;
  if (!box?.classList.contains('big')) return;
  if (e.type === 'pointerdown') woke = e.pointerType !== 'mouse' && box.classList.contains('rest');
  box.classList.remove('rest');
  clearTimeout(resting);
  resting = setTimeout(() => box.classList.add('rest'), 3000);
}
for (const type of ['pointerdown', 'pointermove', 'keydown', 'fullscreenchange']) document.addEventListener(type, wake);

function showState(box, c) {
  const state = box.dataset.state;
  const msg = $('.msg', box);
  const text = !c.online && state !== 'playing' ? ['offline_title', 'offline_text'] : state === 'unsupported' ? ['unsupported_title', 'unsupported_text'] : null;
  msg.hidden = !text;
  if (text) msg.innerHTML = `${esc(t(text[0]))}<small>${esc(t(text[1]))}</small>`;
  $('.wait', box).hidden = state === 'playing';
  const last = stills.get(c.id);
  const still = $('.still', box);
  still.hidden = !last || !!text || state === 'playing' || Date.now() - last.at > 300_000;
  if (still.hidden || still.dataset.at === String(last.at)) return;
  still.dataset.at = last.at;
  still.width = last.picture.width;
  still.height = last.picture.height;
  still.getContext('2d').drawImage(last.picture, 0, 0);
}

// The last picture of each camera, shown dimmed until the live one is there.
const stills = new Map();
function keepStill(video, id) {
  if (!video.videoWidth || video.readyState < 2) return;
  const picture = document.createElement('canvas');
  picture.width = Math.min(640, video.videoWidth);
  picture.height = Math.round((picture.width * video.videoHeight) / video.videoWidth);
  picture.getContext('2d').drawImage(video, 0, 0, picture.width, picture.height);
  stills.set(id, { picture, at: Date.now() });
}

// Low-resolution players whose page was left. They wait here with their video,
// still connected for a moment, until a page shows the camera again.
const parked = new Map();
function forget() {
  parked.forEach((p) => p.stop());
  parked.clear();
  stills.clear();
}

function play(box, c, q) {
  if (!c.hasSub) q = 'sub'; // the same stream, maybe already here
  const onState = (s) => {
    if (s === 'unsupported' && q === 'main' && c.hasSub) {
      // For example H.265 on an older tablet: the low-resolution picture still works.
      setTimeout(() => {
        if (!box.isConnected) return;
        p.stop();
        players = players.filter((x) => x !== p);
        play(box, c, 'sub');
        const note = $('#note');
        if (note) note.textContent = t('fallback');
      });
      return;
    }
    box.dataset.state = s;
    showState(box, c);
    count();
  };
  const video = $('video', box);
  let p = q === 'sub' && parked.get(c.id);
  if (p) {
    parked.delete(c.id);
    p.video.className = video.className;
    video.replaceWith(p.video);
    p.onState = onState;
    if (p.state) onState(p.state);
    p.show(true);
  } else {
    p = new Player(video, `/api/live/${c.id}/${q}`, onState, () => keepStill(video, c.id));
    if (q === 'sub') p.camera = c.id;
  }
  players.push(p);
  return p;
}

// A video that is only removed from the page keeps its connection, and browsers
// allow very few of them.
function dropVideo() {
  const video = $('#watch video');
  if (!video) return;
  rec.open = null;
  video.pause();
  video.removeAttribute('src');
  video.load();
}

let watcher;
function stopPlayers() {
  watcher?.disconnect();
  dropVideo();
  for (const p of players) {
    if (!p.camera || parked.has(p.camera)) {
      p.stop();
      continue;
    }
    keepStill(p.video, p.camera);
    p.onState = () => {};
    p.video.muted = true;
    p.show(false);
    parked.set(p.camera, p);
  }
  players = [];
}

// In the grid only the pictures on screen are played.
function playGrid() {
  const running = new Map();
  watcher = new IntersectionObserver((entries) => {
    for (const e of entries) {
      const c = cameras.find((x) => x.id === e.target.dataset.v);
      if (!c) continue;
      if (running.has(e.target)) running.get(e.target).show(e.isIntersecting);
      else if (e.isIntersecting) running.set(e.target, play(e.target, c, 'sub'));
    }
  }, { root: main, rootMargin: '300px' });
  $$('.grid .pic').forEach((e) => {
    // Those still here are back before the page is even painted.
    const c = cameras.find((x) => x.id === e.dataset.v);
    if (parked.has(c.id)) running.set(e, play(e, c, 'sub'));
    watcher.observe(e);
  });
}

/* screens */

function route() {
  const [view, id] = location.hash.slice(1).split('/');
  if (view === 'settings') return { view, camera: null };
  if (view === 'recordings' && me.recordings) return { view, camera: null, setup: id === 'settings' && me.admin };
  return { view: 'live', camera: cameras.find((c) => view === 'camera' && c.id === id) || null };
}

function draw() {
  stopPlayers();
  clearInterval(meters);
  if (call && (!me || route().camera?.id !== call.camera)) call.mic.stop();
  if (!me) return;
  const { view, camera, setup } = route();
  $('#nav').hidden = false;
  $('#nav').setAttribute('aria-label', t('menu'));
  $('#nav').innerHTML = ['live', ...(me.recordings ? ['recordings'] : []), 'settings']
    .map((v) => `<button data-a="go" data-v="${v}" ${v === view ? 'aria-current="page"' : ''}><span class="pill">${ICONS[v]}</span>${esc(t(v))}</button>`)
    .join('');
  if (view === 'settings') drawSettings();
  else if (setup) drawRecordingSetup();
  else if (view === 'recordings') drawRecordings();
  else if (camera) drawCamera(camera);
  else drawLive();
  tick();
}

function drawLive() {
  const used = places.filter((p) => cameras.some((c) => c.placeId === p.id));
  if (!used.some((p) => p.id === place)) place = '';
  const shown = cameras.filter((c) => !place || c.placeId === place);
  if (!cameras.length) {
    main.innerHTML = `<div class="none"><h1>${esc(t('empty_title'))}</h1><p class="soft">${esc(t(me.admin ? 'empty_text' : 'empty_guest'))}</p>
      ${me.admin ? `<button class="btn pri" data-a="edit" data-v="">${ICONS.plus}${esc(t('add_camera'))}</button>` : ''}</div>`;
    return;
  }
  main.innerHTML = `<div class="head"><h1>${esc(t('live'))}</h1>
    ${used.length > 1 ? segment('place', place, [['', t('all')], ...used.map((p) => [p.id, p.name])], t('place')) : ''}
    <div class="end"><span class="soft" id="count"></span>
      <button class="btn ic pcol" data-a="phoneCols" aria-label="${esc(t('per_row'))}">${prefs.phoneCols === 1 ? ICONS.live : ICONS.one}</button>
      <span class="cols">${segment('cols', prefs.cols, [[2, t('large')], [3, t('medium')], [4, t('small')]], t('size'))}</span></div></div>
    <div class="grid ${prefs.phoneCols === 2 ? 'p2' : ''}">${shown
      .map((c) => `<button class="pic fit-${c.fit}" data-a="open" data-v="${c.id}" aria-label="${esc(t('open_camera', { name: c.name }))}">${picture(c, true)}</button>`)
      .join('')}</div>`;
  $('.grid').style.setProperty('--n', prefs.cols);
  $$('.grid .pic').forEach((e, i) => frame(e, shown[i]));
  count();
  playGrid();
}

// The server checks cameras every 20 seconds; a playing picture is newer proof.
function count() {
  const e = $('#count');
  const playing = new Set($$('.pic[data-state=playing]').map((x) => x.dataset.v));
  if (e) e.textContent = t('online_count', { on: cameras.filter((c) => c.online || playing.has(c.id)).length, all: cameras.length });
}

const CODEC = { h264: 'H.264', hevc: 'H.265' };
const streamText = (i) => `${i.width}×${i.height}, ${CODEC[i.video] || i.video}`;

function drawCamera(c) {
  const i = c.info;
  const q = c.hasSub ? quality : 'main';
  main.innerHTML = `<div class="head"><button class="btn ic" data-a="go" data-v="live" aria-label="${esc(t('back'))}">${ICONS.back}</button><h1>${esc(c.name)}</h1>
    <div class="end">${me.recordings ? `<button class="btn ic" data-a="past" data-v="${c.id}" aria-label="${esc(t('recordings'))}">${ICONS.recordings}</button>` : ''}${c.hasSub ? segment('quality', q, [['main', t('full_quality')], ['sub', t('data_saver')]], t('quality')) : ''}</div></div>
    <div class="pic big fit-${c.fit}" id="big">${picture(c)}${leave()}</div>
    <div class="tool">${c.talk ? `<button class="btn" id="talk" data-a="talk" data-v="${c.id}"></button>` : ''}
      <button class="btn" data-a="sound" ${i.audio ? '' : 'disabled'} aria-pressed="${sound}" aria-label="${esc(t('sound'))}">${sound && i.audio ? ICONS.sound : ICONS.mute}<span class="txt">${esc(t(!i.audio ? 'no_sound' : sound ? 'sound_on' : 'sound_off'))}</span></button>
      <button class="btn" data-a="photo" aria-label="${esc(t('save_picture'))}">${ICONS.photo}<span class="txt">${esc(t('save_picture'))}</span></button>
      <button class="btn" data-a="full" aria-label="${esc(t('full_screen'))}">${ICONS.full}<span class="txt">${esc(t('full_screen'))}</span></button>
      <span class="row push"><button class="btn ic" data-a="step" data-v="-1" aria-label="${esc(t('previous'))}">${ICONS.back}</button><button class="btn ic" data-a="step" data-v="1" aria-label="${esc(t('next'))}">${ICONS.next}</button></span>
    </div><p class="soft sm" id="note">${esc(q === 'main' ? streamText(i) : t('low_note'))}</p>`;
  // Shown whole, a single camera needs no bars: there is nothing to line up with.
  frame($('#big'), c, c.fit === 'whole' ? ownShape(c) : shapeOf(c));
  play($('#big'), c, q);
  $('#big video').muted = !(sound && i.audio);
  showTalk();
}

/* recordings */

let meters; // timer of the page with the recording settings
// t is the moment on screen. open is the clip in the player, events the list.
const rec = { camera: '', day: '', all: false, clips: null, events: [], from: 0, to: 0, t: null, open: null, shown: 60, speed: 1, drag: false };
const STRIP = 600_000; // the lower strip shows ten minutes
const recCamera = () => cameras.find((c) => c.id === rec.camera);
const now = () => Date.now() + clockShift;
const today = () => new Date(now()).toLocaleDateString('sv', { timeZone: recCamera().tz }); // 2026-12-23
const shownDay = () => rec.day || today();
const clipKey = (c) => `${c.camera}/${c.start}`;
const timeText = (t, tz = recCamera().tz) => clock(tz, t).slice(11);
const lengthText = (ms) => {
  const s = Math.max(1, Math.round(ms / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
};
const sizeText = (b) => (b >= 1e12 ? `${(b / 1e12).toFixed(1)} TB` : b >= 1e9 ? `${(b / 1e9).toFixed(1)} GB` : `${Math.round(b / 1e6)} MB`);

function drawRecordings() {
  if (!cameras.length) {
    main.innerHTML = `<div class="none"><h1>${esc(t('empty_title'))}</h1></div>`;
    return;
  }
  if (!recCamera()) rec.camera = (cameras.find((c) => c.record) || cameras[0]).id;
  main.innerHTML = `<div class="head"><h1>${esc(t('recordings'))}</h1>
    <select id="recCamera" aria-label="${esc(t('camera'))}">${cameras.map((c) => `<option value="${c.id}" ${c.id === rec.camera ? 'selected' : ''}>${esc(c.name)}</option>`).join('')}</select>
    <div class="end"><span class="day"><button class="btn ic" data-a="day" data-v="-1" aria-label="${esc(t('day_before'))}">${ICONS.back}</button><input type="date" id="recDay" aria-label="${esc(t('day'))}" value="${shownDay()}" max="${today()}" required><button class="btn ic" data-a="day" data-v="1" aria-label="${esc(t('day_after'))}" ${shownDay() >= today() ? 'disabled' : ''}>${ICONS.next}</button></span>
    ${me.admin ? `<button class="btn ic" data-a="go" data-v="recordings/settings" aria-label="${esc(t('recording_settings'))}">${ICONS.settings}</button>` : ''}</div></div>
    <div class="two recs"><div id="watch"></div><section><div class="row gap"><h2 id="found"></h2>${segment('all', rec.all, [[false, t('this_camera')], [true, t('all')]], t('cameras'))}</div><div class="list" id="clips"></div></section></div>`;
  clearTimeout(opening);
  loaded = '';
  rec.open = rec.clips = null;
  drawPlayer();
  loadClips();
}

function drawPlayer() {
  const cam = recCamera();
  const quiet = !cam.info.audio;
  $('#watch').innerHTML = `<div class="pic big fit-${cam.fit}" id="big"><video data-a="play" ${alike(ownShape(cam), shapeOf(cam)) ? 'class="near"' : ''} playsinline preload="auto" disablepictureinpicture></video><span class="ck" data-tz="${esc(cam.tz)}" data-at="rec"></span><span class="msg" id="gap" hidden></span>${leave()}</div>
    <div class="tool play-tool"><button class="btn ic" data-a="skip" data-v="-1" aria-label="${esc(t('earlier'))}">${ICONS.prevClip}</button><button class="btn pri play" id="play" data-a="play"></button><button class="btn ic" data-a="skip" data-v="1" aria-label="${esc(t('later'))}">${ICONS.nextClip}</button>
      <button class="btn ic" id="speed" data-a="speed"></button><button class="btn ic" data-a="recSound" ${quiet ? 'disabled' : ''} aria-label="${esc(t(quiet ? 'no_sound' : 'sound'))}" aria-pressed="${sound}">${sound && !quiet ? ICONS.sound : ICONS.mute}</button>
      <button class="btn push" id="save" data-a="save" disabled aria-label="${esc(t('download'))}">${ICONS.download}<span class="txt">${esc(t('download'))}</span></button><button class="btn ic" data-a="full" aria-label="${esc(t('full_screen'))}">${ICONS.full}</button></div>
    <div class="bar whole" id="whole" role="slider" tabindex="0" aria-label="${esc(t('time_of_day'))}" aria-valuemin="0"><div id="marks"></div><span class="fut"></span><span class="head-line"></span><div class="bub" hidden><span class="pic"><img alt=""></span><b></b></div></div>
    <div class="hrs" id="hours"></div>
    <div class="bar strip" id="strip"><div id="near"></div><span class="head-line"></span></div>
    <p class="soft sm" id="barNote">${esc(t(cam.always ? 'timeline_note_always' : 'timeline_note'))}</p>`;
  frame($('#big'), cam, cam.fit === 'whole' ? ownShape(cam) : shapeOf(cam));
  frame($('.bub .pic'), cam);
  const video = $('#big video');
  video.muted = !sound;
  video.addEventListener('timeupdate', () => {
    if (rec.drag || !rec.open || video.seeking || video.readyState < 2 || rec.wait != null) return;
    rec.t = rec.open.start + video.currentTime * 1000;
    showTime();
  });
  video.addEventListener('loadedmetadata', () => {
    video.playbackRate = rec.speed;
    if (rec.wait != null) moveVideo();
  });
  video.addEventListener('seeked', () => rec.wait != null && moveVideo());
  video.addEventListener('ended', () => rec.open && !rec.drag && follow());
  video.addEventListener('play', showPlaying);
  video.addEventListener('pause', showPlaying);
  video.addEventListener('error', () => rec.open && showGap('unsupported_title', 'unsupported_clip'));
  bindBars();
  showSpeed();
  showPlaying();
}

async function loadClips() {
  const { day, camera, all } = rec;
  let d;
  try {
    d = await api('GET', `clips?day=${shownDay()}&zone=${encodeURIComponent(recCamera().tz)}&camera=${all ? '' : camera}`);
  } catch (e) {
    if (!rec.clips) toast(errorText(e));
    return;
  }
  if (!$('#clips') || rec.day !== day || rec.camera !== camera || rec.all !== all) return; // somebody was faster
  const first = !rec.clips;
  const same = !first && rec.list && rec.from === d.from && rec.list.map(clipKey).join() === d.clips.map(clipKey).join();
  Object.assign(rec, { from: d.from, to: d.to });
  if (!same) {
    rec.list = d.clips;
    rec.clips = d.clips.filter((c) => c.camera === camera).reverse(); // oldest first
    rec.events = d.clips.flatMap(eventsOf).sort((a, b) => b.at - a.at);
    joinEvents();
    drawMarks();
    drawEvents();
  }
  if (first) {
    const at = rec.t != null && rec.t >= rec.from && rec.t < rec.to && (clipAt(rec.t) || !rec.moved) ? rec.t : rec.clips.at(-1)?.start;
    rec.moved = false;
    seek(at ?? rec.from, rec.start);
    rec.start = false;
  } else showTime();
}

/* What happened: a clip that was saved because of movement, or a moving part
   of a video that is always recorded. */
const eventsOf = (c) =>
  c.always
    ? (c.moves || []).map(([a, b], i) => ({ camera: c.camera, clip: c, at: c.start + a, end: c.start + b, see: i ? Math.floor((a + 2000) / 1000) : null }))
    : [{ camera: c.camera, clip: c, at: c.start, end: c.start + c.length, see: null }];

// Movement that goes on in the next file is still one movement.
function joinEvents() {
  const latest = {};
  rec.events = rec.events
    .reverse()
    .filter((e) => {
      const last = latest[e.camera];
      if (e.clip.always && last?.clip.always && last.clip !== e.clip && e.at - last.end < 10_000) {
        last.end = Math.max(last.end, e.end);
        return false;
      }
      latest[e.camera] = e;
      return true;
    })
    .reverse();
}

// Where to start watching: a little earlier, if that was recorded.
const before = (e) => (e.clip.always ? Math.max(e.at - 3000, e.clip.start, rec.from) : e.at);
const ownEvents = () => rec.events.filter((e) => e.camera === rec.camera);
const clipAt = (at) => rec.clips?.findLast((c) => c.start <= at && at < c.start + c.length);
const limit = () => Math.min(rec.to - 1, now());

// Puts coloured blocks on a bar. from and to are the ends of the bar.
function blocks(box, list, from, to) {
  box.replaceChildren(
    ...list.map(([a, b, kind]) => {
      const e = document.createElement('i');
      e.className = kind;
      e.style.left = `${((a - from) / (to - from)) * 100}%`;
      e.style.width = `${((b - a) / (to - from)) * 100}%`;
      return e;
    }),
  );
}

// Neighbours that would touch on the screen become one block.
function merged(list, gap) {
  const out = [];
  for (const [a, b, kind] of list) {
    const last = out.at(-1);
    if (last && a - last[1] <= gap) last[1] = Math.max(last[1], b);
    else out.push([a, b, kind]);
  }
  return out;
}

const spans = () => [
  rec.clips.filter((c) => c.always).map((c) => [c.start, c.start + c.length, 'calm']),
  ownEvents().reverse().map((e) => [e.at, e.end, 'mo']),
];

function drawMarks() {
  const { from, to } = rec;
  const [calm, moving] = spans().map((x) => merged(x, 30_000));
  const inside = ([a, b, kind]) => [Math.max(a, from), Math.min(b, to), kind];
  blocks($('#marks'), [...calm, ...moving].map(inside), from, to);
  $('#hours').replaceChildren(
    ...[0, 1, 2, 3, 4].map((i) => {
      const e = document.createElement('span');
      e.textContent = i === 4 ? '24:00' : timeText(from + ((to - from) * i) / 4).slice(0, 5);
      return e;
    }),
  );
}

function showTime() {
  if (!rec.clips || rec.t == null) return;
  const { t: at, from, to } = rec;
  const part = (x) => `${Math.min(Math.max((x - from) / (to - from), 0), 1) * 100}%`;
  const bar = $('#whole');
  $('.head-line', bar).style.left = part(at);
  $('.fut', bar).style.left = part(now());
  bar.setAttribute('aria-valuemax', Math.round((to - from) / 1000));
  bar.setAttribute('aria-valuenow', Math.round((at - from) / 1000));
  bar.setAttribute('aria-valuetext', timeText(at));
  const [a, b] = [at - STRIP / 2, at + STRIP / 2];
  const seen = spans().flatMap((x) => merged(x, 2000)).filter((x) => x[1] > a && x[0] < b);
  blocks($('#near'), seen, a, b);
  for (let m = Math.ceil(a / 120_000) * 120_000; m < b; m += 120_000) {
    const e = document.createElement('u');
    e.textContent = timeText(m).slice(0, 5);
    e.style.left = `${((m - a) / STRIP) * 100}%`;
    $('#near').append(e);
  }
  const event = eventAt(at);
  $$('.clip').forEach((e) => (event && e.dataset.v === `${event.camera}/${event.at}` ? e.setAttribute('aria-current', 'true') : e.removeAttribute('aria-current')));
  tick();
}

function showGap(title, text) {
  const gap = $('#gap');
  gap.hidden = !title;
  if (!title) return;
  const later = rec.clips.some((c) => c.start > rec.t);
  gap.innerHTML = `${esc(t(title))}${text ? `<small>${esc(t(text))}</small>` : later ? `<button class="btn pri" data-a="skip" data-v="1">${esc(t('go_next'))}</button>` : ''}`;
}

function showPlaying() {
  const b = $('#play');
  const on = !$('#big video').paused;
  b.innerHTML = on ? ICONS.pause : ICONS.play;
  b.dataset.on = on;
  b.setAttribute('aria-label', t(on ? 'pause' : 'play'));
}

function showSpeed() {
  $('#speed').textContent = `${rec.speed}×`;
  $('#speed').setAttribute('aria-label', t('speed', { n: rec.speed }));
  $('#big video').playbackRate = rec.speed;
}

// The player is asked for one position at a time; only the latest one counts.
function moveVideo() {
  const video = $('#big video');
  if (video.readyState < 1 || video.seeking) return;
  const to = rec.wait;
  rec.wait = null;
  if (Math.abs(video.currentTime - to) > 0.05) video.currentTime = Math.min(to, Math.max(0, video.duration - 0.1));
}

let opening; // timer until the player gets its next clip
let loaded = ''; // the clip it has
function seek(at, go) {
  rec.t = Math.max(rec.from, Math.min(limit(), at));
  const video = $('#big video');
  const c = clipAt(rec.t);
  const goOn = go ?? !video.paused;
  clearTimeout(opening);
  if (!c) {
    rec.open = rec.wait = null;
    video.pause();
    video.removeAttribute('src');
    loaded = '';
    video.load();
    showGap(rec.clips.length ? 'nothing_here' : cameras.every((x) => !x.record) ? 'nothing_records' : 'no_recordings');
    $('#save').disabled = true;
    return showTime();
  }
  showGap();
  rec.wait = (rec.t - c.start) / 1000;
  const start = () => goOn && video.play().catch(() => {});
  rec.open = c;
  if (loaded === clipKey(c)) {
    moveVideo();
    start();
  } else {
    const url = `/api/clips/${clipKey(c)}`;
    $('#save').disabled = false;
    // Dragging across many clips must not load them all.
    opening = setTimeout(() => {
      loaded = clipKey(c);
      video.src = `${url}/video`;
      video.playbackRate = rec.speed;
      start();
    }, rec.drag ? 150 : 0);
  }
  showTime();
}

// At the end of a clip the next one follows, however much later it began.
function follow() {
  const next = rec.clips.find((c) => c.start > rec.open.start);
  if (next) return seek(next.start, true);
  toast(t('last_clip'));
}

function skip(way) {
  const list = ownEvents().map(before).reverse();
  // A camera that always records may have had a quiet day: then go from file to file.
  const starts = list.length ? list : rec.clips.map((c) => c.start);
  const to = way > 0 ? starts.find((x) => x > rec.t + 500) : starts.findLast((x) => x < rec.t - 3000);
  if (to == null) return toast(t(way > 0 ? 'last_clip' : 'first_clip'));
  seek(to);
}

/* downloads */

const making = { id: '' }; // the video the server is preparing
const eventAt = (at) => rec.events.find((e) => e.camera === rec.camera && at >= e.at - 3500 && at < e.end);

function saveDialog() {
  const c = rec.open;
  if (!c) return;
  $('#big video').pause();
  const e = c.always && eventAt(rec.t);
  rec.save = { whole: [c.start, c.start + c.length], move: e ? [before(e), e.end + 3000] : null, part: e ? 'move' : 'whole' };
  dialog(`<form id="saveClip"><h2 id="dt">${esc(t('download'))}</h2><p><b>${esc(recCamera().name)}</b><br><span id="saveTime"></span></p>
    ${e ? `<div class="under">${segment('part', 'move', [['move', t('this_movement')], ['whole', t('whole_file')]], t('download'))}</div>` : ''}
    <label class="sw under"><span>${esc(t('with_clock'))}<small>${esc(t('with_clock_note'))}</small></span><input type="checkbox" name="clock" ${prefs.clock === 'off' ? '' : 'checked'}></label>
    <div class="err"></div><div id="making" hidden><p class="soft" role="status"></p><progress max="1" value="0"></progress></div>
    <div class="acts"><button type="button" class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn pri">${esc(t('download'))}</button></div></form>`);
  saveTime();
}

function saveTime() {
  const [a, b] = rec.save[rec.save.part];
  $('#saveTime').textContent = `${timeText(a)} – ${timeText(b)} (${lengthText(b - a)})`;
}

function fetchFile(url) {
  const a = document.createElement('a');
  a.href = url;
  a.download = '';
  a.click();
}

async function saveClip(form) {
  const clocked = form.clock.checked;
  if (!clocked && rec.save.part === 'whole') { // the file as it is
    fetchFile(`/api/clips/${clipKey(rec.open)}/download`);
    return closeDialog();
  }
  const [from, to] = rec.save[rec.save.part].map(Math.round);
  const say = (text, value) => {
    $('#making').hidden = false;
    $('#making p').textContent = text;
    $('progress', form).value = value;
  };
  $$('.pri,.seg button,input', form).forEach((x) => (x.disabled = true));
  try {
    const { id } = await api('POST', 'exports', { camera: rec.camera, from, to, clock: clocked ? (prefs.clock === 'right' ? 'right' : 'left') : 'off' });
    if (!form.isConnected) return api('DELETE', 'exports/' + id);
    making.id = id;
    let misses = 0;
    while (form.isConnected && making.id === id) {
      let d;
      try {
        d = await api('GET', 'exports/' + id);
        misses = 0;
      } catch (e) {
        if (e.message !== 'offline' || ++misses > 20) throw e;
      }
      if (!form.isConnected) return;
      if (d?.ready) {
        making.id = ''; // from here on, closing the dialog must not remove the file
        const url = `/api/exports/${id}/file`;
        say(t('making_ready'), 1);
        $('.acts', form).innerHTML = `<a class="btn" href="${url}" download>${esc(t('download_again'))}</a><button type="button" class="btn pri" data-a="close">${esc(t('close'))}</button>`;
        $('.acts .pri', form).focus();
        return fetchFile(url);
      }
      if (d) say(t('making', { n: Math.floor(d.done * 100) }), d.done);
      await new Promise((done) => setTimeout(done, 700));
    }
  } catch (e) {
    making.id = '';
    if (!form.isConnected) return;
    $('.err', form).textContent = errorText(e);
    $('#making').hidden = true;
    $$('.pri,.seg button,input', form).forEach((x) => (x.disabled = false));
  }
}

function bindBars() {
  const whole = $('#whole');
  const strip = $('#strip');
  const bub = $('.bub');
  const place = (e) => {
    const r = whole.getBoundingClientRect();
    return Math.max(0, Math.min(1, (e.clientX - r.left) / r.width));
  };
  const timeAt = (e) => rec.from + place(e) * (rec.to - rec.from);
  // Movement next to the pointer counts as hit, because the marks are narrow.
  const near = (at) => {
    const reach = ((rec.to - rec.from) / whole.clientWidth) * (clipAt(at) ? 3 : 6);
    const away = (e) => (at < e.at ? e.at - at : at > e.end ? at - e.end : 0);
    return ownEvents().filter((e) => away(e) <= reach).sort((a, b) => away(a) - away(b))[0];
  };
  const target = (pointed) => {
    const at = Math.min(pointed, limit());
    const e = near(at);
    return e && (at < e.at || at >= e.end) ? before(e) : at;
  };
  let looking;
  const look = (e) => {
    let at = timeAt(e);
    // The latest marks reach a little into the future, being wider than they are long.
    bub.hidden = !rec.clips || at > limit() + ((rec.to - rec.from) / whole.clientWidth) * 8;
    at = Math.min(at, limit());
    if (bub.hidden) return;
    const w = whole.clientWidth;
    bub.style.left = `${Math.max(92, Math.min(w - 92, place(e) * w))}px`;
    const event = near(at);
    const to = event && (at < event.at || at >= event.end) ? event.at : at;
    const c = event?.clip || clipAt(at);
    $('b', bub).textContent = c ? timeText(to).slice(0, 5) : `${timeText(at).slice(0, 5)} · ${t('nothing')}`;
    $('.pic', bub).hidden = !c;
    if (!c) return;
    const from = clipAt(to) || c;
    // One picture per ten seconds is plenty, and the browser keeps them.
    const url = `/api/clips/${clipKey(from)}/picture${from.always ? `?at=${Math.max(0, Math.round((to - from.start) / 10_000) * 10)}` : ''}`;
    const img = $('img', bub);
    if (img.getAttribute('src') === url) return;
    clearTimeout(looking);
    looking = setTimeout(() => (img.src = url), 120);
  };
  const release = () => {
    rec.drag = false;
    bub.hidden = true;
  };
  let go = false;
  const grab = (box, e) => {
    if (!rec.clips || e.button) return false;
    box.setPointerCapture(e.pointerId);
    go = !$('#big video').paused;
    $('#big video').pause();
    return (rec.drag = true);
  };
  const drop = () => {
    if (!rec.drag) return;
    release();
    seek(rec.t, go);
  };
  whole.onpointerdown = (e) => {
    if (!grab(whole, e)) return;
    look(e);
    seek(target(timeAt(e)), false);
  };
  whole.onpointermove = (e) => {
    look(e);
    if (rec.drag) seek(target(timeAt(e)), false);
  };
  whole.onpointerup = drop;
  whole.onpointercancel = drop;
  whole.onpointerleave = () => rec.drag || (bub.hidden = true);
  whole.onkeydown = (e) => {
    const step = { ArrowLeft: -5, ArrowRight: 5, PageDown: -600, PageUp: 600 }[e.key];
    if (!step || !rec.clips) return;
    e.preventDefault();
    seek(rec.t + step * 1000);
  };
  let x;
  let from;
  strip.onpointerdown = (e) => grab(strip, e) && ([x, from] = [e.clientX, rec.t]);
  strip.onpointermove = (e) => rec.drag && seek(from - ((e.clientX - x) / strip.clientWidth) * STRIP, false);
  strip.onpointerup = drop;
  strip.onpointercancel = drop;
}

function drawEvents() {
  const row = (e) => {
    const cam = cameras.find((x) => x.id === e.camera);
    if (!cam) return '';
    return `<button class="clip" data-a="event" data-v="${e.camera}/${e.at}"><img src="/api/clips/${clipKey(e.clip)}/picture${e.see == null ? '' : `?at=${e.see}`}" loading="lazy" alt=""><span><b>${esc(timeText(e.at, cam.tz))}</b><br><span class="soft sm">${esc(`${rec.all ? cam.name + ' · ' : ''}${lengthText(e.end - e.at)}`)}</span></span></button>`;
  };
  const off = cameras.every((c) => !c.record);
  const n = rec.events.length;
  $('#found').textContent = t('movements', { n });
  $('#clips').innerHTML = n
    ? rec.events.slice(0, rec.shown).map(row).join('') + (n > rec.shown ? `<button class="btn" data-a="more">${esc(t('show_more'))}</button>` : '')
    : `<p class="soft">${esc(t(off ? 'nothing_records' : rec.list.length ? 'no_movement' : 'no_recordings'))}</p>${off && me.admin ? `<button class="btn pri" data-a="go" data-v="recordings/settings">${esc(t('choose_cameras'))}</button>` : ''}`;
}

/* recording settings */

const choices = (now, list) => [...new Set([...list, now])].sort((a, b) => a - b);

const modeOf = (c) => (!c.record ? 'off' : c.always ? 'always' : 'moving');

// When one camera records, or all of them at once.
function modes(c) {
  const current = c ? modeOf(c) : cameras.every((x) => modeOf(x) === modeOf(cameras[0])) ? modeOf(cameras[0]) : '';
  const id = c?.id || '';
  return segment('mode', `${id}/${current}`, ['off', 'moving', 'always'].map((m) => [`${id}/${m}`, t('mode_' + m)]), c?.name || t('all_cameras'));
}

const playsH265 = () => document.createElement('video').canPlayType('video/mp4; codecs="hvc1.1.6.L120.90"') !== '';

async function drawRecordingSetup() {
  const d = await api('GET', 'recording').catch((e) => toast(errorText(e)));
  if (!d || !route().setup) return;
  const s = d.settings;
  const pick = (name, list, label) =>
    `<label class="f">${esc(t(name))}<select data-set="${name}">${choices(s[name], list).map((n) => `<option value="${n}" ${n === s[name] ? 'selected' : ''}>${esc(t(label, { n }))}</option>`).join('')}</select></label>`;
  main.innerHTML = `<div class="head"><button class="btn ic" data-a="go" data-v="recordings" aria-label="${esc(t('recordings'))}">${ICONS.back}</button><h1>${esc(t('recording_settings'))}</h1></div>
    <div class="two"><div><div class="row gap"><p class="soft tip">${esc(t('sensitivity_note'))}</p>${cameras.length > 1 ? `<span class="everyone"><b>${esc(t('all_cameras'))}</b>${modes()}</span>` : ''}</div><div class="cams" id="recCams">${cameras
      .map((c) => `<div class="cam rcam" data-id="${c.id}"><div class="rhead"><span><b>${esc(c.name)}</b><small class="state soft"></small></span>${modes(c)}</div>
        <div class="tune" ${c.record ? '' : 'hidden'}><label class="soft sm">${esc(t('sensitivity'))}<input type="range" min="1" max="10" value="${c.sensitivity}" data-rec="${c.id}"></label><div class="meter" aria-hidden="true"><span></span></div>
          <button class="btn masked" data-a="mask" data-v="${c.id}">${ICONS.mask}<span>${esc(maskText(c))}</span></button></div></div>`)
      .join('') || `<p class="soft">${esc(t('empty_title'))}</p>`}</div></div>
    <div class="card">${pick('days', [3, 7, 14, 30, 60, 90], 'n_days')}${pick('before', [3, 5, 10, 15], 'n_seconds')}${pick('after', [5, 10, 20, 30, 60], 'n_seconds')}${pick('minutes', [1, 2, 5, 10, 15, 30, 60], 'n_minutes')}<p class="soft sm gap">${esc(t('minutes_note'))}</p>
      <label class="f">${esc(t('size'))}<select data-set="size" ${d.shrink || s.size !== 'original' ? '' : 'disabled'}>${['original', 'small', 'smallest'].map((x) => `<option value="${x}" ${x === s.size ? 'selected' : ''}>${esc(t('size_' + x))}</option>`).join('')}</select></label><p class="soft sm gap">${esc(t(!d.shrink ? 'size_no_chip' : playsH265() ? 'size_note' : 'size_no_play'))}</p><p class="soft sm" id="space"></p></div></div>`;
  $$('input[type=range]').forEach(slide);
  showMeters(d);
  meters = setInterval(async () => {
    if (document.hidden) return;
    const now = await api('GET', 'recording').catch(() => null);
    if (now && $('#recCams')) showMeters(now);
  }, 1000);
}

const slide = (e) => e.style.setProperty('--v', `${((e.value - 1) / 9) * 100}%`);

function showMeters(d) {
  $('#space').textContent = t('space', { used: sizeText(d.used), free: sizeText(d.free) });
  if (mask) {
    mask.spots = cellsOf(d.cameras[mask.id]?.spots);
    drawMask();
  }
  $$('.rcam').forEach((row) => {
    const s = d.cameras[row.dataset.id];
    row.dataset.state = s?.state || 'off';
    $('.state', row).textContent = t('rec_' + (s?.state || 'off'));
    // Enough movement (1) is the line in the middle.
    $('.meter', row).style.setProperty('--l', s ? s.level / (s.level + 1) : 0);
  });
}

/* the parts of a picture where movement doesn't count */

const COLS = 32;
const ROWS = 18;
const cellsOf = (hex) => Uint8Array.from({ length: COLS * ROWS }, (_, i) => (parseInt(hex?.[i >> 2] || '0', 16) >> (3 - (i & 3))) & 1);
const hexOf = (cells) => {
  let s = '';
  for (let i = 0; i < cells.length; i += 4) s += (cells[i] * 8 + cells[i + 1] * 4 + cells[i + 2] * 2 + cells[i + 3]).toString(16);
  return s;
};
const covered = (cells) => cells.reduce((a, b) => a + b, 0) / cells.length;
const percent = (part) => (part && Math.max(1, Math.min(99, Math.round(part * 100)))) || 0;
function maskText(c) {
  const part = covered(cellsOf(c.mask));
  return t('mask_button') + (part ? ` · ${part === 1 ? 100 : percent(part)} %` : '');
}

let mask = null; // what the open dialog is painting

function maskDialog(id) {
  const c = cameras.find((x) => x.id === id);
  mask = { id, cells: cellsOf(c.mask), spots: cellsOf(''), on: 1, brush: 1, cursor: null };
  dialog(`<h2 id="dt">${esc(t('mask_title', { name: c.name }))}</h2><p class="soft">${esc(t('mask_text'))}</p>
    <div class="pic" id="mask" data-v="${id}">${picture(c)}<canvas id="paint" tabindex="0" role="img" aria-label="${esc(t('mask_keys'))}" width="960" height="${Math.round(960 / ownShape(c))}"></canvas></div>
    <div class="row brushes">${segment('maskTool', 1, [[1, t('mask_add')], [0, t('mask_remove')]], t('mask_tool'))}${segment('brush', 1, [[0, t('brush_small')], [1, t('brush_large')]], t('brush'))}<button type="button" class="btn" data-a="clearMask">${esc(t('mask_clear'))}</button></div>
    <p class="soft sm" id="maskNote" role="status"></p>
    <div class="acts"><button class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn pri" data-a="saveMask">${esc(t('save'))}</button></div>`);
  const box = $('#mask');
  frame(box, c, ownShape(c));
  play(box, c, 'sub'); // the same video that is searched for movement
  const paint = $('#paint');
  let last = null;
  const at = (e) => {
    const r = paint.getBoundingClientRect();
    return [Math.floor(((e.clientX - r.left) / r.width) * COLS), Math.floor(((e.clientY - r.top) / r.height) * ROWS)];
  };
  paint.onpointerdown = (e) => {
    if (e.button) return;
    paint.setPointerCapture(e.pointerId);
    mask.cursor = null;
    last = at(e);
    dab(...last);
    drawMask();
  };
  paint.onpointermove = (e) => {
    if (!last) return;
    const [x, y] = at(e);
    // A quick stroke skips cells: fill in the way from the last one.
    const steps = Math.max(Math.abs(x - last[0]), Math.abs(y - last[1]));
    for (let i = 1; i <= steps; i++) dab(Math.round(last[0] + ((x - last[0]) * i) / steps), Math.round(last[1] + ((y - last[1]) * i) / steps));
    last = [x, y];
    if (steps) drawMask();
  };
  paint.onpointerup = paint.onpointercancel = () => (last = null);
  paint.onblur = () => {
    if (mask) mask.cursor = null;
    drawMask();
  };
  paint.onkeydown = (e) => {
    const step = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1], ' ': [0, 0] }[e.key];
    if (!step) return;
    e.preventDefault();
    const [x, y] = mask.cursor || [COLS / 2, ROWS / 2];
    mask.cursor = [Math.min(COLS - 1, Math.max(0, x + step[0])), Math.min(ROWS - 1, Math.max(0, y + step[1]))];
    if (e.key === ' ') dab(...mask.cursor);
    drawMask();
  };
  drawMask();
}

function dab(x, y) {
  for (let j = Math.max(0, y - mask.brush); j <= Math.min(ROWS - 1, y + mask.brush); j++) {
    for (let i = Math.max(0, x - mask.brush); i <= Math.min(COLS - 1, x + mask.brush); i++) mask.cells[j * COLS + i] = mask.on;
  }
}

function drawMask() {
  const paint = $('#paint');
  if (!mask || !paint) return;
  const g = paint.getContext('2d');
  const w = paint.width / COLS;
  const h = paint.height / ROWS;
  const each = (cells, f) => cells.forEach((on, i) => on && f((i % COLS) * w, Math.floor(i / COLS) * h));
  g.clearRect(0, 0, paint.width, paint.height);
  g.strokeStyle = '#ffffff24';
  g.lineWidth = 1;
  g.beginPath();
  for (let i = 1; i < COLS; i++) g.moveTo(i * w, 0), g.lineTo(i * w, paint.height);
  for (let i = 1; i < ROWS; i++) g.moveTo(0, i * h), g.lineTo(paint.width, i * h);
  g.stroke();
  // Movement first, so that it shows through what is covered only a little.
  g.fillStyle = '#ffc400a0';
  each(mask.spots, (x, y) => g.fillRect(x, y, w, h));
  g.fillStyle = '#12121cb8';
  each(mask.cells, (x, y) => g.fillRect(x, y, w, h));
  g.strokeStyle = '#ffffff70';
  g.lineWidth = 2;
  g.beginPath();
  each(mask.cells, (x, y) => (g.moveTo(x, y + h), g.lineTo(x + w, y)));
  g.stroke();
  if (mask.cursor) {
    g.strokeStyle = '#fff';
    g.lineWidth = 5;
    g.strokeRect((mask.cursor[0] - mask.brush) * w, (mask.cursor[1] - mask.brush) * h, (2 * mask.brush + 1) * w, (2 * mask.brush + 1) * h);
  }
  const part = covered(mask.cells);
  $('#maskNote').textContent = part === 1 ? t('mask_all') : t('mask_share', { n: percent(part) });
}

async function saveMask() {
  const { id, cells } = mask;
  const c = cameras.find((x) => x.id === id);
  const value = covered(cells) ? hexOf(cells) : '';
  await api('PUT', `cameras/${id}/mask`, { mask: value });
  c.mask = value;
  closeDialog();
  const label = $(`[data-a=mask][data-v="${id}"] span`);
  if (label) label.textContent = maskText(c);
}

async function saveRecordCamera(id, change) {
  const c = cameras.find((x) => x.id === id);
  const want = { record: c.record, always: c.always, sensitivity: c.sensitivity, ...change };
  await api('PUT', `cameras/${id}/recording`, want);
  Object.assign(c, want);
}

async function saveRecordingSetting(name, value) {
  const { settings } = await api('GET', 'recording');
  await api('PUT', 'recording', { ...settings, [name]: name === 'size' ? value : +value });
}

const HUES = [[265, 'blue'], [195, 'teal'], [310, 'violet'], [5, 'rose']];

function drawSettings() {
  main.innerHTML = `<div class="head"><h1>${esc(t('settings'))}</h1>
    ${me.admin ? `<span class="stab">${segment('tab', tab, [['cams', t('cameras')], ['places', t('places')], ['users', t('users')], ['gen', t('general')]], t('settings'))}</span>` : ''}
    <div class="end ${tab}">${me.admin ? `<button class="fab" data-a="edit" data-v="">${ICONS.plus}${esc(t('add_camera'))}</button>` : ''}</div></div>
    <div class="${me.admin ? `two s-${tab}` : 'solo'}">${!me.admin ? '' : `<div>
      <section class="t-cams"><h2 class="gap">${esc(t('cameras'))}</h2><div class="cams" id="order">${cameras
        .map((c) => `<div class="cam" data-id="${c.id}">${me.admin && cameras.length > 1 ? `<button class="grip" data-a="grip" data-v="${c.id}" aria-label="${esc(t('move_camera', { name: c.name }))}">${ICONS.grip}</button>` : ''}<button class="open" ${me.admin ? '' : 'disabled'} data-a="edit" data-v="${c.id}"><span class="dot ${c.online ? '' : 'no'}"></span><span><b>${esc(c.name)}</b><br><span class="soft sm">${esc([placeOf(c)?.name, c.online ? streamText(c.info) : t('offline_title')].filter(Boolean).join(' · '))}</span></span>${me.admin ? ICONS.next : ''}</button></div>`)
        .join('') || `<p class="soft">${esc(t('empty_title'))}</p>`}</div></section>
      <section class="t-places t-more"><div class="row gap"><h2>${esc(t('places'))}</h2>${me.admin ? `<button class="btn push" data-a="editPlace" data-v="">${ICONS.plus}${esc(t('add_place'))}</button>` : ''}</div><div class="cams">${places
        .map((p) => `<div class="cam"><button class="open two-col" ${me.admin ? '' : 'disabled'} data-a="editPlace" data-v="${p.id}"><span><b>${esc(p.name)}</b><br><span class="soft sm">${esc(`${zoneName(p.tz)} · ${t('camera_count', { n: cameras.filter((c) => c.placeId === p.id).length })}`)}</span></span>${me.admin ? ICONS.next : ''}</button></div>`)
        .join('') || `<p class="soft">${esc(t('no_places'))}</p>`}</div></section>
      <section class="t-users t-more"><div class="row gap"><h2>${esc(t('users'))}</h2><button class="btn push" data-a="editUser" data-v="">${ICONS.plus}${esc(t('add_user'))}</button></div><div class="cams">${users
        .map((u) => `<div class="cam"><button class="open two-col" data-a="editUser" data-v="${u.id}"><span><b>${esc(u.name)}</b>${u.name === me.name ? ` <span class="soft">(${esc(t('you'))})</span>` : ''}<br><span class="soft sm">${esc(userAccess(u))}</span></span>${ICONS.next}</button></div>`)
        .join('')}</div>
        <div class="row gap over"><h2>${esc(t('keys'))}</h2><button class="btn push" data-a="addKey" data-v="">${ICONS.plus}${esc(t('add_key'))}</button></div><p class="soft sm gap">${esc(t('keys_note'))}</p><div class="cams">${keys
        .map((k) => `<div class="cam"><button class="open two-col" data-a="removeKey" data-v="${k.id}"><span><b>${esc(k.name)}</b><br><span class="soft sm">${esc(new Date(k.made).toLocaleDateString(document.documentElement.lang, { dateStyle: 'medium' }))}</span></span><span class="danger">${esc(t('remove'))}</span></button></div>`)
        .join('')}</div></section></div>`}
    <section class="t-gen">
      <div class="card"><h2>${esc(t('clock'))}</h2>${segment('clock', prefs.clock, [['left', t('left')], ['right', t('right')], ['off', t('off')]], t('clock'))}<p class="soft sm under">${esc(t('clock_note'))}</p></div>
      <div class="card"><h2>${esc(t('appearance'))}</h2><p class="lb">${esc(t('theme'))}</p>${segment('theme', prefs.theme, [['system', t('automatic')], ['light', t('light')], ['dark', t('dark')]], t('theme'))}
        <p class="lb over">${esc(t('colour'))}</p><div class="hue" role="group" aria-label="${esc(t('colour'))}">${HUES.map(([h, n]) => `<button data-a="hue" data-v="${h}" aria-label="${esc(t(n))}" aria-pressed="${prefs.hue === h}"></button>`).join('')}</div></div>
      <div class="card"><h2>${esc(t('language'))}</h2><select id="lang" aria-label="${esc(t('language'))}">${languageOptions(prefs.lang)}</select><p class="soft sm under">${esc(t('personal_note'))}</p></div>
      <div class="card"><h2>${esc(me.name)}</h2><div class="row"><button class="btn" data-a="password">${esc(t('change_password'))}</button><button class="btn" data-a="logout">${esc(t('log_out'))}</button></div></div>
      <p class="soft sm" id="version">Mirilla ${esc(version)}</p>
    </section></div>`;
  $('#lang').value = prefs.lang;
  $$('.hue button').forEach((b) => b.style.setProperty('--c', b.dataset.v));
}

/* first start and login */

function drawGate(setup) {
  stopPlayers();
  forget();
  $('#nav').hidden = true;
  main.innerHTML = `<div class="gate"><form id="gate" data-setup="${setup}"><img src="/icon.svg" alt="">
    <h1>${setup ? esc(t('welcome')) : 'Mirilla'}</h1><p class="soft">${esc(t(setup ? 'welcome_text' : 'login_text'))}</p><div class="err" role="alert"></div>
    <label class="f">${esc(t('user_name'))}<input type="text" name="name" autocomplete="username" autocapitalize="none" required maxlength="60"></label>
    <label class="f">${esc(t('password'))}<input type="password" name="password" autocomplete="${setup ? 'new-password' : 'current-password'}" required ${setup ? 'minlength="8"' : ''} maxlength="200">${setup ? `<small>${esc(t('password_note'))}</small>` : ''}</label>
    <button class="btn pri">${esc(t(setup ? 'create_user' : 'log_in'))}</button></form></div>`;
  $('#gate input').focus();
}

/* adding and changing cameras */

function zoneField(tz, note = '') {
  const zones = Intl.supportedValuesOf?.('timeZone') || [];
  const here = tz || Intl.DateTimeFormat().resolvedOptions().timeZone;
  if (!zones.includes(here)) zones.unshift(here);
  return `<label class="f" id="zone">${esc(t('time_zone'))}<select name="tz">${zones.map((z) => `<option value="${esc(z)}" ${z === here ? 'selected' : ''}>${esc(zoneName(z))}</option>`).join('')}</select>${note && `<small>${esc(t(note))}</small>`}</label>`;
}

// A camera in a place follows the place's time; only others choose their own.
function placeChosen() {
  const { placeId, newPlace } = $('#camera').elements;
  const p = places.find((x) => x.id === placeId.value);
  const isNew = placeId.value === 'new';
  $('#newPlace').hidden = !isNew;
  newPlace.required = isNew;
  $('#zone').hidden = !!p;
  $('#placeTime').textContent = p ? t('place_sets_time', { tz: zoneName(p.tz) }) : '';
}

// How to fit only matters when the camera's own shape is a different one.
function shapeChosen() {
  const { shape, fit } = $('#camera').elements;
  const c = cameras.find((x) => x.id === $('#camera').dataset.id);
  $('#fit').hidden = !shape.value || (!!c && alike(ownShape(c), SHAPES[shape.value]));
  $('#fitNote').textContent = t(`${fit.value}_note`);
}

const cameraForm = (f) => (f.placeId === 'new' ? { ...f, placeId: '' } : { ...f, newPlace: '' });

function editPlace(p) {
  dialog(`<form id="place" data-id="${p?.id || ''}"><h2 id="dt">${esc(p ? p.name : t('add_place'))}</h2>
    <label class="f">${esc(t('name'))}<input type="text" name="name" value="${esc(p?.name)}" required maxlength="40" autocomplete="off"></label>
    ${zoneField(p?.tz, 'place_clock')}
    <div class="err" role="alert"></div>
    <div class="acts">${p ? `<button type="button" class="btn danger pushed" data-a="removePlace" data-v="${p.id}">${esc(t('remove'))}</button>` : ''}
    <button type="button" class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn pri">${esc(t('save'))}</button></div></form>`);
}

/* users */

function userAccess(u) {
  if (u.admin) return t('can_configure');
  const what = u.limited ? places.filter((p) => u.places.includes(p.id)).map((p) => p.name).join(', ') || t('nothing_visible') : t('all_cameras');
  return u.recordings ? `${what} · ${t('recordings')}` : what;
}

const languageOptions = (now) =>
  `<option value="auto">${esc(t('same_language'))}</option>${Object.entries(LANGUAGES).map(([k, n]) => `<option value="${k}" ${k === now ? 'selected' : ''}>${n}</option>`).join('')}`;

function editUser(u) {
  const own = u?.name === me.name;
  dialog(`<form id="user" data-id="${u?.id || ''}"><h2 id="dt">${esc(u ? u.name : t('add_user'))}</h2>
    <label class="f">${esc(t('user_name'))}<input type="text" name="name" value="${esc(u?.name)}" required maxlength="60" autocomplete="off" autocapitalize="none" spellcheck="false"></label>
    <label class="f">${esc(t('password'))}<input type="password" name="password" autocomplete="new-password" minlength="8" maxlength="200" ${u ? 'placeholder="••••••••"' : 'required'}><small>${esc(t(u ? 'password_kept' : 'password_note'))}</small></label>
    <label class="f">${esc(t('language'))}<select name="lang">${languageOptions(u?.lang)}</select></label>
    <label class="sw"><span>${esc(t('can_configure'))}<small>${esc(t('can_configure_note'))}</small></span><input type="checkbox" name="admin" ${u?.admin ? 'checked' : ''}></label>
    <div id="access"><label class="f">${esc(t('can_see'))}<select name="limited"><option value="">${esc(t('all_cameras'))}</option>${places.length || u?.limited ? `<option value="yes" ${u?.limited ? 'selected' : ''}>${esc(t('some_places'))}</option>` : ''}</select></label>
    <div id="userPlaces" role="group" aria-label="${esc(t('places'))}">${places.map((p) => `<label class="sw"><span>${esc(p.name)}</span><input type="checkbox" name="places" value="${p.id}" ${u?.places.includes(p.id) ? 'checked' : ''}></label>`).join('')}<p class="soft sm">${esc(t('some_places_note'))}</p></div>
    <label class="sw"><span>${esc(t('can_watch'))}<small>${esc(t('can_watch_note'))}</small></span><input type="checkbox" name="recordings" ${u?.recordings && !u.admin ? 'checked' : ''}></label></div>
    <div class="err" role="alert"></div>
    <div class="acts">${u && !own ? `<button type="button" class="btn danger pushed" data-a="removeUser" data-v="${u.id}">${esc(t('remove'))}</button>` : ''}
    <button type="button" class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn pri">${esc(t('save'))}</button></div></form>`);
  accessChosen();
}

/* access keys, for programs such as Home Assistant */

function addKey() {
  dialog(`<form id="key"><h2 id="dt">${esc(t('add_key'))}</h2>
    <label class="f">${esc(t('key_name'))}<input type="text" name="name" value="${keys.length ? '' : 'Home Assistant'}" required maxlength="60" autocomplete="off"><small>${esc(t('key_name_note'))}</small></label>
    <div class="err" role="alert"></div>
    <div class="acts"><button type="button" class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn pri">${esc(t('create_key'))}</button></div></form>`);
  $('#key [name=name]').select();
}

function showKey(key) {
  dialog(`<h2 id="dt">${esc(t('new_key'))}</h2><p class="gap">${esc(t('new_key_note'))}</p>
    <label class="f">${esc(t('key'))}<input type="text" id="newKey" value="${esc(key)}" readonly></label>
    <div class="acts"><button class="btn" data-a="copyKey">${esc(t('copy'))}</button><button class="btn pri" data-a="close">${esc(t('close'))}</button></div>`);
  $('#newKey').select();
}

function accessChosen() {
  const { admin, limited } = $('#user').elements;
  $('#access').hidden = admin.checked;
  $('#userPlaces').hidden = !limited.value;
}

function editPassword() {
  dialog(`<form id="password"><h2 id="dt">${esc(t('change_password'))}</h2>
    <input type="text" name="username" value="${esc(me.name)}" autocomplete="username" hidden>
    <label class="f">${esc(t('old_password'))}<input type="password" name="old" autocomplete="current-password" required maxlength="200"></label>
    <label class="f">${esc(t('new_password'))}<input type="password" name="password" autocomplete="new-password" required minlength="8" maxlength="200"><small>${esc(t('password_note'))}</small></label>
    <div class="err" role="alert"></div>
    <div class="acts"><button type="button" class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn pri">${esc(t('save'))}</button></div></form>`);
  $('#password [name=old]').focus();
}

/* changing the order of cameras: drag the handle, or focus it and use the arrow keys */

let dragged = false;

async function saveOrder() {
  const ids = $$('#order .cam').map((e) => e.dataset.id);
  if (ids.join() === cameras.map((c) => c.id).join()) return;
  const before = cameras;
  cameras = ids.map((id) => cameras.find((c) => c.id === id));
  try {
    await api('PUT', 'order', { cameras: ids });
  } catch (e) {
    cameras = before;
    toast(errorText(e));
    await loadCameras().catch(() => {});
    draw();
  }
}

document.addEventListener('pointerdown', (e) => {
  const grip = e.target.closest('.grip');
  if (!grip || e.button) return;
  const row = grip.closest('.cam');
  dragged = false;
  let y = e.clientY;
  const move = (ev) => {
    if (ev.pointerId !== e.pointerId) return;
    y = ev.clientY;
    if (!dragged && Math.abs(y - e.clientY) < 5) return;
    dragged = true;
    row.classList.add('drag');
    settle();
  };
  // The other rows move around this one: moving the row itself would end the drag.
  const settle = () => {
    for (let n; (n = row.previousElementSibling) && y < middle(n); ) row.after(n);
    for (let n; (n = row.nextElementSibling) && y > middle(n); ) row.before(n);
  };
  const middle = (el) => {
    const r = el.getBoundingClientRect();
    return r.top + r.height / 2;
  };
  const scroll = setInterval(() => {
    if (!dragged) return;
    const r = main.getBoundingClientRect();
    if (y < r.top + 60) main.scrollTop -= 10;
    else if (y > r.bottom - 60) main.scrollTop += 10;
    else return;
    settle();
  }, 16);
  const end = (ev) => {
    if (ev.pointerId !== e.pointerId) return;
    clearInterval(scroll);
    removeEventListener('pointermove', move);
    removeEventListener('pointerup', end);
    removeEventListener('pointercancel', end);
    row.classList.remove('drag');
    if (dragged) saveOrder();
  };
  addEventListener('pointermove', move);
  addEventListener('pointerup', end);
  addEventListener('pointercancel', end);
});

function moveByKey(grip, up) {
  const row = grip.closest('.cam');
  const n = up ? row.previousElementSibling : row.nextElementSibling;
  if (!n) return;
  if (up) row.after(n);
  else row.before(n);
  row.scrollIntoView({ block: 'nearest' });
  const rows = $$('#order .cam');
  toast(t('moved', { name: $('b', row).textContent, n: rows.indexOf(row) + 1, all: rows.length }));
  saveOrder();
}

function editCamera(c) {
  const field = (name, label, value, note = '', extra = '') =>
    `<label class="f">${esc(t(label))}<input type="text" name="${name}" value="${esc(value)}" autocomplete="off" ${extra}>${note && `<small>${esc(t(note))}</small>`}</label>`;
  dialog(`<form id="camera" data-id="${c?.id || ''}"><h2 id="dt">${esc(c ? c.name : t('add_camera'))}</h2>
    ${field('name', 'name', c?.name, '', 'required maxlength="60"')}
    ${field('main', 'address', c?.main, 'address_note', 'required placeholder="rtsp://192.168.1.20/stream1" autocapitalize="none" spellcheck="false"')}
    ${field('sub', 'low_address', c?.sub, 'low_address_note', 'placeholder="rtsp://192.168.1.20/stream2" autocapitalize="none" spellcheck="false"')}
    ${field('doorbell', 'doorbell', c?.doorbell, 'doorbell_note', 'placeholder="192.168.1.20" inputmode="decimal"')}
    <label class="f" id="talkPassword">${esc(t('talk_password'))}<input type="password" name="talkPassword" autocomplete="new-password" placeholder="${c?.talk ? '••••••••' : ''}"><small>${esc(t(c?.talk ? 'password_kept' : 'talk_password_note'))}</small></label>
    <div class="pair">${field('user', 'camera_user', c?.user, '', 'autocapitalize="none" spellcheck="false"')}
    <label class="f">${esc(t('password'))}<input type="password" name="password" autocomplete="new-password" placeholder="${c?.hasPassword ? '••••••••' : ''}">${c?.hasPassword ? `<small>${esc(t('password_kept'))}</small>` : ''}</label></div>
    <div class="pair"><label class="f">${esc(t('place'))}<select name="placeId"><option value="">${esc(t('no_place'))}</option>${places.map((p) => `<option value="${p.id}" ${p.id === c?.placeId ? 'selected' : ''}>${esc(p.name)}</option>`).join('')}<option value="new">${esc(t('new_place'))}</option></select><small id="placeTime"></small></label>
    <label class="f" id="newPlace">${esc(t('place_name'))}<input type="text" name="newPlace" maxlength="40" autocomplete="off"></label></div>
    ${zoneField(c?.tz)}
    <div class="pair"><label class="f">${esc(t('shape'))}<select name="shape">${['', ...Object.keys(SHAPES)].map((s) => `<option value="${s}" ${s === (c?.shape || '') ? 'selected' : ''}>${esc(s || t('original'))}</option>`).join('')}</select></label>
    <label class="f" id="fit">${esc(t('fit'))}<select name="fit">${['stretch', 'crop', 'whole'].map((f) => `<option value="${f}" ${f === c?.fit ? 'selected' : ''}>${esc(t(f))}</option>`).join('')}</select><small id="fitNote"></small></label></div>
    <div class="err" role="alert"></div><div class="ok" role="status"></div>
    <div class="acts">${c ? `<button type="button" class="btn danger pushed" data-a="remove" data-v="${c.id}">${esc(t('remove'))}</button>` : ''}
    <button type="button" class="btn" data-a="test">${esc(t('test'))}</button><button type="button" class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn pri">${esc(t('save'))}</button></div></form>`);
  placeChosen();
  shapeChosen();
  doorbellTyped();
}
function doorbellTyped() {
  $('#talkPassword').hidden = !$('#camera [name=doorbell]').value.trim();
}
document.addEventListener('input', (e) => {
  if (e.target.name === 'doorbell') doorbellTyped();
});

async function busy(form, button, work) {
  const err = $('.err', form);
  const ok = $('.ok', form);
  err.textContent = '';
  if (ok) ok.textContent = '';
  if (button.getAttribute('aria-busy')) return;
  const buttons = $$('button', form);
  buttons.forEach((b) => (b.disabled = true));
  button.setAttribute('aria-busy', 'true');
  if (ok) ok.textContent = t('connecting');
  try {
    const text = await work(Object.fromEntries(new FormData(form)));
    if (ok) {
      ok.textContent = text || '';
      ok.scrollIntoView({ block: 'nearest' });
    }
  } catch (e) {
    if (ok) ok.textContent = '';
    err.textContent = errorText(e);
    err.scrollIntoView({ block: 'nearest' });
  } finally {
    button.removeAttribute('aria-busy');
    buttons.forEach((b) => (b.disabled = false));
  }
}

function describe(r) {
  const lines = [t('found'), `${t('picture')}: ${streamText(r.main)}`];
  if (r.sub.width) lines.push(`${t('low_address')}: ${streamText(r.sub)}`);
  lines.push(`${t('sound')}: ${t(r.main.audio ? 'yes' : r.main.silent ? 'silent' : 'no')}`);
  return lines.join('\n');
}

/* what buttons do */

const actions = {
  go: (v) => (location.hash = v),
  open: (v) => (location.hash = 'camera/' + v),
  place: (v) => ((place = v), draw()),
  tab: (v) => ((tab = v), draw()),
  cols: (v) => (setPref('cols', +v), draw()),
  phoneCols: () => (setPref('phoneCols', 3 - prefs.phoneCols), draw()),
  quality: (v) => ((quality = v), draw()),
  step: (v) => {
    const i = cameras.indexOf(route().camera);
    location.hash = 'camera/' + cameras[(i + +v + cameras.length) % cameras.length].id;
  },
  sound: (_, b) => {
    sound = !sound;
    $('#big video').muted = !sound;
    b.setAttribute('aria-pressed', sound);
    b.innerHTML = `${sound ? ICONS.sound : ICONS.mute}<span class="txt">${esc(t(sound ? 'sound_on' : 'sound_off'))}</span>`;
  },
  full: () => {
    if (document.fullscreenElement) return document.exitFullscreen();
    const box = $('#big');
    box.classList.remove('rest');
    const video = $('video', box);
    if (box.requestFullscreen) box.requestFullscreen().catch(() => {});
    else video.webkitEnterFullscreen?.(); // iPhone
  },
  day: (v) => {
    const d = new Date(shownDay() + 'T12:00');
    d.setDate(d.getDate() + +v);
    const day = d.toLocaleDateString('sv');
    Object.assign(rec, { day: day >= today() ? '' : day, shown: 60, t: null });
    draw();
  },
  more: () => ((rec.shown += 120), drawEvents(), showTime()),
  all: (v, b) => {
    Object.assign(rec, { all: v === 'true', shown: 60, list: null });
    $$('button', b.parentElement).forEach((x) => x.setAttribute('aria-pressed', x === b));
    return loadClips();
  },
  past: (v) => {
    Object.assign(rec, { camera: v, day: '', t: null, shown: 60 });
    location.hash = 'recordings';
  },
  play: (_, b) => {
    if (rec.drag || !rec.clips) return;
    if (b?.tagName === 'VIDEO' && document.fullscreenElement && woke) return (woke = false);
    const video = $('#big video');
    if (!rec.open) return skip(1);
    if (!video.paused) return video.pause();
    if (video.ended) return follow();
    video.play().catch(() => {});
  },
  skip: (v) => skip(+v),
  save: saveDialog,
  mask: maskDialog,
  maskTool: (v, b) => {
    mask.on = +v;
    $$('button', b.parentElement).forEach((x) => x.setAttribute('aria-pressed', x === b));
  },
  brush: (v, b) => {
    mask.brush = +v;
    $$('button', b.parentElement).forEach((x) => x.setAttribute('aria-pressed', x === b));
  },
  clearMask: () => (mask.cells.fill(0), drawMask()),
  saveMask,
  part: (v, b) => {
    rec.save.part = v;
    $$('button', b.parentElement).forEach((x) => x.setAttribute('aria-pressed', x === b));
    saveTime();
  },
  speed: () => {
    rec.speed = { 1: 4, 4: 16, 16: 1 }[rec.speed];
    showSpeed();
  },
  recSound: (_, b) => {
    sound = !sound;
    $('#big video').muted = !sound;
    b.setAttribute('aria-pressed', sound);
    b.innerHTML = sound ? ICONS.sound : ICONS.mute;
  },
  event: (v) => {
    const e = rec.events.find((x) => `${x.camera}/${x.at}` === v);
    const at = before(e);
    main.scrollTop = 0;
    if (e.camera === rec.camera) return seek(at, true);
    Object.assign(rec, { camera: e.camera, t: at, start: true });
    const day = new Date(at).toLocaleDateString('sv', { timeZone: recCamera().tz }); // its own day, not this page's
    rec.day = day >= today() ? '' : day;
    draw();
  },
  mode: async (v) => {
    const [id, mode] = v.split('/');
    for (const c of cameras.filter((x) => !id || x.id === id)) await saveRecordCamera(c.id, { record: mode !== 'off', always: mode === 'always' });
    clearInterval(meters);
    await drawRecordingSetup();
  },
  keepLess: async (v) => {
    await saveRecordingSetting('days', v);
    closeDialog();
  },
  keepSame: () => (closeDialog(), draw()),
  photo: () => savePicture(route().camera),
  theme: (v) => (setPref('theme', v), draw()),
  hue: (v) => (setPref('hue', +v), draw()),
  clock: (v) => (setPref('clock', v), draw()),
  edit: (v) => editCamera(cameras.find((c) => c.id === v)),
  close: closeDialog,
  endRing,
  answer: async (v) => {
    endRing();
    if (document.fullscreenElement) await document.exitFullscreen();
    if (!$('#dlg').hidden) closeDialog();
    location.hash = 'camera/' + v;
  },
  answerTalk: (v) => {
    startTalk(v); // first, while the browser still counts this as a tap
    return actions.answer(v);
  },
  talk: (v) => (call ? call.mic.stop() : startTalk(v)),
  grip: () => {
    if (!dragged) toast(t('move_hint'));
    dragged = false;
  },
  editPlace: (v) => editPlace(places.find((p) => p.id === v)),
  removePlace: (v) => {
    const p = places.find((x) => x.id === v);
    const alone = users.filter((u) => u.limited && u.places.join() === v).map((u) => u.name).join(', ');
    closeDialog();
    dialog(`<h2 id="dt">${esc(t('remove_title', { name: p.name }))}</h2><p>${esc(t('remove_place_text'))}</p>${alone ? `<p class="over">${esc(t('remove_place_users', { names: alone }))}</p>` : ''}
      <div class="acts"><button class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn danger" data-a="removePlaceNow" data-v="${v}">${esc(t('remove'))}</button></div>`);
  },
  editUser: (v) => editUser(users.find((u) => u.id === v)),
  addKey,
  copyKey: async () => {
    const box = $('#newKey');
    box.select();
    // The first way only works over HTTPS.
    if (navigator.clipboard) await navigator.clipboard.writeText(box.value);
    else document.execCommand('copy');
    toast(t('copied'));
  },
  removeKey: (v) => {
    const k = keys.find((x) => x.id === v);
    dialog(`<h2 id="dt">${esc(t('remove_title', { name: k.name }))}</h2><p>${esc(t('remove_key_text'))}</p>
      <div class="acts"><button class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn danger" data-a="removeKeyNow" data-v="${v}">${esc(t('remove'))}</button></div>`);
  },
  removeKeyNow: async (v) => {
    await api('DELETE', 'keys/' + v);
    closeDialog();
    await loadCameras();
    draw();
  },
  password: editPassword,
  removeUser: (v) => {
    const u = users.find((x) => x.id === v);
    closeDialog();
    dialog(`<h2 id="dt">${esc(t('remove_title', { name: u.name }))}</h2><p>${esc(t('remove_user_text'))}</p>
      <div class="acts"><button class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn danger" data-a="removeUserNow" data-v="${v}">${esc(t('remove'))}</button></div>`);
  },
  removeUserNow: async (v) => {
    await api('DELETE', 'users/' + v);
    closeDialog();
    await loadCameras();
    draw();
  },
  removePlaceNow: async (v) => {
    await api('DELETE', 'places/' + v);
    closeDialog();
    await loadCameras();
    draw();
  },
  test: (_, b) => {
    const form = b.closest('form');
    if (form.reportValidity()) busy(form, b, async (f) => describe(await api('POST', 'test', { ...cameraForm(f), id: form.dataset.id })));
  },
  remove: (v) => {
    const c = cameras.find((x) => x.id === v);
    closeDialog();
    dialog(`<h2 id="dt">${esc(t('remove_title', { name: c.name }))}</h2><p>${esc(t('remove_text'))}</p>
      <div class="acts"><button class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn danger" data-a="removeNow" data-v="${v}">${esc(t('remove'))}</button></div>`);
  },
  removeNow: async (v) => {
    await api('DELETE', 'cameras/' + v);
    closeDialog();
    await loadCameras();
    draw();
  },
  logout: async () => {
    await api('POST', 'logout', {});
    me = null;
    start();
  },
};

function savePicture(c) {
  const v = $('#big video');
  if (!v.videoWidth) return toast(t('no_picture'));
  const canvas = document.createElement('canvas');
  canvas.width = v.videoWidth;
  canvas.height = v.videoHeight;
  const g = canvas.getContext('2d');
  g.drawImage(v, 0, 0);
  const time = clock(c.tz);
  if (prefs.clock !== 'off') {
    const size = Math.round(canvas.height / 27);
    g.font = `500 ${size}px sans-serif`;
    const w = g.measureText(time).width;
    const x = prefs.clock === 'right' ? canvas.width - w - size * 1.5 : size * 0.5;
    g.fillStyle = '#000b';
    g.fillRect(x, size * 0.5, w + size, size * 1.6);
    g.fillStyle = '#fff';
    g.fillText(time, x + size * 0.5, size * 1.65);
  }
  canvas.toBlob((b) => {
    const a = document.createElement('a');
    a.href = URL.createObjectURL(b);
    a.download = `${c.name} ${time.replace(/[/:]/g, '-')}.jpg`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 10_000);
  }, 'image/jpeg', 0.92);
}

document.addEventListener('click', async (e) => {
  if (e.target.id === 'dlg') return;
  const b = e.target.closest('[data-a]');
  if (!b || b.disabled) return;
  const { a, v } = b.dataset;
  try {
    await actions[a](v, b);
  } catch (err) {
    toast(errorText(err));
  }
  if (!b.isConnected && $('#dlg').hidden) {
    $$(`[data-a="${a}"]`).find((x) => x.dataset.v === v)?.focus({ preventScroll: true });
  }
});

document.addEventListener('submit', (e) => {
  e.preventDefault();
  const form = e.target;
  const button = e.submitter || $('.pri', form);
  if (form.id === 'gate') {
    busy(form, button, async (f) => {
      await api('POST', form.dataset.setup === 'true' ? 'setup' : 'login', f);
      await start();
    });
  } else if (form.id === 'saveClip') {
    saveClip(form);
  } else if (form.id === 'camera') {
    const id = form.dataset.id;
    busy(form, button, async (f) => {
      await api(id ? 'PUT' : 'POST', id ? 'cameras/' + id : 'cameras', cameraForm(f));
      await loadCameras();
      closeDialog();
      draw();
    });
  } else if (form.id === 'user') {
    const id = form.dataset.id;
    const own = users.find((u) => u.id === id)?.name === me.name;
    busy(form, button, async (f) => {
      const chosen = new FormData(form).getAll('places');
      await api(id ? 'PUT' : 'POST', id ? 'users/' + id : 'users', {
        name: f.name, password: f.password, lang: f.lang, admin: !!f.admin, limited: !!f.limited, recordings: !!f.recordings, places: f.limited ? chosen : [],
      });
      closeDialog();
      if (own) return start(); // the name, language or rights on this page may have changed
      await loadCameras();
      draw();
    });
  } else if (form.id === 'key') {
    busy(form, button, async (f) => {
      const { key } = await api('POST', 'keys', { name: f.name });
      await loadCameras();
      draw();
      closeDialog();
      showKey(key);
    });
  } else if (form.id === 'password') {
    busy(form, button, async (f) => {
      await api('PUT', 'password', { old: f.old, password: f.password });
      closeDialog();
      toast(t('password_changed'));
    });
  } else if (form.id === 'place') {
    const id = form.dataset.id;
    busy(form, button, async (f) => {
      await api(id ? 'PUT' : 'POST', id ? 'places/' + id : 'places', f);
      await loadCameras();
      closeDialog();
      draw();
    });
  }
});

document.addEventListener('change', async (e) => {
  if (e.target.name === 'placeId') return placeChosen();
  if (e.target.name === 'admin' || e.target.name === 'limited') return accessChosen();
  if (e.target.name === 'shape' || e.target.name === 'fit') return shapeChosen();
  if (e.target.id === 'recCamera' || e.target.id === 'recDay') {
    if (!e.target.value && e.target.id === 'recDay') return;
    if (e.target.id === 'recDay') rec.day = e.target.value >= today() ? '' : e.target.value;
    else Object.assign(rec, { camera: e.target.value, moved: true });
    if (e.target.id === 'recDay') rec.t = null;
    rec.shown = 60;
    return draw();
  }
  const { set, rec: id } = e.target.dataset;
  if (set || id) {
    try {
      if (id) {
        await saveRecordCamera(id, { sensitivity: +e.target.value });
      } else {
        const n = +e.target.value;
        const { settings } = await api('GET', 'recording');
        if (set === 'days' && n < settings.days) {
          dialog(`<h2 id="dt">${esc(t('keep_less_title', { n }))}</h2><p>${esc(t('keep_less_text', { n }))}</p>
            <div class="acts"><button class="btn" data-a="keepSame">${esc(t('cancel'))}</button><button class="btn danger" data-a="keepLess" data-v="${n}">${esc(t('delete_old'))}</button></div>`);
        } else await saveRecordingSetting(set, n);
      }
    } catch (err) {
      toast(errorText(err));
      draw();
    }
    return;
  }
  if (e.target.id !== 'lang') return;
  setPref('lang', e.target.value);
  await setLanguage(prefs.lang);
  draw();
  $('#lang').focus();
});
document.addEventListener('input', (e) => {
  if (e.target.type === 'range') slide(e.target);
});
document.addEventListener('keydown', (e) => {
  if (e.key === ' ' && me && route().view === 'recordings' && $('#play') && $('#dlg').hidden && !e.target.closest('button,input,select,a')) {
    e.preventDefault();
    actions.play();
  }
  if (e.key === 'Escape' && !$('#dlg').hidden) {
    closeDialog();
    if (route().setup) draw(); // the choice that was not confirmed
  }
  if (e.target.matches?.('.grip') && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
    e.preventDefault();
    moveByKey(e.target, e.key === 'ArrowUp');
  }
});
window.addEventListener('hashchange', () => {
  if (!$('#dlg').hidden) closeDialog(); // the back button of a phone
  draw();
  main.scrollTop = 0;
});

setInterval(tick, 1000);
let polls = 0;
setInterval(async () => {
  if (!me || document.hidden) return;
  const known = () => [me?.admin, me?.recordings, ...cameras.map((c) => c.id)].join();
  const before = known();
  try {
    await loadCameras();
  } catch {
    return; // the players show their own state; try again next time
  }
  // Somebody gave or took access, or added or removed a camera.
  if (known() !== before && $('#dlg').hidden) {
    draw();
    return forget();
  }
  count();
  if (route().view === 'recordings' && !route().setup && !rec.day && (!rec.all || ++polls % 6 === 0)) loadClips(); // everything is a long list
  $$('.grid .pic').forEach((box) => {
    $('.tag', box).hidden = !cameras.find((x) => x.id === box.dataset.v)?.moving;
  });
  $$('.pic[data-state]').forEach((box) => {
    const c = box.id === 'big' ? route().camera : cameras.find((x) => x.id === box.dataset.v);
    if (c) showState(box, c);
  });
}, 5000);

async function start() {
  let state;
  try {
    state = await api('GET', 'state');
  } catch {
    main.innerHTML = `<div class="none"><h1>${esc(t('error_offline'))}</h1></div>`;
    return setTimeout(start, 5000);
  }
  clockShift = state.now - Date.now();
  me = state.user || null;
  version = state.version || '';
  if (me?.prefs) prefs = { ...DEFAULTS, ...me.prefs };
  applyPrefs();
  await setLanguage(prefs.lang);
  hear();
  if (!me) return drawGate(state.setup);
  await loadCameras();
  draw();
}

try {
  prefs = { ...DEFAULTS, ...JSON.parse(localStorage.getItem('mirilla')) };
} catch {}
applyPrefs();
await setLanguage(prefs.lang).catch(() => {});
start();
