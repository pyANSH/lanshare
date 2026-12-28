// Minimal fragmented MP4 muxer for one H.264 video track (for Media Source Extensions).
// Pure: bytes in, bytes out. Samples are AVCC (length prefixed NAL units), as the server sends them.

export const TIMESCALE = 1000000; // frame timestamps are microseconds
const TRACK_ID = 1;

function concat(parts) {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of parts) { out.set(p, at); at += p.length; }
  return out;
}

const u16 = (...values) => concat(values.map((v) => new Uint8Array([(v >>> 8) & 255, v & 255])));
const u32 = (...values) => concat(values.map((v) => new Uint8Array([(v >>> 24) & 255, (v >>> 16) & 255, (v >>> 8) & 255, v & 255])));
const u64 = (v) => u32(Math.floor(v / 4294967296), v >>> 0);
const ascii = (s) => Uint8Array.from(s, (c) => c.charCodeAt(0));
const zeros = (n) => new Uint8Array(n);

function box(type, ...parts) {
  const body = concat(parts);
  return concat([u32(8 + body.length), ascii(type), body]);
}
const fullBox = (type, version, flags, ...parts) => box(type, u32(version * 16777216 + flags), ...parts);

const MATRIX = u32(0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000);

// First SPS of an avcC record (ISO/IEC 14496-15).
export function firstSPS(avcC) {
  if (!avcC || avcC.length < 8 || avcC[0] !== 1 || (avcC[5] & 31) < 1) throw new Error('bad avcC record');
  const length = (avcC[6] << 8) | avcC[7];
  if (length < 4 || 8 + length > avcC.length) throw new Error('bad avcC record');
  return avcC.subarray(8, 8 + length);
}

// Picture size in pixels from an SPS NAL unit (ITU-T H.264 7.3.2.1).
export function spsSize(sps) {
  const bytes = [];
  for (let i = 1; i < sps.length; i++) { // skip the NAL header, drop emulation prevention bytes
    if (i >= 3 && sps[i] === 3 && sps[i - 1] === 0 && sps[i - 2] === 0) continue;
    bytes.push(sps[i]);
  }
  let pos = 0;
  const bit = () => {
    if (pos >= bytes.length * 8) throw new Error('truncated SPS');
    const b = (bytes[pos >> 3] >> (7 - (pos & 7))) & 1;
    pos++;
    return b;
  };
  const bits = (n) => { let v = 0; while (n--) v = v * 2 + bit(); return v; };
  const ue = () => {
    let n = 0;
    while (!bit()) if (++n > 31) throw new Error('bad SPS');
    return 2 ** n - 1 + bits(n);
  };
  const se = () => { const v = ue(); return v & 1 ? (v + 1) / 2 : -v / 2; };

  const profile = bits(8);
  bits(16); // constraint flags, level
  ue(); // seq_parameter_set_id
  let chroma = 1;
  if ([100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135].includes(profile)) {
    chroma = ue();
    if (chroma === 3) bit();
    ue(); ue(); bit(); // bit depths, transform bypass
    if (bit()) { // scaling matrices
      for (let i = 0; i < (chroma === 3 ? 12 : 8); i++) {
        if (!bit()) continue;
        let last = 8, next = 8;
        for (let j = 0; j < (i < 6 ? 16 : 64); j++) {
          if (next !== 0) next = (last + se() + 256) % 256;
          if (next !== 0) last = next;
        }
      }
    }
  }
  ue(); // log2_max_frame_num
  const pocType = ue();
  if (pocType === 0) ue();
  else if (pocType === 1) {
    bit(); se(); se();
    for (let i = ue(); i > 0; i--) se();
  }
  ue(); bit(); // max_num_ref_frames, gaps allowed
  const widthMbs = ue() + 1;
  const heightUnits = ue() + 1;
  const frameOnly = bit();
  if (!frameOnly) bit();
  bit(); // direct_8x8_inference
  let left = 0, right = 0, top = 0, bottom = 0;
  if (bit()) { left = ue(); right = ue(); top = ue(); bottom = ue(); }
  const unitX = chroma === 1 || chroma === 2 ? 2 : 1;
  const unitY = (chroma === 1 ? 2 : 1) * (2 - frameOnly);
  return {
    width: widthMbs * 16 - unitX * (left + right),
    height: (2 - frameOnly) * heightUnits * 16 - unitY * (top + bottom),
  };
}

// ftyp + moov for the given avcC record.
export function initSegment({ avcC, width, height }) {
  const ftyp = box('ftyp', ascii('isom'), u32(512), ascii('isomiso6avc1mp41'));
  const mvhd = fullBox('mvhd', 0, 0, u32(0, 0, TIMESCALE, 0, 0x10000), u16(0x100, 0), u32(0, 0), MATRIX,
    zeros(24), u32(TRACK_ID + 1));
  const tkhd = fullBox('tkhd', 0, 7, u32(0, 0, TRACK_ID, 0, 0, 0, 0), u16(0, 0, 0, 0), MATRIX,
    u32(width * 65536, height * 65536));
  const mdhd = fullBox('mdhd', 0, 0, u32(0, 0, TIMESCALE, 0), u16(0x55c4, 0)); // language "und"
  const hdlr = fullBox('hdlr', 0, 0, u32(0), ascii('vide'), zeros(12), ascii('video\0'));
  const avc1 = box('avc1', zeros(6), u16(1), zeros(16), u16(width, height), u32(0x480000, 0x480000, 0),
    u16(1), zeros(32), u16(24, 0xffff), box('avcC', avcC));
  const stbl = box('stbl',
    fullBox('stsd', 0, 0, u32(1), avc1),
    fullBox('stts', 0, 0, u32(0)),
    fullBox('stsc', 0, 0, u32(0)),
    fullBox('stsz', 0, 0, u32(0, 0)),
    fullBox('stco', 0, 0, u32(0)));
  const dinf = box('dinf', fullBox('dref', 0, 0, u32(1), fullBox('url ', 0, 1)));
  const minf = box('minf', fullBox('vmhd', 0, 1, zeros(8)), dinf, stbl);
  const trak = box('trak', tkhd, box('mdia', mdhd, hdlr, minf));
  const mvex = box('mvex', fullBox('trex', 0, 0, u32(TRACK_ID, 1, 0, 0, 0)));
  return concat([ftyp, box('moov', mvhd, trak, mvex)]);
}

// moof + mdat holding one sample. decodeTime and duration are in TIMESCALE units.
export function mediaSegment({ sequence, decodeTime, duration, key, data }) {
  const flags = key ? 0x02000000 : 0x01010000; // sync sample / depends on others, non-sync
  const moof = (dataOffset) => box('moof',
    fullBox('mfhd', 0, 0, u32(sequence)),
    box('traf',
      fullBox('tfhd', 0, 0x020000, u32(TRACK_ID)), // default-base-is-moof
      fullBox('tfdt', 1, 0, u64(decodeTime)),
      // data-offset, sample duration, size and flags present
      fullBox('trun', 0, 0x000701, u32(1, dataOffset, duration, data.length, flags))));
  const size = moof(0).length;
  return concat([moof(size + 8), box('mdat', data)]);
}
