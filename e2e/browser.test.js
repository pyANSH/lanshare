import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import net from 'node:net';
import { chromium } from 'playwright';

const IP = process.env.HARNESS_IP;
const PORT = Number(process.env.HARNESS_PORT || 8080);
const CONTROL_PORT = Number(process.env.HARNESS_CONTROL_PORT || 8081);
const LAN = `http://${IP}:${PORT}`; // plain HTTP on a non-loopback address: what another device sees
const control = async (path) => (await fetch(`http://${IP}:${CONTROL_PORT}${path}`)).json();
const password = async () => (await control('/password')).password;

let browser, proxy, LOCAL;
// What a LAN viewer gets: H.264 (red) through MSE if this browser has the codec, else JPEG (blue).
let lanMSE, lanColour, lanMode;
const sockets = new Set();
const errors = [];

before(async () => {
  // A loopback URL is a secure context, so WebCodecs exists there.
  proxy = net.createServer((c) => {
    const u = net.connect(PORT, IP);
    sockets.add(c);
    c.on('close', () => { sockets.delete(c); u.destroy(); });
    c.pipe(u).pipe(c);
    c.on('error', () => u.destroy());
    u.on('error', () => c.destroy());
  });
  await new Promise((r) => proxy.listen(0, '127.0.0.1', r));
  LOCAL = `http://127.0.0.1:${proxy.address().port}`;
  browser = await chromium.launch();
  const page = await browser.newPage();
  await page.goto(LAN);
  lanMSE = await page.evaluate(() => !!window.MediaSource?.isTypeSupported('video/mp4; codecs="avc1.640028"'));
  await page.close();
  lanColour = lanMSE ? 'red' : 'blue';
  lanMode = lanMSE ? 'h264' : 'jpeg';
  console.log(`LAN viewers use ${lanMSE ? 'MSE' : 'JPEG'}`);
});

after(async () => {
  await browser?.close();
  proxy?.close();
});

async function open(base, options) {
  const context = await browser.newContext(options);
  const page = await context.newPage();
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('console', (m) => { if (/Content Security Policy/i.test(m.text())) errors.push(m.text()); });
  await page.goto(base);
  await page.locator('#login').waitFor();
  return { context, page };
}

async function submit(page, value) {
  await page.fill('#password', value);
  await page.press('#password', 'Enter');
}

const message = (page, re) => page.waitForFunction(
  (source) => new RegExp(source).test(document.getElementById('login-msg').textContent), re.source);

// Centre pixel of whatever is on screen: the MSE <video> or the canvas.
const centre = () => {
  const video = document.getElementById('video');
  let c = document.getElementById('screen');
  if (!video.hidden) {
    if (video.readyState < 2) return [0, 0, 0];
    c = document.createElement('canvas');
    c.width = video.videoWidth;
    c.height = video.videoHeight;
    c.getContext('2d').drawImage(video, 0, 0);
  }
  return [...c.getContext('2d').getImageData(c.width >> 1, c.height >> 1, 1, 1).data.slice(0, 3)];
};
const pixel = (page) => page.evaluate(centre);

async function painted(page, colour) {
  const deadline = Date.now() + 15000;
  let rgb;
  do {
    rgb = await pixel(page);
    const [r, g, b] = rgb;
    if (colour === 'red' ? r > 180 && g < 80 && b < 80 : b > 180 && r < 80 && g < 80) return;
    await page.waitForTimeout(100);
  } while (Date.now() < deadline);
  assert.fail(`never painted ${colour}, last pixel ${rgb}`);
}

const status = (page) => page.evaluate(async () => (await fetch('/api/status')).json());

const wsOpens = (page) => page.evaluate(() => new Promise((resolve) => {
  const s = new WebSocket(`ws://${location.host}/ws`);
  s.onopen = () => resolve(true);
  s.onerror = () => resolve(false);
}));

test('login page only; no session means no status auth and no stream', async () => {
  const { context, page } = await open(LAN);
  assert.equal(await page.isVisible('#viewer'), false);
  assert.equal(await page.isVisible('#loading'), false);
  assert.deepEqual(await status(page), { authenticated: false, expiresAt: null });
  assert.equal(await wsOpens(page), false);
  await context.close();
});

test('wrong password shows message and sets no cookie', async () => {
  const { context, page } = await open(LAN);
  await submit(page, 'not-the-password');
  await message(page, /^Wrong password$/);
  assert.deepEqual(await context.cookies(), []);
  assert.equal(await page.isVisible('#viewer'), false);
  await context.close();
});

