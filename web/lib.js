// LANShare browser logic. Pure and injectable so it can be tested with node.

import { firstSPS, spsSize, initSegment, mediaSegment, TIMESCALE } from './mp4.js';

export const FRAME = Object.freeze({ CONFIG: 1, KEY: 2, DELTA: 3, JPEG: 4 });
export const HEADER_SIZE = 9;
export const SESSION_ENDED = 4001;

// Parses one binary frame: byte0 type, bytes1-8 uint64 big-endian timestamp (µs), rest payload.
export function parseFrame(buffer) {
  if (!(buffer instanceof ArrayBuffer) && !ArrayBuffer.isView(buffer)) return null;
  const bytes = ArrayBuffer.isView(buffer)
    ? new Uint8Array(buffer.buffer, buffer.byteOffset, buffer.byteLength)
    : new Uint8Array(buffer);
  if (bytes.byteLength < HEADER_SIZE) return null;
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const type = view.getUint8(0);
  if (type < FRAME.CONFIG || type > FRAME.JPEG) return null;
  const hi = view.getUint32(1, false);
  const lo = view.getUint32(5, false);
  const timestamp = hi * 4294967296 + lo; // exact up to 2^53 µs (~285 years)
  const payload = bytes.subarray(HEADER_SIZE);
  return { type, timestamp, payload };
}

export const DEFAULT_CODEC = 'avc1.640028';
export const mimeType = (codec) => `video/mp4; codecs="${codec}"`;

// MediaSource, or Safari's ManagedMediaSource (the only one on iPhone).
export function mediaSourceClass(globalObj) {
  return (globalObj && (globalObj.MediaSource || globalObj.ManagedMediaSource)) || null;
}

// 'h264' = WebCodecs (secure pages only), 'mse' = H.264 in a <video> (works on plain HTTP), 'jpeg'.
// The server only knows 'h264' and 'jpeg'; see serverMode.
export function chooseMode(globalObj, codec = DEFAULT_CODEC) {
  if (!globalObj) return 'jpeg';
  if (typeof globalObj.VideoDecoder === 'function' && typeof globalObj.EncodedVideoChunk === 'function') return 'h264';
  const MS = mediaSourceClass(globalObj);
  return MS && typeof MS.isTypeSupported === 'function' && MS.isTypeSupported(mimeType(codec)) ? 'mse' : 'jpeg';
}

export const serverMode = (mode) => (mode === 'jpeg' ? 'jpeg' : 'h264');

export function loginMessage(status, body) {
  if (status === 204 || status === 200) return null;
  if (status === 401) return 'Wrong password';
  if (status === 429) {
    const n = Math.max(1, Math.ceil(Number(body && body.retryAfter) || 0));
    return body && body.retryAfter != null ? `Too many tries, wait ${n} s` : 'Too many tries, wait a moment';
  }
  return 'Could not log in (error ' + status + ')';
}

export function wsURL(location) {
  const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${scheme}//${location.host}/ws`;
}

export function backoffDelay(attempt) {
  return Math.min(10000, 500 * 2 ** Math.max(0, attempt));
}

async function readJSON(res) {
  try { return await res.json(); } catch { return null; }
}

