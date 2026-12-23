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
  full: icon('<path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5"/>'),
  photo: icon('<path d="M4 8h3l2-3h6l2 3h3v11H4z"/><circle cx="12" cy="13" r="3.500"/>'),
  grip: icon('<path d="M5 9.500h14M5 14.500h14"/>'),
  plus: icon('<path d="M12 5v14M5 12h14"/>'),
};

const DEFAULTS = { theme: 'system', hue: 265, lang: 'auto', clock: 'left', cols: 3, phoneCols: 1 };
const SHAPES = { '16:9': 16 / 9, '4:3': 4 / 3 };
let me = null;
let prefs = { ...DEFAULTS };
let cameras = [];
let places = [];
let users = []; // only for people who can change settings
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
  if (res.ok) return data;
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
  if (me) me.admin = d.admin;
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
  $('#dlg').hidden = true;
  $('#dlg').innerHTML = '';
  $('#shell').inert = false;
  if (focusAfter?.isConnected) focusAfter.focus();
}

const formats = {};
function clock(tz) {
  formats[tz] ??= new Intl.DateTimeFormat('en-GB', {
    timeZone: tz, year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
  });
  return formats[tz].format(Date.now() + clockShift).replace(',', '');
}
const tick = () => $$('.ck').forEach((e) => (e.textContent = clock(e.dataset.tz)));

/* live pictures */

// Width divided by height: as the camera sends it, and as it should be shown.
const ownShape = (c) => c?.info.width / c?.info.height || SHAPES['16:9'];
const shapeOf = (c) => SHAPES[c.shape] || ownShape(c);
const alike = (a, b) => Math.abs(a / b - 1) < 0.03;
const frame = (box, c, shape = shapeOf(c)) => box.style.setProperty('--shape', shape);

const picture = (c, name) => `
  <video ${alike(ownShape(c), shapeOf(c)) ? 'class="near"' : ''} muted playsinline></video>
  <span class="wait"></span><span class="msg" hidden></span>
  <span class="ck" data-tz="${esc(c.tz)}"></span>
  ${name ? `<span class="nm"><span>${esc(c.name)}</span></span>` : ''}`;

function showState(box, c) {
  const state = box.dataset.state;
  const msg = $('.msg', box);
  const text = !c.online && state !== 'playing' ? ['offline_title', 'offline_text'] : state === 'unsupported' ? ['unsupported_title', 'unsupported_text'] : null;
  msg.hidden = !text;
  if (text) msg.innerHTML = `${esc(t(text[0]))}<small>${esc(t(text[1]))}</small>`;
  $('.wait', box).hidden = state === 'playing';
}

function play(box, c, q) {
  const p = new Player($('video', box), `/api/live/${c.id}/${q}`, (s) => {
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
  });
  players.push(p);
  return p;
}

let watcher;
function stopPlayers() {
  watcher?.disconnect();
  players.forEach((p) => p.stop());
  players = [];
}

// In the grid only the pictures on screen are played.
function playGrid() {
  const running = new Map();
  watcher = new IntersectionObserver((entries) => {
    for (const e of entries) {
      const c = cameras.find((x) => x.id === e.target.dataset.v);
      if (!c) continue;
      if (e.isIntersecting && !running.has(e.target)) running.set(e.target, play(e.target, c, 'sub'));
      else if (!e.isIntersecting && running.has(e.target)) {
        const p = running.get(e.target);
        p.stop();
        players = players.filter((x) => x !== p);
        running.delete(e.target);
      }
    }
  }, { root: main, rootMargin: '150px' });
  $$('.grid .pic').forEach((e) => watcher.observe(e));
}

/* screens */

function route() {
  const [view, id] = location.hash.slice(1).split('/');
  if (view === 'settings') return { view, camera: null };
  return { view: 'live', camera: cameras.find((c) => view === 'camera' && c.id === id) || null };
}

