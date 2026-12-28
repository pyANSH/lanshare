import { test } from 'node:test';
import assert from 'node:assert/strict';
import { initSegment, mediaSegment, spsSize, firstSPS, TIMESCALE } from '../mp4.js';
import { chooseMode, serverMode, createMSEPlayer, FRAME } from '../lib.js';

const CONTAINERS = new Set(['moov', 'trak', 'mdia', 'minf', 'dinf', 'stbl', 'mvex', 'moof', 'traf']);
const u32 = (b, at) => new DataView(b.buffer, b.byteOffset, b.byteLength).getUint32(at);
const name = (b, at) => String.fromCharCode(...b.subarray(at, at + 4));

// Parses boxes; throws unless the sizes add up exactly.
function boxes(bytes) {
  const out = [];
  let at = 0;
  while (at < bytes.length) {
    const size = u32(bytes, at);
    assert.ok(size >= 8 && at + size <= bytes.length, `bad box size ${size} at ${at}`);
    const type = name(bytes, at + 4);
    const body = bytes.subarray(at + 8, at + size);
    out.push({ type, size, body, children: CONTAINERS.has(type) ? boxes(body) : null });
    at += size;
  }
  return out;
}
const find = (list, path) => path.split('/').reduce((box, t) => (box.children || box).find((b) => b.type === t), list);
function fragment(bytes) {
  const list = boxes(bytes);
  const trun = find(list, 'moof/traf/trun').body;
  const tfdt = find(list, 'moof/traf/tfdt').body;
  return {
    types: list.map((b) => b.type),
    sequence: u32(find(list, 'moof/mfhd').body, 4),
    decodeTime: u32(tfdt, 4) * 2 ** 32 + u32(tfdt, 8),
    trunFlags: u32(trun, 0), count: u32(trun, 4), dataOffset: u32(trun, 8),
    duration: u32(trun, 12), sampleSize: u32(trun, 16), sampleFlags: u32(trun, 20),
    moofSize: list[0].size, mdat: list[1].body,
  };
}

// High profile SPS as x264 writes it for 640x360 (cropped from 640x368, with emulation prevention).
const SPS_360 = Uint8Array.from(Buffer.from('6764001eacd940a02ff97011000003000100000300320f162d96', 'hex'));
const PPS = Uint8Array.from([0x68, 0xeb, 0xe3, 0xcb]);
const avcC = Uint8Array.from([1, 0x64, 0, 0x28, 0xff, 0xe1, 0, SPS_360.length, ...SPS_360, 1, 0, PPS.length, ...PPS]);

test('SPS size, including cropping', () => {
  assert.deepEqual(spsSize(firstSPS(avcC)), { width: 640, height: 360 });
  assert.throws(() => firstSPS(Uint8Array.from([1, 2, 3])), /avcC/);
  assert.throws(() => spsSize(SPS_360.subarray(0, 5)), /SPS/);
});

test('init segment: ftyp + moov with avc1/avcC and mvex/trex', () => {
  const list = boxes(initSegment({ avcC, width: 640, height: 360 }));
  assert.deepEqual(list.map((b) => b.type), ['ftyp', 'moov']);
  assert.ok(find(list, 'moov/mvex/trex'));
  assert.equal(u32(find(list, 'moov/trak/mdia/mdhd').body, 12), TIMESCALE);
  const stsd = find(list, 'moov/trak/mdia/minf/stbl/stsd').body;
  const [avc1] = boxes(stsd.subarray(8));
  assert.equal(avc1.type, 'avc1');
  assert.deepEqual([u32(avc1.body, 24) >>> 16, u32(avc1.body, 24) & 0xffff], [640, 360]);
  const [config] = boxes(avc1.body.subarray(78));
  assert.equal(config.type, 'avcC');
  assert.deepEqual([...config.body], [...avcC]);
});

test('media segment: tfdt, trun flags, sizes and data offset', () => {
  const data = Uint8Array.from([0, 0, 0, 1, 0x65]);
  const decodeTime = 2 ** 40 + 5;
  const key = fragment(mediaSegment({ sequence: 7, decodeTime, duration: 33333, key: true, data }));
  assert.deepEqual(key.types, ['moof', 'mdat']);
  assert.equal(key.sequence, 7);
  assert.equal(key.decodeTime, decodeTime);
  assert.equal(key.trunFlags, 0x701);
  assert.equal(key.count, 1);
  assert.equal(key.duration, 33333);
  assert.equal(key.sampleSize, data.length);
  assert.equal(key.dataOffset, key.moofSize + 8);
  assert.equal(key.sampleFlags, 0x02000000);
  assert.deepEqual([...key.mdat], [...data]);
  const delta = fragment(mediaSegment({ sequence: 8, decodeTime, duration: 1, key: false, data }));
  assert.equal(delta.sampleFlags, 0x01010000);
});