// Controller for login, session and socket lifecycle.
// deps: fetch, WebSocket, location, onState(state), onHello(msg), onFrame(frame),
//       mode() -> 'h264'|'jpeg', setTimeout, clearTimeout
export function createClient(deps) {
  const {
    fetch, WebSocket, location,
    onState = () => {}, onHello = () => {}, onFrame = () => {},
    mode = () => 'jpeg',
    setTimeout: setT = globalThis.setTimeout,
    clearTimeout: clearT = globalThis.clearTimeout,
  } = deps;

  let state = { view: 'loading', message: null, conn: 'idle', busy: false };
  let ws = null;
  let attempt = 0;
  let timer = null;
  let wanted = false;

  function set(patch) {
    state = { ...state, ...patch };
    onState(state);
  }

  function toLogin(message = null) {
    stop();
    set({ view: 'login', message, conn: 'idle', busy: false });
  }

  function stop() {
    wanted = false;
    if (timer) { clearT(timer); timer = null; }
    if (ws) {
      const s = ws; ws = null;
      s.onopen = s.onmessage = s.onclose = s.onerror = null;
      try { s.close(1000); } catch { /* already closed */ }
    }
  }

  function send(obj) {
    if (ws && ws.readyState === 1) ws.send(JSON.stringify(obj));
  }

  function connect() {
    wanted = true;
    timer = null;
    set({ view: 'viewer', conn: attempt === 0 ? 'connecting' : 'reconnecting', message: null });
    let s;
    try { s = new WebSocket(wsURL(location)); } catch { return scheduleReconnect(); }
    ws = s;
    s.binaryType = 'arraybuffer';
    s.onopen = () => {
      attempt = 0;
      send({ type: 'mode', mode: mode() });
    };
    s.onmessage = (ev) => {
      if (typeof ev.data === 'string') {
        let msg; try { msg = JSON.parse(ev.data); } catch { return; }
        if (msg && msg.type === 'hello') { set({ conn: 'live' }); onHello(msg); }
        return;
      }
      const frame = parseFrame(ev.data);
      if (frame) {
        if (state.conn !== 'live') set({ conn: 'live' });
        onFrame(frame);
      }
    };
    s.onerror = () => {};
    s.onclose = (ev) => {
      if (ws !== s) return;
      ws = null;
      if (ev && ev.code === SESSION_ENDED) { toLogin('Password changed, log in again'); return; }
      if (wanted) checkThenReconnect();
    };
  }

  async function checkThenReconnect() {
    // An upgrade rejected with 401 looks like a plain close; ask the server whether we are still logged in.
    try {
      const res = await fetch('/api/status', { credentials: 'same-origin', cache: 'no-store' });
      const body = await readJSON(res);
      if (!wanted) return;
      if (res.ok && body && body.authenticated === false) { toLogin('Session ended, log in again'); return; }
    } catch { /* network down: keep retrying */ }
    if (wanted) scheduleReconnect();
  }

  function scheduleReconnect() {
    const delay = backoffDelay(attempt++);
    set({ conn: 'reconnecting' });
    timer = setT(connect, delay);
  }

  return {
    get state() { return state; },

    async start() {
      set({ view: 'loading' });
      try {
        const res = await fetch('/api/status', { credentials: 'same-origin', cache: 'no-store' });
        const body = await readJSON(res);
        if (res.ok && body && body.authenticated) { attempt = 0; connect(); }
        else toLogin();
      } catch {
        toLogin('Cannot reach the Mac. Check the address and Wi-Fi.');
      }
    },

    async login(password) {
      if (state.busy) return;
      set({ busy: true, message: null });
      let res, body;
      try {
        res = await fetch('/api/login', {
          method: 'POST',
          credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ password: String(password || '') }),
        });
        body = await readJSON(res);
      } catch {
        set({ busy: false, message: 'Cannot reach the Mac' });
        return;
      }
      if (res.status === 204 || res.ok) {
        set({ busy: false });
        attempt = 0;
        connect();
        return;
      }
      if (res.status === 429 && (!body || body.retryAfter == null)) {
        const h = res.headers && res.headers.get && res.headers.get('Retry-After');
        if (h != null) body = { ...(body || {}), retryAfter: Number(h) };
      }
      set({ busy: false, view: 'login', message: loginMessage(res.status, body) });
    },

    async logout() {
      stop();
      try { await fetch('/api/logout', { method: 'POST', credentials: 'same-origin' }); } catch { /* ignore */ }
      toLogin();
    },

    sendMode(m) { send({ type: 'mode', mode: m }); },
    stop,
  };
}