function draw() {
  stopPlayers();
  if (!me) return;
  const { view, camera } = route();
  $('#nav').hidden = false;
  $('#nav').setAttribute('aria-label', t('menu'));
  $('#nav').innerHTML = ['live', 'settings']
    .map((v) => `<button data-a="go" data-v="${v}" ${v === view ? 'aria-current="page"' : ''}><span class="pill">${ICONS[v]}</span>${esc(t(v))}</button>`)
    .join('');
  if (view === 'settings') drawSettings();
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
    ${c.hasSub ? `<div class="end">${segment('quality', q, [['main', t('full_quality')], ['sub', t('data_saver')]], t('quality'))}</div>` : ''}</div>
    <div class="pic big fit-${c.fit}" id="big">${picture(c)}</div>
    <div class="tool">
      <button class="btn" data-a="sound" ${i.audio ? '' : 'disabled'} aria-pressed="${sound}" aria-label="${esc(t('sound'))}">${sound && i.audio ? ICONS.sound : ICONS.mute}<span class="txt">${esc(t(!i.audio ? 'no_sound' : sound ? 'sound_on' : 'sound_off'))}</span></button>
      <button class="btn" data-a="photo" aria-label="${esc(t('save_picture'))}">${ICONS.photo}<span class="txt">${esc(t('save_picture'))}</span></button>
      <button class="btn" data-a="full" aria-label="${esc(t('full_screen'))}">${ICONS.full}<span class="txt">${esc(t('full_screen'))}</span></button>
      <span class="row push"><button class="btn ic" data-a="step" data-v="-1" aria-label="${esc(t('previous'))}">${ICONS.back}</button><button class="btn ic" data-a="step" data-v="1" aria-label="${esc(t('next'))}">${ICONS.next}</button></span>
    </div><p class="soft sm" id="note">${esc(q === 'main' ? streamText(i) : t('low_note'))}</p>`;
  // Shown whole, a single camera needs no bars: there is nothing to line up with.
  frame($('#big'), c, c.fit === 'whole' ? ownShape(c) : shapeOf(c));
  play($('#big'), c, q);
  $('#big video').muted = !(sound && i.audio);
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
        .join('')}</div></section></div>`}
    <section class="t-gen">
      <div class="card"><h2>${esc(t('clock'))}</h2>${segment('clock', prefs.clock, [['left', t('left')], ['right', t('right')], ['off', t('off')]], t('clock'))}<p class="soft sm under">${esc(t('clock_note'))}</p></div>
      <div class="card"><h2>${esc(t('appearance'))}</h2><p class="lb">${esc(t('theme'))}</p>${segment('theme', prefs.theme, [['system', t('automatic')], ['light', t('light')], ['dark', t('dark')]], t('theme'))}
        <p class="lb over">${esc(t('colour'))}</p><div class="hue" role="group" aria-label="${esc(t('colour'))}">${HUES.map(([h, n]) => `<button data-a="hue" data-v="${h}" aria-label="${esc(t(n))}" aria-pressed="${prefs.hue === h}"></button>`).join('')}</div></div>
      <div class="card"><h2>${esc(t('language'))}</h2><select id="lang" aria-label="${esc(t('language'))}">${languageOptions(prefs.lang)}</select><p class="soft sm under">${esc(t('personal_note'))}</p></div>
      <div class="card"><h2>${esc(me.name)}</h2><div class="row"><button class="btn" data-a="password">${esc(t('change_password'))}</button><button class="btn" data-a="logout">${esc(t('log_out'))}</button></div></div>
    </section></div>`;
  $('#lang').value = prefs.lang;
  $$('.hue button').forEach((b) => b.style.setProperty('--c', b.dataset.v));
}

/* first start and login */

function drawGate(setup) {
  stopPlayers();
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
  if (!u.limited) return t('all_cameras');
  return places.filter((p) => u.places.includes(p.id)).map((p) => p.name).join(', ') || t('nothing_visible');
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
    <div id="userPlaces" role="group" aria-label="${esc(t('places'))}">${places.map((p) => `<label class="sw"><span>${esc(p.name)}</span><input type="checkbox" name="places" value="${p.id}" ${u?.places.includes(p.id) ? 'checked' : ''}></label>`).join('')}<p class="soft sm">${esc(t('some_places_note'))}</p></div></div>
    <div class="err" role="alert"></div>
    <div class="acts">${u && !own ? `<button type="button" class="btn danger pushed" data-a="removeUser" data-v="${u.id}">${esc(t('remove'))}</button>` : ''}
    <button type="button" class="btn" data-a="close">${esc(t('cancel'))}</button><button class="btn pri">${esc(t('save'))}</button></div></form>`);
  accessChosen();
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
}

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
    const box = $('#big');
    const video = $('video', box);
    if (box.requestFullscreen) box.requestFullscreen().catch(() => {});
    else video.webkitEnterFullscreen?.(); // iPhone
  },
  photo: () => savePicture(route().camera),
  theme: (v) => (setPref('theme', v), draw()),
  hue: (v) => (setPref('hue', +v), draw()),
  clock: (v) => (setPref('clock', v), draw()),
  edit: (v) => editCamera(cameras.find((c) => c.id === v)),
  close: closeDialog,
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
        name: f.name, password: f.password, lang: f.lang, admin: !!f.admin, limited: !!f.limited, places: f.limited ? chosen : [],
      });
      closeDialog();
      if (own) return start(); // the name, language or rights on this page may have changed
      await loadCameras();
      draw();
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
  if (e.target.id !== 'lang') return;
  setPref('lang', e.target.value);
  await setLanguage(prefs.lang);
  draw();
  $('#lang').focus();
});
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && !$('#dlg').hidden) closeDialog();
  if (e.target.matches?.('.grip') && (e.key === 'ArrowUp' || e.key === 'ArrowDown')) {
    e.preventDefault();
    moveByKey(e.target, e.key === 'ArrowUp');
  }
});
window.addEventListener('hashchange', () => {
  draw();
  main.scrollTop = 0;
});

setInterval(tick, 1000);
setInterval(async () => {
  if (!me || document.hidden) return;
  const known = () => [me?.admin, ...cameras.map((c) => c.id)].join();
  const before = known();
  try {
    await loadCameras();
  } catch {
    return; // the players show their own state; try again next time
  }
  // Somebody gave or took access, or added or removed a camera.
  if (known() !== before && $('#dlg').hidden) return draw();
  count();
  $$('.pic[data-state]').forEach((box) => {
    const c = box.id === 'big' ? route().camera : cameras.find((x) => x.id === box.dataset.v);
    if (c) showState(box, c);
  });
}, 15_000);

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
  if (me?.prefs) prefs = { ...DEFAULTS, ...me.prefs };
  applyPrefs();
  await setLanguage(prefs.lang);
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