class Emitter {
  listeners = {};
  addEventListener(t, f) { (this.listeners[t] ||= new Set()).add(f); }
  removeEventListener(t, f) { this.listeners[t]?.delete(f); }
  emit(t) { for (const f of [...(this.listeners[t] || [])]) f(); }
}

function mse(overrides = {}) {
  const env = { appended: [], removed: [], revoked: 0, errors: [], timers: [], ranges: [] };
  class SB extends Emitter {
    updating = false;
    buffered = { get length() { return env.ranges.length; }, start: (i) => env.ranges[i][0], end: (i) => env.ranges[i][1] };
    appendBuffer(d) {
      assert.equal(this.updating, false, 'append while updating');
      if (env.throwOnce) { const e = env.throwOnce; env.throwOnce = null; throw e; }
      this.updating = true; env.appended.push(d);
    }
    remove(a, b) { this.updating = true; env.removed.push([a, b]); env.ranges[0][0] = b; }
    finish() { this.updating = false; this.emit('updateend'); }
  }
  class MS extends Emitter {
    readyState = 'closed';
    constructor() { super(); env.source = this; }
    addSourceBuffer(type) { env.type = type; return (env.buffer = new SB()); }
    open() { this.readyState = 'open'; this.emit('sourceopen'); }
  }
  const video = Object.assign(new Emitter(), {
    currentTime: 0, paused: true, plays: 0,
    play() { this.plays++; this.paused = false; return Promise.resolve(); },
    removeAttribute() { this.src = ''; }, load() {},
  });
  env.video = video;
  env.player = createMSEPlayer({
    MediaSource: overrides.MediaSource || MS,
    URL: { createObjectURL: () => 'blob:x', revokeObjectURL: () => env.revoked++ },
    video,
    onError: (e) => env.errors.push(e),
    setTimeout: (fn) => env.timers.push(fn), clearTimeout: () => {},
  });
  env.player.hello({ codec: 'avc1.640028', width: 640, height: 360 });
  env.send = (type, timestamp = 0, payload = Uint8Array.from([0, 0, 0, 1, 0x41])) =>
    env.player.handle({ type, timestamp, payload: type === FRAME.CONFIG ? avcC : payload });
  return env;
}

test('player queues appends while updating and builds a gapless timeline', () => {
  const env = mse();
  env.send(FRAME.KEY, 1); // before config: ignored
  env.send(FRAME.CONFIG);
  env.send(FRAME.DELTA, 2); // before a key frame: ignored
  env.send(FRAME.KEY, 5000000);
  env.send(FRAME.DELTA, 5040000);
  env.send(FRAME.DELTA, 7000000); // unchanged screen for 2 s
  env.send(FRAME.DELTA, 7020000);
  assert.equal(env.appended.length, 0); // not open yet
  assert.equal(env.video.muted, true);
  env.source.open();
  assert.equal(env.type, 'video/mp4; codecs="avc1.640028"');
  assert.equal(env.source.duration, Infinity);
  for (let n = 1; n <= 5; n++) { assert.equal(env.appended.length, n); env.buffer.finish(); }
  assert.deepEqual(boxes(env.appended[0]).map((b) => b.type), ['ftyp', 'moov']);
  const f = env.appended.slice(1).map(fragment);
  assert.deepEqual(f.map((x) => x.sequence), [1, 2, 3, 4]);
  assert.equal(f[0].decodeTime, 5000000);
  assert.deepEqual(f.map((x) => x.duration), [33333, 40000, 100000, 20000]);
  for (let i = 1; i < f.length; i++) assert.equal(f[i].decodeTime, f[i - 1].decodeTime + f[i - 1].duration);
  assert.deepEqual(f.map((x) => x.sampleFlags), [0x02000000, 0x01010000, 0x01010000, 0x01010000]);

  env.send(FRAME.CONFIG); // new config: new init segment, then deltas wait for a key frame
  env.send(FRAME.DELTA, 8000000);
  assert.deepEqual(boxes(env.appended.at(-1)).map((b) => b.type), ['ftyp', 'moov']);
  env.buffer.finish();
  assert.equal(env.appended.length, 6);
  assert.deepEqual(env.errors, []);
});