// H.264 player over WebCodecs. deps: VideoDecoder, EncodedVideoChunk, draw(frame), onError(err)
export function createH264Player({ VideoDecoder, EncodedVideoChunk, draw, onError }) {
  let decoder = null;
  let codec = null;
  let configured = false;
  let waitingKey = true;
  let failed = false;

  function fail(err) {
    if (failed) return;
    failed = true;
    try { decoder && decoder.state !== 'closed' && decoder.close(); } catch { /* ignore */ }
    decoder = null;
    onError(err);
  }

  function ensure() {
    if (decoder) return decoder;
    decoder = new VideoDecoder({
      output: (frame) => { try { draw(frame); } finally { frame.close(); } },
      error: (e) => fail(e),
    });
    return decoder;
  }

  return {
    hello(msg) { codec = msg.codec || 'avc1.640028'; },
    get failed() { return failed; },
    handle(frame) {
      if (failed) return;
      try {
        if (frame.type === FRAME.CONFIG) {
          const d = ensure();
          d.configure({ codec: codec || 'avc1.640028', description: frame.payload.slice(), optimizeForLatency: true });
          configured = true;
          waitingKey = true;
        } else if (frame.type === FRAME.KEY || frame.type === FRAME.DELTA) {
          if (!configured) return;
          const key = frame.type === FRAME.KEY;
          if (waitingKey && !key) return;
          waitingKey = false;
          if (decoder.decodeQueueSize > 30 && !key) return; // falling behind: drop deltas
          decoder.decode(new EncodedVideoChunk({ type: key ? 'key' : 'delta', timestamp: frame.timestamp, data: frame.payload }));
        }
      } catch (e) { fail(e); }
    },
    reset() {
      try { decoder && decoder.state !== 'closed' && decoder.close(); } catch { /* ignore */ }
      decoder = null; configured = false; waitingKey = true;
    },
  };
}

const MAX_LAG = 0.5; // seconds behind the buffered end before jumping forward
const KEEP = 10; // seconds of played video kept in the SourceBuffer
const MAX_PENDING = 600; // appends waiting; more means the SourceBuffer is stuck