test('LAN address: login (sloppy typing), hidden cookie, picture without WebCodecs, 24h expiry, fullscreen, logout', async () => {
  const { context, page } = await open(LAN, { viewport: { width: 390, height: 740 } });
  await control('/modes');
  const pw = await password();
  assert.match(pw, /^[a-z]+-[a-z]+-[2-9]{2}$/);
  await submit(page, pw.toUpperCase().replaceAll('-', ' '));
  await painted(page, lanColour);
  assert.equal(await page.isVisible('#login'), false);
  assert.equal(await page.textContent('#conn'), 'Live');
  assert.equal(await page.evaluate(() => typeof window.VideoDecoder), 'undefined');
  assert.deepEqual([...new Set((await control('/modes')).modes)], [lanMode]);
  assert.equal(await page.isVisible('#video'), lanMSE);
  assert.equal(await page.isVisible('#screen'), !lanMSE);
  if (lanMSE) {
    const at = () => page.evaluate(() => document.getElementById('video').currentTime);
    const first = await at();
    await page.waitForTimeout(1500);
    assert.ok(await at() > first + 0.5, 'video keeps playing');
    await painted(page, 'red'); // no fallback after many delta frames
    assert.deepEqual((await control('/modes')).modes, []);
  }

  const [cookie] = await context.cookies();
  assert.equal(cookie.name, 'lanshare_session');
  assert.match(cookie.value, /^[0-9a-f]{64}$/);
  assert.equal(cookie.httpOnly, true);
  assert.equal(cookie.sameSite, 'Strict');
  assert.equal(cookie.path, '/');
  assert.equal(await page.evaluate(() => document.cookie), '');
  const s = await status(page);
  assert.equal(s.authenticated, true);
  assert.ok(Math.abs(s.expiresAt - Date.now() / 1000 - 86400) < 900, `expiresAt ${s.expiresAt}`);

  await page.click('#fs-btn');
  await page.waitForFunction(() => document.fullscreenElement?.id === 'viewer');
  await page.click('#fs-btn');
  await page.waitForFunction(() => !document.fullscreenElement);

  await page.reload();
  await painted(page, lanColour); // the session survives a reload

  await page.click('#logout-btn');
  await page.locator('#login').waitFor();
  assert.equal((await status(page)).authenticated, false);
  await page.reload();
  await page.locator('#login').waitFor();
  assert.equal(await page.isVisible('#viewer'), false);
  await context.close();
});

test('WebCodecs browser decodes the H.264 stream (config from AVCDecoderConfig)', async () => {
  const { context, page } = await open(LOCAL);
  await control('/modes');
  await submit(page, await password());
  await painted(page, 'red');
  await page.waitForTimeout(1500); // key + delta frames keep decoding, no fallback
  const [r, g, b] = await pixel(page);
  assert.ok(r > 180 && g < 80 && b < 80, `pixel ${r},${g},${b}`);
  assert.deepEqual([...new Set((await control('/modes')).modes)], ['h264']);
  await context.close();
});

for (const [name, expire] of [['New password', '/renew'], ['24h expiry', '/advance?86401']]) {
  test(`${name} ends open viewers in both modes and the old password stops working`, async () => {
    const old = await password();
    const a = await open(LAN);
    const b = await open(LOCAL);
    await submit(a.page, old);
    await submit(b.page, old);
    await painted(a.page, lanColour);
    await painted(b.page, 'red');
    await control(expire);
    for (const { page } of [a, b]) {
      await message(page, /^Password changed, log in again$/);
      assert.equal(await page.isVisible('#viewer'), false);
      assert.equal((await status(page)).authenticated, false);
      assert.equal(await wsOpens(page), false);
    }
    assert.notEqual(await password(), old);
    await submit(a.page, old);
    await message(a.page, /^Wrong password$/);
    await submit(a.page, await password());
    await painted(a.page, lanColour);
    await a.context.close();
    await b.context.close();
  });
}

test('five wrong passwords lock the address, even for the right one, until the window passes', async () => {
  await control('/advance?301'); // forget failures from earlier tests
  const { context, page } = await open(LAN);
  for (let i = 0; i < 5; i++) {
    const response = page.waitForResponse('**/api/login');
    await submit(page, `wrong-${i}`);
    assert.equal((await response).status(), 401);
    await page.waitForFunction(() => !document.getElementById('login-btn').disabled);
  }
  const blocked = page.waitForResponse('**/api/login');
  await submit(page, await password());
  const r = await blocked;
  assert.equal(r.status(), 429);
  const wait = Number(r.headers()['retry-after']);
  assert.ok(wait > 280 && wait <= 300, `Retry-After ${wait}`);
  await message(page, /^Too many tries, wait \d+ s$/);
  assert.equal(await page.isVisible('#viewer'), false);
  await control('/advance?301');
  await submit(page, await password());
  await painted(page, lanColour);
  await context.close();
});

test('MSE failure on the LAN address falls back to a JPEG picture', async (t) => {
  if (!lanMSE) return t.skip('this browser has no MSE H.264');
  const context = await browser.newContext();
  await context.addInitScript(() => {
    window.MediaSource.prototype.addSourceBuffer = () => { throw new DOMException('unsupported', 'NotSupportedError'); };
  });
  const page = await context.newPage();
  await page.goto(LAN);
  await control('/modes');
  await submit(page, await password());
  await painted(page, 'blue');
  assert.deepEqual((await control('/modes')).modes, ['h264', 'jpeg']);
  assert.equal(await page.isVisible('#video'), false);
  await context.close();
});

test('H.264 decoder failure falls back to a JPEG picture', async () => {
  const context = await browser.newContext();
  await context.addInitScript(() => {
    window.VideoDecoder.prototype.configure = () => { throw new DOMException('unsupported', 'NotSupportedError'); };
  });
  const page = await context.newPage();
  await page.goto(LOCAL);
  await control('/modes');
  await submit(page, await password());
  await painted(page, 'blue');
  assert.deepEqual((await control('/modes')).modes, ['h264', 'jpeg']);
  await context.close();
});

test('dropped connection reconnects without a new login', async () => {
  const { context, page } = await open(LOCAL);
  await submit(page, await password());
  await painted(page, 'red');
  for (const socket of sockets) socket.destroy();
  await page.waitForFunction(() => document.getElementById('conn').textContent.startsWith('Reconnecting'));
  await page.waitForFunction(() => document.getElementById('conn').textContent === 'Live');
  assert.equal(await page.isVisible('#login'), false);
  await context.close();
});

test('no page errors or CSP violations', () => {
  assert.deepEqual(errors, []);
});
