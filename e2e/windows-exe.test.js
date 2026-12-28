// SPDX-License-Identifier: MIT
// The real LANShare.exe with its default ports, driven through its tray window:
// port choice, native menu, clipboard, mDNS on the LAN, remembered firewall
// refusal, single instance, Quit. Runs on Windows (scripts: e2e/windows-exe.sh).
import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import { spawn, execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync, mkdirSync, rmSync } from 'node:fs';
import { hostname } from 'node:os';
import http from 'node:http';
import net from 'node:net';
import dgram from 'node:dgram';
import path from 'node:path';

const EXE = path.resolve('LANShare.exe');
const DATA = path.resolve('appdata');
const FILE = path.resolve('password.txt');
const HOST = hostname().split('.')[0];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const password = () => readFileSync(FILE, 'utf8').trim();

const ps = (script) => execFileSync('powershell.exe', ['-NoProfile', '-NonInteractive', '-EncodedCommand',
  Buffer.from(`$ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[Text.Encoding]::UTF8; ${script}`, 'utf16le').toString('base64')],
{ encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).replace(/\r/g, '').trim();

const WIN32 = `Add-Type -TypeDefinition 'using System; using System.Text; using System.Runtime.InteropServices;
public static class W {
 [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern IntPtr FindWindow(string c, string n);
 [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern IntPtr FindWindowEx(IntPtr p, IntPtr a, string c, string n);
 [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr h, uint m, IntPtr w, IntPtr l);
 [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr h, uint m, IntPtr w, IntPtr l);
 [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
 [DllImport("user32.dll")] public static extern int GetMenuItemCount(IntPtr m);
 [DllImport("user32.dll", CharSet=CharSet.Unicode)] public static extern int GetMenuString(IntPtr m, uint i, StringBuilder s, int n, uint f);
}';
$tray = $null; $tray = [W]::FindWindow('LANShareTray', 'LANShare'); if ($tray -eq [IntPtr]::Zero) { throw 'no tray window' };`;

const post = (msg, w, l = 0) => ps(`${WIN32} [void][W]::PostMessage($tray, ${msg}, [IntPtr]${w}, [IntPtr]${l})`);
const command = (id) => post(0x111, id);

// Opens the tray menu as a right click does, reads the native menu, closes it.
const menu = (pid) => JSON.parse(ps(`${WIN32}
[void][W]::PostMessage($tray, 0x8001, [IntPtr]0, [IntPtr]0x205)
$items = @()
foreach ($try in 1..30) {
  Start-Sleep -Milliseconds 100
  $w = [IntPtr]::Zero
  while (($w = [W]::FindWindowEx([IntPtr]::Zero, $w, '#32768', $null)) -ne [IntPtr]::Zero) {
    $owner = 0; [void][W]::GetWindowThreadProcessId($w, [ref]$owner)
    if ($owner -ne ${pid}) { continue }
    $m = [W]::SendMessage($w, 0x1E1, [IntPtr]0, [IntPtr]0)
    for ($i = 0; $i -lt [W]::GetMenuItemCount($m); $i++) {
      $s = New-Object Text.StringBuilder 300; [void][W]::GetMenuString($m, $i, $s, 300, 0x400); $items += $s.ToString()
    }
    break
  }
  if ($items.Count) { break }
}
[void][W]::PostMessage($tray, 0x1F, [IntPtr]0, [IntPtr]0)
ConvertTo-Json -Compress @($items | Where-Object { $_ })`));

function request(host, port, method, url, headers = {}, body) {
  return new Promise((resolve, reject) => {
    const r = http.request({ host, port, method, path: url, headers, agent: false, timeout: 3000 }, (res) => {
      let data = '';
      res.on('data', (d) => { data += d; });
      res.on('end', () => resolve({ status: res.statusCode, headers: res.headers, body: data }));
    });
    r.on('timeout', () => r.destroy(new Error('timeout')));
    r.on('error', reject);
    r.end(body);
  });
}

// A logged-in viewer on a bare socket; resolves closed with [code, reason].
async function viewer(host, port) {
  const login = await request(host, port, 'POST', '/api/login', { 'content-type': 'application/json' },
    JSON.stringify({ password: password() }));
  assert.equal(login.status, 204);
  const cookie = login.headers['set-cookie'][0].split(';')[0];
  return new Promise((resolve, reject) => {
    const r = http.request({ host, port, path: '/ws', agent: false, headers: {
      cookie, connection: 'Upgrade', upgrade: 'websocket', 'sec-websocket-version': '13',
      'sec-websocket-key': 'dGhlIHNhbXBsZSBub25jZQ==', origin: `http://${host}:${port}` } });
    r.on('upgrade', (_, socket, head) => {
      let data = head;
      const closed = new Promise((done) => {
        const scan = () => {
          while (data.length >= 2) {
            let n = data[1] & 127, at = 2;
            if (n === 126) { if (data.length < 4) return; n = data.readUInt16BE(2); at = 4; }
            else if (n === 127) { if (data.length < 10) return; n = Number(data.readBigUInt64BE(2)); at = 10; }
            if (data.length < at + n) return;
            if ((data[0] & 15) === 8) done([data.readUInt16BE(at), data.subarray(at + 2, at + n).toString()]);
            data = data.subarray(at + n);
          }
        };
        socket.on('data', (d) => { data = Buffer.concat([data, d]); scan(); });
        socket.on('error', () => {});
        scan();
      });
      resolve({ socket, closed });
    });
    r.on('response', (res) => reject(new Error(`no upgrade: ${res.statusCode}`)));
    r.on('error', reject);
    r.end();
  });
}

function parse(b) {
  let at = 12;
  const read = (p) => {
    const labels = [];
    let next;
    while (b[p]) {
      if (b[p] >= 192) { next ??= p + 2; p = b.readUInt16BE(p) & 0x3fff; continue; }
      labels.push(b.subarray(p + 1, p + 1 + b[p]).toString());
      p += 1 + b[p];
    }
    return [labels.join('.'), next ?? p + 1];
  };
  for (let q = 0; q < b.readUInt16BE(4); q++) at = read(at)[1] + 4;
  const out = [];
  const count = b.readUInt16BE(6) + b.readUInt16BE(8) + b.readUInt16BE(10);
  for (let i = 0; i < count; i++) {
    const [owner, p] = read(at);
    const type = b.readUInt16BE(p), len = b.readUInt16BE(p + 8), data = p + 10;
    out.push({ owner, type, ptr: type === 12 ? read(data)[0] : null, port: type === 33 ? b.readUInt16BE(data + 4) : null });
    at = data + len;
  }
  return out;
}

let app, blocker, ip, mdns;
const heard = [];
const exited = (p) => p.exitCode !== null || p.signalCode !== null;
const env = () => {
  const e = { ...process.env, LOCALAPPDATA: DATA, LANSHARE_TEST_PASSWORD_FILE: FILE };
  delete e.LANSHARE_TEST_PORT;
  delete e.LANSHARE_NO_FIREWALL;
  return e;
};
const listening = (pid) => ps(`@(Get-NetTCPConnection -State Listen -OwningProcess ${pid} -ErrorAction SilentlyContinue | ForEach-Object { $_.LocalAddress + ' ' + $_.LocalPort }) -join ';'`)
  .split(';').filter(Boolean);
const elevated = () => ps(`([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole('Administrators')`) === 'True';

before(async () => {
  assert.equal(elevated(), false, 'refusing: an elevated run would really change the firewall');
  assert.equal(ps(`@(Get-Process LANShare -ErrorAction SilentlyContinue).Count`), '0', 'a LANShare is already running');
  ip = ps(`(Find-NetRoute -RemoteIPAddress 1.1.1.1 | Select-Object -First 1).IPAddress`);
  // Remember a refusal for this path, so the first-start step must not prompt.
  mkdirSync(path.join(DATA, 'LANShare'), { recursive: true });
  writeFileSync(path.join(DATA, 'LANShare', 'firewall-refused'), EXE);
  // Another program on 8080: LANShare must move on to 8081.
  blocker = net.createServer((c) => c.destroy());
  await new Promise((r, j) => blocker.once('error', j).listen(8080, '127.0.0.1', r));
  mdns = dgram.createSocket({ type: 'udp4', reuseAddr: true });
  await new Promise((r) => mdns.bind(5353, r));
  mdns.addMembership('224.0.0.251', ip);
  mdns.on('message', (b) => { if (b[2] & 0x80 && b.includes('LANShare on ')) heard.push(b); });
  app = spawn(EXE, [], { env: env(), stdio: 'ignore' });
  for (let i = 0; ; i++) {
    try { await request('127.0.0.1', 8081, 'GET', '/api/status'); break; } catch (e) { if (i > 60) throw e; await sleep(250); }
  }
});

after(() => {
  if (app && !exited(app)) app.kill();
  blocker?.close();
  mdns?.close();
  rmSync(DATA, { recursive: true, force: true });
});

test('default ports: skips the taken 8080, listens on every interface on 8081, answers on loopback and LAN IP', async () => {
  const at = listening(app.pid);
  assert.ok(at.some((a) => a === '0.0.0.0 8081' || a === ':: 8081'), `listening ${at}`);
  assert.ok(at.every((a) => a.endsWith(' 8081')), `listening ${at}`);
  for (const host of ['127.0.0.1', ip]) {
    const r = await request(host, 8081, 'GET', '/api/status');
    assert.equal(r.status, 200);
    assert.equal(r.body, '{"authenticated":false,"expiresAt":null}');
  }
});

test('wire on the real exe: wrong password 401, other Origin 403, ws without session 401', async () => {
  const json = { 'content-type': 'application/json' };
  const wrong = await request(ip, 8081, 'POST', '/api/login', json, '{"password":"nope"}');
  assert.deepEqual([wrong.status, wrong.body, wrong.headers['set-cookie']], [401, '{"error":"wrong_password"}', undefined]);
  const origin = await request(ip, 8081, 'POST', '/api/login', { ...json, origin: 'http://evil.example' },
    JSON.stringify({ password: password() }));
  assert.equal(origin.status, 403);
  assert.equal((await request(ip, 8081, 'GET', '/ws')).status, 401);
});

test('tray menu, viewer count, New Password', async () => {
  const items = menu(app.pid);
  const old = password();
  const expected = new Date(Date.now() + 24 * 3600e3);
  for (const want of [`http://${ip}:8081`, `http://${HOST.toLowerCase()}.local:8081`, 'Copy URL', 'Copy Password',
    'New Password', '0 viewers', 'Open Web Page', 'Quit', 'Windows Firewall may block viewers…']) {
    assert.ok(items.includes(want), `no "${want}" in ${JSON.stringify(items)}`);
  }
  const line = items.find((i) => i.startsWith('Password: '));
  const m = /^Password: (\S+) \(expires (\d\d):(\d\d)\)$/.exec(line);
  assert.ok(m, line);
  assert.equal(m[1], old);
  const off = Math.abs(Number(m[2]) * 60 + Number(m[3]) - (expected.getHours() * 60 + expected.getMinutes()));
  assert.ok(Math.min(off, 1440 - off) <= 3, line);

  const v = await viewer(ip, 8081);
  await sleep(300);
  assert.ok(menu(app.pid).includes('1 viewer'), 'viewer count after connect');
  command(3);
  const code = await Promise.race([v.closed, sleep(8000).then(() => 'no close')]);
  v.socket.destroy();
  assert.deepEqual(code, [4001, 'session_ended']);
  assert.notEqual(password(), old);
  await sleep(300);
  const after = menu(app.pid);
  assert.ok(after.some((i) => i.startsWith(`Password: ${password()} `)), JSON.stringify(after));
  assert.ok(after.includes('0 viewers'), JSON.stringify(after));
});

test('menu commands copy to the clipboard', async (t) => {
  // Only touch a clipboard that can be put back: empty or plain text.
  const formats = ps(`Add-Type -AssemblyName System.Windows.Forms; try { $d=[Windows.Forms.Clipboard]::GetDataObject(); if ($d) { $d.GetFormats() -join ',' } } catch { 'unavailable' }`);
  if (formats === 'unavailable') return t.skip('NOT VERIFIED: the clipboard cannot be opened (locked desktop)');
  const rich = formats.split(',').filter((f) => f && !/^(System\.String|UnicodeText|Text|OEMText|Locale)$/.test(f));
  if (rich.length) return t.skip(`clipboard holds ${rich}, left alone`);
  const saved = ps(`[Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes([string](Get-Clipboard -Raw)))`);
  const clip = async (id) => { command(id); await sleep(500); return ps('Get-Clipboard -Raw'); };
  try {
    assert.equal(await clip(2), password());
    assert.equal(await clip(1), `http://${ip}:8081`);
    assert.equal(await clip(100), `http://${ip}:8081`);
  } finally {
    ps(`$t=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('${saved}')); if ($t) { Set-Clipboard -Value $t } else { Add-Type -AssemblyName System.Windows.Forms; [Windows.Forms.Clipboard]::Clear() }`);
  }
});

// Only announcements can be heard from the same PC: Go turns multicast loopback
// off on the responder's socket, and Windows applies that on the receiving side,
// so a local query never reaches it.
test('mDNS: the start-up announcement on the LAN names "LANShare on <host>" on port 8081', () => {
  const instance = `LANShare on ${HOST}._http._tcp.local`;
  const records = heard.map(parse).find((rs) => rs.some((r) => r.ptr === instance));
  assert.ok(records, `no announcement among ${heard.length} packets`);
  assert.equal(records.find((r) => r.type === 33 && r.owner === instance)?.port, 8081, JSON.stringify(records));
});

test('a second start does not serve; Quit ends the first cleanly', async () => {
  const second = spawn(EXE, [], { env: env(), stdio: 'ignore' });
  try {
    await sleep(2500);
    assert.deepEqual(listening(second.pid), []);
  } finally {
    second.kill();
  }
  command(5);
  for (let i = 0; i < 40 && !exited(app); i++) await sleep(250);
  assert.equal(app.exitCode, 0);
  const log = readFileSync(path.join(DATA, 'LANShare', 'lanshare.log'), 'utf8');
  assert.match(log, /declined earlier/);
  assert.match(log, /listening on port 8081/);
  assert.match(log, /quitting/);
});