// H.264 player over Media Source Extensions: each frame becomes one fMP4 fragment.
// deps: MediaSource (or ManagedMediaSource), URL, video, onError(err), setTimeout, clearTimeout
export function createMSEPlayer({
  MediaSource, URL, video, onError,
  setTimeout: setT = globalThis.setTimeout, clearTimeout: clearT = globalThis.clearTimeout,
}) {
  let codec = DEFAULT_CODEC;
  let size = { width: 0, height: 0 };
  let source = null;
  let buffer = null;
  let url = null;
  let openTimer = null;
  let pending = [];
  let failed = false;
  let configured = false;
  let waitingKey = true;
  let sequence = 0;
  let decodeTime = null;
  let lastTimestamp = null;

  const onVideoError = () => fail(new Error((video.error && video.error.message) || 'video element error'));
  const onBufferError = () => fail(new Error('SourceBuffer error'));
  const play = () => {
    const p = video.play();
    if (p && p.catch) p.catch(() => {}); // autoplay refused: a tap on the picture retries
  };

  function teardown() {
    if (openTimer !== null) { clearT(openTimer); openTimer = null; }
    pending = [];
    configured = false; waitingKey = true; decodeTime = null; lastTimestamp = null;
    if (!source) return;
    source.removeEventListener('sourceopen', onOpen);
    if (buffer) {
      buffer.removeEventListener('updateend', onUpdateEnd);
      buffer.removeEventListener('error', onBufferError);
    }
    video.removeEventListener('error', onVideoError);
    source = null; buffer = null;
    URL.revokeObjectURL(url);
    video.removeAttribute('src');
    video.load();
  }

  function fail(err) {
    if (failed) return;
    failed = true;
    teardown();
    onError(err);
  }

  function open() {
    source = new MediaSource();
    source.addEventListener('sourceopen', onOpen);
    video.addEventListener('error', onVideoError);
    video.muted = true;
    video.disableRemotePlayback = true; // ManagedMediaSource does not open without this
    url = URL.createObjectURL(source);
    video.src = url;
    openTimer = setT(() => { openTimer = null; fail(new Error('MediaSource did not open')); }, 5000);
  }

  function onOpen() {
    if (failed || !source || buffer) return;
    clearT(openTimer); openTimer = null;
    try {
      buffer = source.addSourceBuffer(mimeType(codec));
      buffer.addEventListener('updateend', onUpdateEnd);
      buffer.addEventListener('error', onBufferError);
    } catch (e) { fail(e); return; }
    try { source.duration = Infinity; } catch { /* only a low latency hint */ }
    pump();
  }

  // Keeps playback close to the newest frame.
  function followLive() {
    const ranges = buffer.buffered;
    if (!ranges.length) return;
    const start = ranges.start(ranges.length - 1);
    const end = ranges.end(ranges.length - 1);
    if (video.currentTime < start || end - video.currentTime > MAX_LAG) video.currentTime = Math.max(start, end - 0.1);
    if (video.paused) play();
  }

  function onUpdateEnd() {
    if (failed) return;
    try { followLive(); } catch (e) { fail(e); return; }
    pump();
  }

  // Removes played video older than `keep` seconds. Returns true if a removal started.
  function trim(keep, slack) {
    const ranges = buffer.buffered;
    if (!ranges.length) return false;
    const start = ranges.start(0);
    const cut = Math.min(video.currentTime, ranges.end(ranges.length - 1)) - keep;
    if (cut - start <= slack) return false;
    buffer.remove(start, cut);
    return true;
  }

  function pump() {
    if (failed || !buffer || buffer.updating || source.readyState !== 'open' || !pending.length) return;
    try {
      if (trim(KEEP, 1)) return; // continues on updateend
      try {
        buffer.appendBuffer(pending[0]);
        pending.shift();
      } catch (e) {
        if (e.name !== 'QuotaExceededError' || !trim(1, 0)) throw e;
      }
    } catch (e) { fail(e); }
  }

  function append(segment) {
    pending.push(segment);
    if (pending.length > MAX_PENDING) fail(new Error('SourceBuffer stopped taking data'));
    else pump();
  }

  return {
    hello(msg) {
      codec = msg.codec || DEFAULT_CODEC;
      size = { width: msg.width || 0, height: msg.height || 0 };
    },
    get failed() { return failed; },
    handle(frame) {
      if (failed) return;
      try {
        if (frame.type === FRAME.CONFIG) {
          const avcC = frame.payload.slice();
          let picture = size;
          // The SPS is right even after a resolution change; hello is only sent once.
          try { picture = spsSize(firstSPS(avcC)); } catch (e) { if (!size.width) throw e; }
          if (!source) open();
          configured = true;
          waitingKey = true;
          append(initSegment({ avcC, ...picture }));
        } else if (frame.type === FRAME.KEY || frame.type === FRAME.DELTA) {
          const key = frame.type === FRAME.KEY;
          if (!configured || (waitingKey && !key)) return;
          waitingKey = false;
          // The timeline starts at the first frame's timestamp and has no holes: an unchanged screen
          // sends about 1 frame/s, and MSE would stall on (or drop deltas after) a gap that long.
          const duration = lastTimestamp === null ? Math.round(TIMESCALE / 30)
            : Math.min(TIMESCALE / 10, Math.max(TIMESCALE / 1000, frame.timestamp - lastTimestamp));
          if (decodeTime === null) decodeTime = frame.timestamp;
          lastTimestamp = frame.timestamp;
          const segment = mediaSegment({ sequence: ++sequence, decodeTime, duration, key, data: frame.payload });
          decodeTime += duration;
          append(segment);
        }
      } catch (e) { fail(e); }
    },
    reset: teardown,
  };
}