test('player jumps to the live edge, plays and trims old video', () => {
  const env = mse();
  env.send(FRAME.CONFIG);
  env.source.open();
  env.ranges = [[100, 101]];
  env.buffer.finish();
  assert.equal(env.video.currentTime, 100.9);
  assert.equal(env.video.plays, 1);
  env.video.currentTime = 100.7; // 0.3 s behind: left alone
  env.buffer.updating = true;
  env.buffer.finish();
  assert.equal(env.video.currentTime, 100.7);
  env.ranges = [[100, 130]];
  env.buffer.updating = true;
  env.buffer.finish();
  assert.equal(env.video.currentTime, 129.9);
  env.send(FRAME.KEY, 1);
  assert.deepEqual(env.removed, [[100, 119.9]]);
  env.buffer.finish();
  assert.equal(env.appended.length, 2); // the frame goes in after the removal
});

test('player makes room on QuotaExceededError', () => {
  const env = mse();
  env.send(FRAME.CONFIG);
  env.source.open();
  env.ranges = [[0, 5]];
  env.buffer.finish();
  env.throwOnce = Object.assign(new Error('full'), { name: 'QuotaExceededError' });
  env.send(FRAME.KEY, 1);
  assert.equal(env.removed.length, 1);
  env.buffer.finish();
  assert.equal(env.appended.length, 2);
  assert.deepEqual(env.errors, []);
});

const failures = {
  'SourceBuffer error': (env) => env.buffer.emit('error'),
  'video error': (env) => env.video.emit('error'),
  'append throws': (env) => { env.buffer.finish(); env.throwOnce = new Error('decode'); env.send(FRAME.KEY, 1); },
  'appends never finish': (env) => { env.send(FRAME.KEY, 1); for (let i = 0; i < 700; i++) env.send(FRAME.DELTA, i); },
};
for (const [title, breakIt] of Object.entries(failures)) {
  test(`player reports once and cleans up: ${title}`, () => {
    const env = mse();
    env.send(FRAME.CONFIG);
    env.source.open();
    breakIt(env);
    assert.equal(env.errors.length, 1);
    assert.ok(env.player.failed);
    assert.equal(env.revoked, 1);
    const n = env.appended.length;
    env.send(FRAME.KEY, 2);
    assert.equal(env.appended.length, n);
  });
}

test('player fails when the source never opens or rejects the codec', () => {
  const a = mse();
  a.send(FRAME.CONFIG);
  a.timers[0]();
  assert.match(a.errors[0].message, /did not open/);
  class Bad extends Emitter {
    constructor() { super(); Bad.last = this; }
    addSourceBuffer() { throw new Error('NotSupported'); }
  }
  const b = mse({ MediaSource: Bad });
  b.send(FRAME.CONFIG);
  Bad.last.emit('sourceopen');
  assert.equal(b.errors[0].message, 'NotSupported');
});

test('reset releases the source without reporting an error', () => {
  const env = mse();
  env.send(FRAME.CONFIG);
  env.player.reset();
  env.player.reset();
  assert.equal(env.revoked, 1);
  assert.deepEqual(env.errors, []);
});

test('chooseMode prefers WebCodecs, then MSE, then JPEG', () => {
  const ok = { isTypeSupported: (t) => t === 'video/mp4; codecs="avc1.640028"' };
  const wc = { VideoDecoder: class {}, EncodedVideoChunk: class {} };
  assert.equal(chooseMode({ ...wc, MediaSource: ok }), 'h264');
  assert.equal(chooseMode({ MediaSource: ok }), 'mse');
  assert.equal(chooseMode({ ManagedMediaSource: ok }), 'mse');
  assert.equal(chooseMode({ MediaSource: ok }, 'avc1.640032'), 'jpeg');
  assert.equal(chooseMode({ MediaSource: { isTypeSupported: () => false } }), 'jpeg');
  assert.equal(chooseMode({ MediaSource: {} }), 'jpeg');
  assert.equal(chooseMode({}), 'jpeg');
  assert.deepEqual(['h264', 'mse', 'jpeg'].map(serverMode), ['h264', 'h264', 'jpeg']);
});
