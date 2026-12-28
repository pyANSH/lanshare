// SPDX-License-Identifier: MIT
// The real LANShare.exe, watched by Microsoft Edge through Playwright. Both run
// on Windows, so the LAN address is the real one. Run by
// scripts/smoke-windows.sh, which sets LIVE_IP, LIVE_PORT and
// LIVE_PASSWORD_FILE.
import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { execFileSync } from 'node:child_process';
import { chromium } from 'playwright';

const { LIVE_IP: IP, LIVE_PORT: PORT, LIVE_PASSWORD_FILE: FILE } = process.env;
const LAN = `http://${IP}:${PORT}`; // plain HTTP: what another device sees
const LOCAL = `http://127.0.0.1:${PORT}`; // a secure context, so WebCodecs exists
const password = async () => (await readFile(FILE, 'utf8')).trim();

let browser;

before(async () => {
  // Edge is part of Windows and, unlike bare Chromium, has the H.264 codec.
  browser = await chromium.launch({ channel: process.env.LIVE_BROWSER || 'msedge' });
});

after(async () => {
  await browser?.close();
});

// A logged-in viewer that records the frame types it gets and the modes it asks for.
async function watch(base, init) {
  const context = await browser.newContext();
  if (init) await context.addInitScript(init);
  const page = await context.newPage();
  const seen = { types: new Map(), modes: [], errors: [] };
  page.on('pageerror', (e) => seen.errors.push(e.message));
  page.on('websocket', (ws) => {
    ws.on('framereceived', ({ payload }) => {
      if (typeof payload !== 'string') seen.types.set(payload[0], (seen.types.get(payload[0]) || 0) + 1);
    });
    ws.on('framesent', ({ payload }) => { if (typeof payload === 'string') seen.modes.push(JSON.parse(payload).mode); });
  });
  await page.goto(base);
  await page.locator('#login').waitFor();
  await page.fill('#password', await password());
  await page.press('#password', 'Enter');
  return { context, page, seen };
}

// Waits until the picture on screen is not black, and returns its size and
// brightest sample.
async function picture(page) {
  const handle = await page.waitForFunction(() => {
    const video = document.getElementById('video');
    const source = video.hidden ? document.getElementById('screen') : video;
    const [w, h] = video.hidden ? [source.width, source.height] : [video.videoWidth, video.videoHeight];
    if (!w || !h || document.getElementById('viewer').hidden || (!video.hidden && video.readyState < 2)) return null;
    const c = document.createElement('canvas');
    c.width = 64;
    c.height = 36;
    const g = c.getContext('2d');
    g.drawImage(source, 0, 0, 64, 36);
    const data = g.getImageData(0, 0, 64, 36).data;
    let brightest = 0;
    for (let i = 0; i < data.length; i += 4) brightest = Math.max(brightest, data[i], data[i + 1], data[i + 2]);
    return brightest > 40 ? { w, h, brightest, video: !video.hidden } : null;
  }, null, { timeout: 30000, polling: 200 });
  return handle.jsonValue();
}

// Waits for at least count frames of each type (1 config, 2 key, 3 delta, 4 JPEG).
async function frames(page, seen, wanted) {
  const deadline = Date.now() + 20000;
  while (!Object.entries(wanted).every(([type, count]) => (seen.types.get(Number(type)) || 0) >= count)) {
    assert.ok(Date.now() < deadline, `frames ${JSON.stringify([...seen.types])}, wanted ${JSON.stringify(wanted)}`);
    await page.waitForTimeout(100);
  }
}

test('LAN address: H.264 through MSE', async (t) => {
  const { context, page, seen } = await watch(LAN);
  const shown = await picture(page);
  await frames(page, seen, { 1: 1, 2: 1, 3: 3 });
  assert.equal(shown.video, true, 'MSE <video> is on screen');
  assert.deepEqual(seen.modes, ['h264']);
  assert.equal(seen.types.has(4), false);
  assert.deepEqual(seen.errors, []);
  t.diagnostic(`${shown.w}x${shown.h}, frames by type ${JSON.stringify([...seen.types])}`);
  await context.close();
});

test('loopback: H.264 through WebCodecs', async (t) => {
  const { context, page, seen } = await watch(LOCAL);
  const shown = await picture(page);
  await frames(page, seen, { 1: 1, 2: 1, 3: 3 });
  assert.equal(shown.video, false, 'canvas is on screen');
  assert.deepEqual(seen.modes, ['h264']);
  assert.deepEqual(seen.errors, []);
  t.diagnostic(`${shown.w}x${shown.h}, frames by type ${JSON.stringify([...seen.types])}`);
  await context.close();
});

const breakMSE = () => {
  window.MediaSource.prototype.addSourceBuffer = () => { throw new DOMException('unsupported', 'NotSupportedError'); };
};
const breakWebCodecs = () => {
  window.VideoDecoder.prototype.configure = () => { throw new DOMException('unsupported', 'NotSupportedError'); };
};

for (const [name, base, init] of [['LAN', LAN, breakMSE], ['loopback', LOCAL, breakWebCodecs]]) {
  test(`${name}: JPEG when H.264 cannot be played`, async (t) => {
    const { context, page, seen } = await watch(base, init);
    await frames(page, seen, { 4: 3 });
    const shown = await picture(page);
    assert.equal(shown.video, false);
    assert.deepEqual(seen.modes, ['h264', 'jpeg']);
    t.diagnostic(`${shown.w}x${shown.h}, frames by type ${JSON.stringify([...seen.types])}`);
    await context.close();
  });
}

test('tray New Password disconnects the viewer; the new password works', async () => {
  const { context, page } = await watch(LAN);
  await picture(page);
  const old = await password();
  // WM_COMMAND cmdNewPassword (cmd/lanshare/ui.go) to the tray window.
  const sent = execFileSync('powershell.exe', ['-NoProfile', '-NonInteractive', '-Command',
    `$u = Add-Type -PassThru -Name U -Namespace L -MemberDefinition '` +
    `[DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern IntPtr FindWindow(string c, string n);` +
    `[DllImport("user32.dll")] public static extern bool PostMessage(IntPtr h, uint m, IntPtr w, IntPtr l);'; ` +
    `$h = $u::FindWindow('LANShareTray', 'LANShare'); $u::PostMessage($h, 0x111, [IntPtr]3, [IntPtr]0)`,
  ], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'] });
  assert.equal(sent.trim(), 'True');
  await page.waitForFunction(() => /^Password changed/.test(document.getElementById('login-msg').textContent));
  assert.notEqual(await password(), old);
  await page.fill('#password', await password());
  await page.press('#password', 'Enter');
  await picture(page);
  await context.close();
});
