import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createClient, FRAME } from '../lib.js';

function res(status, body, headers = {}) {
  return {
    status, ok: status >= 200 && status < 300,
    headers: { get: (k) => headers[k] ?? null },
    json: async () => { if (body === undefined) throw new Error('no body'); return body; },
  };
}

function harness(routes) {
  const calls = [];
  const sockets = [];
  const timers = [];
  const states = [];
  const frames = [];
  const hellos = [];
  class FakeWS {
    constructor(url) { this.url = url; this.sent = []; this.readyState = 0; sockets.push(this); }
    send(d) { this.sent.push(JSON.parse(d)); }
    close() { this.readyState = 3; this.closedByClient = true; }
    open() { this.readyState = 1; this.onopen && this.onopen({}); }
    msg(data) { this.onmessage && this.onmessage({ data }); }
    serverClose(code, reason = '') { this.readyState = 3; this.onclose && this.onclose({ code, reason }); }
  }
  const fetch = async (url, opts = {}) => {
    calls.push({ url, opts });
    const r = routes[`${opts.method || 'GET'} ${url}`];
    if (!r) throw new Error('unexpected ' + url);
    return typeof r === 'function' ? r(opts) : r;
  };
  const client = createClient({
    fetch, WebSocket: FakeWS,
    location: { protocol: 'http:', host: '10.0.0.2:8080' },
    mode: () => 'h264',
    onState: (s) => states.push(s),
    onHello: (m) => hellos.push(m),
    onFrame: (f) => frames.push(f),
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimeout: () => {},
  });
  return { client, calls, sockets, timers, states, frames, hellos };
}

const flush = () => new Promise((r) => setImmediate(r));

test('unauthenticated start shows login', async () => {
  const h = harness({ 'GET /api/status': res(200, { authenticated: false, expiresAt: null }) });
  await h.client.start();
  assert.equal(h.client.state.view, 'login');
  assert.equal(h.client.state.message, null);
  assert.equal(h.sockets.length, 0);
});

test('authenticated start goes straight to viewer', async () => {
  const h = harness({ 'GET /api/status': res(200, { authenticated: true, expiresAt: 1 }) });
  await h.client.start();
  assert.equal(h.client.state.view, 'viewer');
  assert.equal(h.sockets[0].url, 'ws://10.0.0.2:8080/ws');
});

test('status fetch failure shows login with message', async () => {
  const h = harness({ 'GET /api/status': () => { throw new TypeError('network'); } });
  await h.client.start();
  assert.equal(h.client.state.view, 'login');
  assert.match(h.client.state.message, /Cannot reach/);
});

test('successful login -> viewer, sends mode, gets hello and frames', async () => {
  const h = harness({
    'GET /api/status': res(200, { authenticated: false, expiresAt: null }),
    'POST /api/login': res(204, undefined),
  });
  await h.client.start();
  await h.client.login('maple-river-42');
  const call = h.calls.find((c) => c.url === '/api/login');
  assert.equal(call.opts.method, 'POST');
  assert.equal(call.opts.headers['Content-Type'], 'application/json');
  assert.deepEqual(JSON.parse(call.opts.body), { password: 'maple-river-42' });
  assert.equal(h.client.state.view, 'viewer');
  assert.equal(h.client.state.conn, 'connecting');
  const ws = h.sockets[0];
  assert.equal(ws.binaryType, 'arraybuffer');
  ws.open();
  assert.deepEqual(ws.sent, [{ type: 'mode', mode: 'h264' }]);
  ws.msg(JSON.stringify({ type: 'hello', width: 1920, height: 1080, codec: 'avc1.640028' }));
  assert.equal(h.client.state.conn, 'live');
  assert.equal(h.hellos[0].width, 1920);
  const buf = new Uint8Array([FRAME.CONFIG, 0, 0, 0, 0, 0, 0, 0, 7, 1, 2]).buffer;
  ws.msg(buf);
  assert.equal(h.frames.length, 1);
  assert.equal(h.frames[0].type, FRAME.CONFIG);
  assert.equal(h.frames[0].timestamp, 7);
  h.client.sendMode('jpeg');
  assert.deepEqual(ws.sent[1], { type: 'mode', mode: 'jpeg' });
});

test('401 login shows Wrong password and stays on login', async () => {
  const h = harness({ 'POST /api/login': res(401, { error: 'wrong_password' }) });
  await h.client.login('nope');
  assert.equal(h.client.state.view, 'login');
  assert.equal(h.client.state.message, 'Wrong password');
  assert.equal(h.client.state.busy, false);
  assert.equal(h.sockets.length, 0);
});

test('429 login shows wait message (body or Retry-After header)', async () => {
  const h = harness({ 'POST /api/login': res(429, { error: 'rate_limited', retryAfter: 120 }, { 'Retry-After': '120' }) });
  await h.client.login('x');
  assert.equal(h.client.state.message, 'Too many tries, wait 120 s');
  assert.equal(h.sockets.length, 0);
  const h2 = harness({ 'POST /api/login': res(429, undefined, { 'Retry-After': '30' }) });
  await h2.client.login('x');
  assert.equal(h2.client.state.message, 'Too many tries, wait 30 s');
});

test('close 4001 returns to login with password changed message, no reconnect', async () => {
  const h = harness({ 'GET /api/status': res(200, { authenticated: true, expiresAt: 1 }) });
  await h.client.start();
  const ws = h.sockets[0];
  ws.open();
  ws.serverClose(4001, 'session_ended');
  assert.equal(h.client.state.view, 'login');
  assert.equal(h.client.state.message, 'Password changed, log in again');
  await flush();
  assert.equal(h.timers.length, 0);
  assert.equal(h.sockets.length, 1);
});

test('unexpected close reconnects with growing backoff', async () => {
  const h = harness({ 'GET /api/status': res(200, { authenticated: true, expiresAt: 1 }) });
  await h.client.start();
  h.sockets[0].serverClose(1006);
  await flush();
  assert.equal(h.client.state.conn, 'reconnecting');
  assert.equal(h.timers.length, 1);
  assert.equal(h.timers[0].ms, 500);
  h.timers[0].fn();
  assert.equal(h.sockets.length, 2);
  h.sockets[1].serverClose(1006);
  await flush();
  assert.equal(h.timers[1].ms, 1000);
  h.timers[1].fn();
  h.sockets[2].open(); // success resets backoff
  h.sockets[2].serverClose(1006);
  await flush();
  assert.equal(h.timers[2].ms, 500);
  assert.equal(h.client.state.view, 'viewer');
});

test('close while session gone (upgrade 401) goes to login', async () => {
  let authed = true;
  const h = harness({ 'GET /api/status': () => res(200, { authenticated: authed, expiresAt: null }) });
  await h.client.start();
  authed = false;
  h.sockets[0].serverClose(1006);
  await flush(); await flush();
  assert.equal(h.client.state.view, 'login');
  assert.equal(h.timers.length, 0);
});

test('logout closes socket, posts logout, shows login', async () => {
  const h = harness({
    'GET /api/status': res(200, { authenticated: true, expiresAt: 1 }),
    'POST /api/logout': res(204, undefined),
  });
  await h.client.start();
  const ws = h.sockets[0];
  ws.open();
  await h.client.logout();
  assert.ok(ws.closedByClient);
  assert.ok(h.calls.some((c) => c.url === '/api/logout' && c.opts.method === 'POST'));
  assert.equal(h.client.state.view, 'login');
  assert.equal(h.timers.length, 0);
});
