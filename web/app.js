import { createClient, createH264Player, createMSEPlayer, chooseMode, serverMode, mediaSourceClass, FRAME } from './lib.js';

const $ = (id) => document.getElementById(id);
const views = { loading: $('loading'), login: $('login'), viewer: $('viewer') };
const canvas = $('screen');
const video = $('video');
const ctx = canvas.getContext('2d');
const connLabels = { idle: '', connecting: 'Connecting', reconnecting: 'Reconnecting…', live: 'Live' };

let mode = chooseMode(window);
let player = null;
let jpegBusy = false;

function size(w, h) {
  if (canvas.width !== w || canvas.height !== h) { canvas.width = w; canvas.height = h; }
}

function draw(img, w, h) {
  size(w, h);
  ctx.drawImage(img, 0, 0, w, h);
}

// The <video> shows the MSE stream, the canvas everything else.
function showMode() {
  video.hidden = mode !== 'mse';
  canvas.hidden = mode === 'mse';
  updateFullscreenButton();
}

function fallBackToJPEG(err) {
  console.warn('H.264 playback failed, switching to JPEG', err);
  mode = 'jpeg';
  player = null;
  showMode();
  client.sendMode('jpeg');
}

function newPlayer() {
  if (mode === 'mse') {
    return createMSEPlayer({ MediaSource: mediaSourceClass(window), URL: window.URL, video, onError: fallBackToJPEG });
  }
  if (mode !== 'h264') return null;
  return createH264Player({
    VideoDecoder: window.VideoDecoder,
    EncodedVideoChunk: window.EncodedVideoChunk,
    draw: (frame) => draw(frame, frame.displayWidth, frame.displayHeight),
    onError: fallBackToJPEG,
  });
}

async function drawJPEG(payload) {
  if (jpegBusy) return; // drop frames while the previous one is still decoding
  jpegBusy = true;
  try {
    const bmp = await createImageBitmap(new Blob([payload], { type: 'image/jpeg' }));
    draw(bmp, bmp.width, bmp.height);
    bmp.close && bmp.close();
  } catch (e) {
    console.warn('JPEG frame failed', e);
  } finally {
    jpegBusy = false;
  }
}

const client = createClient({
  fetch: window.fetch.bind(window),
  WebSocket: window.WebSocket,
  location: window.location,
  mode: () => serverMode(mode),
  onState: render,
  onHello: (msg) => {
    if (msg.width && msg.height) size(msg.width, msg.height);
    if (player) player.reset();
    if (mode === 'mse' && chooseMode(window, msg.codec) === 'jpeg') { fallBackToJPEG(new Error('codec ' + msg.codec)); return; }
    player = newPlayer();
    if (player) player.hello(msg);
  },
  onFrame: (frame) => {
    if (frame.type === FRAME.JPEG) drawJPEG(frame.payload);
    else if (player) player.handle(frame);
  },
});

function render(s) {
  for (const [name, el] of Object.entries(views)) el.hidden = name !== s.view;
  if (s.view === 'login') {
    $('login-msg').textContent = s.message || '';
    $('login-btn').disabled = !!s.busy;
    if (!s.busy) { const p = $('password'); p.focus(); if (s.message) p.select(); }
  }
  if (s.view !== 'viewer' && player) { player.reset(); player = null; }
  const c = $('conn');
  c.textContent = connLabels[s.conn] || '';
  c.className = 'pill ' + s.conn;
}

$('login-form').addEventListener('submit', (e) => {
  e.preventDefault();
  client.login($('password').value.trim());
});

$('logout-btn').addEventListener('click', () => client.logout());

const fsBtn = $('fs-btn');
const fsTarget = views.viewer;
const canFullscreenViewer = !!(fsTarget.requestFullscreen || fsTarget.webkitRequestFullscreen);

// iPhone Safari has no element fullscreen, only the native one of a <video>.
function updateFullscreenButton() {
  fsBtn.hidden = !canFullscreenViewer && !(mode === 'mse' && video.webkitEnterFullscreen);
}

fsBtn.addEventListener('click', () => {
  const doc = document;
  if (doc.fullscreenElement || doc.webkitFullscreenElement) {
    (doc.exitFullscreen || doc.webkitExitFullscreen).call(doc);
    return;
  }
  if (!canFullscreenViewer) {
    try { video.webkitEnterFullscreen(); } catch (e) { console.warn('Fullscreen refused', e); }
    return;
  }
  const req = fsTarget.requestFullscreen || fsTarget.webkitRequestFullscreen;
  const p = req.call(fsTarget);
  if (p && p.catch) p.catch((e) => console.warn('Fullscreen refused', e));
});

function onFullscreenChange() {
  const on = document.fullscreenElement || document.webkitFullscreenElement;
  fsBtn.textContent = on ? 'Exit fullscreen' : 'Fullscreen';
}
document.addEventListener('fullscreenchange', onFullscreenChange);
document.addEventListener('webkitfullscreenchange', onFullscreenChange);

// Tap the picture to show the toolbar for a few seconds on touch screens.
let barTimer = null;
function showBar() {
  views.viewer.classList.add('show-bar');
  clearTimeout(barTimer);
  barTimer = setTimeout(() => views.viewer.classList.remove('show-bar'), 3000);
}
canvas.addEventListener('click', showBar);
video.addEventListener('click', () => {
  showBar();
  if (video.paused) video.play().catch(() => {}); // autoplay was refused (e.g. low power mode)
});

showMode();
client.start();
