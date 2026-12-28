import { test } from 'node:test';
import assert from 'node:assert/strict';
import { parseFrame, chooseMode, loginMessage, FRAME, wsURL, backoffDelay, createH264Player } from '../lib.js';

function frame(type, ts, payload) {
  const buf = new ArrayBuffer(9 + payload.length);
  const v = new DataView(buf);
  v.setUint8(0, type);
  v.setBigUint64(1, BigInt(ts), false);
  new Uint8Array(buf, 9).set(payload);
  return buf;
}

test('FRAME constants match contract', () => {
  assert.deepEqual({ ...FRAME }, { CONFIG: 1, KEY: 2, DELTA: 3, JPEG: 4 });
});

for (const [name, type] of Object.entries(FRAME)) {
  test(`parseFrame ${name}`, () => {
    const f = parseFrame(frame(type, 123456789, [9, 8, 7]));
    assert.equal(f.type, type);
    assert.equal(f.timestamp, 123456789);
    assert.deepEqual([...f.payload], [9, 8, 7]);
  });
}

test('parseFrame reads timestamp as big-endian uint64 incl. high word', () => {
  const ts = 2 ** 40 + 0x01020304; // needs the high 32 bits
  const buf = frame(FRAME.KEY, ts, []);
  assert.deepEqual([...new Uint8Array(buf, 1, 8)], [0, 0, 1, 0, 1, 2, 3, 4]);
  assert.equal(parseFrame(buf).timestamp, ts);
  const raw = new Uint8Array([3, 0, 0, 0, 0, 0, 0, 1, 0, 0xaa]);
  const f = parseFrame(raw.buffer);
  assert.equal(f.timestamp, 256);
  assert.deepEqual([...f.payload], [0xaa]);
});

test('parseFrame accepts views and rejects bad input', () => {
  const big = new Uint8Array([0xff, 4, 0, 0, 0, 0, 0, 0, 0, 5, 1]);
  const f = parseFrame(big.subarray(1));
  assert.equal(f.type, FRAME.JPEG);
  assert.equal(f.timestamp, 5);
  assert.deepEqual([...f.payload], [1]);
  assert.equal(parseFrame(new ArrayBuffer(8)), null);
  assert.equal(parseFrame(frame(0, 0, [])), null);
  assert.equal(parseFrame(frame(5, 0, [])), null);
  assert.equal(parseFrame('nope'), null);
  assert.equal(parseFrame(frame(FRAME.DELTA, 0, [])).payload.length, 0);
});

test('chooseMode', () => {
  assert.equal(chooseMode({ VideoDecoder: class {}, EncodedVideoChunk: class {} }), 'h264');
  assert.equal(chooseMode({}), 'jpeg');
  assert.equal(chooseMode({ VideoDecoder: class {} }), 'jpeg');
  assert.equal(chooseMode(undefined), 'jpeg');
});

test('loginMessage', () => {
  assert.equal(loginMessage(204, null), null);
  assert.equal(loginMessage(401, { error: 'wrong_password' }), 'Wrong password');
  assert.equal(loginMessage(429, { error: 'rate_limited', retryAfter: 42 }), 'Too many tries, wait 42 s');
  assert.equal(loginMessage(429, { retryAfter: 0.2 }), 'Too many tries, wait 1 s');
  assert.equal(loginMessage(429, null), 'Too many tries, wait a moment');
  assert.match(loginMessage(500, null), /500/);
});

test('wsURL and backoff', () => {
  assert.equal(wsURL({ protocol: 'http:', host: '192.168.1.5:8080' }), 'ws://192.168.1.5:8080/ws');
  assert.equal(wsURL({ protocol: 'https:', host: 'mac.local' }), 'wss://mac.local/ws');
  assert.equal(backoffDelay(0), 500);
  assert.equal(backoffDelay(1), 1000);
  assert.equal(backoffDelay(20), 10000);
});

test('createH264Player configures, decodes, closes frames, reports errors', () => {
  const log = [];
  let errCb, outCb;
  class VD {
    constructor(init) { outCb = init.output; errCb = init.error; this.state = 'unconfigured'; this.decodeQueueSize = 0; }
    configure(c) { log.push(['configure', c.codec, [...c.description]]); this.state = 'configured'; }
    decode(chunk) { log.push(['decode', chunk.type, chunk.timestamp]); }
    close() { this.state = 'closed'; log.push(['close']); }
  }
  class Chunk { constructor(o) { Object.assign(this, o); } }
  const drawn = [];
  let failed = null;
  const p = createH264Player({ VideoDecoder: VD, EncodedVideoChunk: Chunk, draw: (f) => drawn.push(f), onError: (e) => { failed = e; } });
  p.hello({ codec: 'avc1.64001f' });
  p.handle(parseFrame(frame(FRAME.KEY, 1, [1]))); // before config: ignored
  p.handle(parseFrame(frame(FRAME.CONFIG, 0, [0xa, 0xb])));
  p.handle(parseFrame(frame(FRAME.DELTA, 2, [1]))); // before key: ignored
  p.handle(parseFrame(frame(FRAME.KEY, 3, [1])));
  p.handle(parseFrame(frame(FRAME.DELTA, 4, [1])));
  assert.deepEqual(log, [['configure', 'avc1.64001f', [0xa, 0xb]], ['decode', 'key', 3], ['decode', 'delta', 4]]);
  let closed = false;
  outCb({ close() { closed = true; } });
  assert.equal(drawn.length, 1);
  assert.ok(closed);
  errCb(new Error('unsupported'));
  assert.equal(failed.message, 'unsupported');
  assert.ok(p.failed);
  p.handle(parseFrame(frame(FRAME.KEY, 5, [1])));
  assert.equal(log.filter((l) => l[0] === 'decode').length, 2);
});
