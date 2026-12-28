// SPDX-License-Identifier: MIT

package core

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
)

func TestSHA1KnownVectors(t *testing.T) {
	for in, want := range map[string]string{
		"":    "da39a3ee5e6b4b0d3255bfef95601890afd80709",
		"abc": "a9993e364706816aba3e25717850c26c9cd0d89d",
		"abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq": "84983e441c3bd26ebaae4aa1f95129e5e54670f1",
		strings.Repeat("a", 1000):                                  "291e9a6c66994949b57ba5e650361e98fc36b1ba",
	} {
		sum := sha1.Sum([]byte(in))
		equal(t, hex.EncodeToString(sum[:]), want)
	}
}

func TestAcceptKeyMatchesRFC6455(t *testing.T) {
	equal(t, AcceptKey("dGhlIHNhbXBsZSBub25jZQ=="), "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=")
}

func hasPrefix(t *testing.T, got []byte, want ...byte) {
	t.Helper()
	if !bytes.HasPrefix(got, want) {
		t.Errorf("prefix %v, want %v", got[:len(want)], want)
	}
}

func TestServerFramesAreUnmaskedWithCorrectLengths(t *testing.T) {
	if !bytes.Equal(EncodeText("Hello"), []byte{0x81, 0x05, 'H', 'e', 'l', 'l', 'o'}) {
		t.Error("small frame")
	}
	medium := EncodeFrame(OpBinary, make([]byte, 300))
	hasPrefix(t, medium, 0x82, 126, 0x01, 0x2C)
	equal(t, len(medium), 304)
	large := EncodeFrame(OpBinary, make([]byte, 70000))
	hasPrefix(t, large, 0x82, 127, 0, 0, 0, 0, 0, 0x01, 0x11, 0x70)
	equal(t, len(large), 70010)
	hasPrefix(t, EncodeFrame(OpBinary, make([]byte, 125)), 0x82, 125)
	hasPrefix(t, EncodeFrame(OpBinary, make([]byte, 65535)), 0x82, 126, 0xFF, 0xFF)
	hasPrefix(t, EncodeFrame(OpBinary, make([]byte, 65536)), 0x82, 127)
}

func decode(t *testing.T, data []byte, requireMask bool) (Frame, int) {
	t.Helper()
	f, n, status := DecodeFrame(data, requireMask, MaxClientPayload)
	equal(t, status, DecodedFrame)
	return f, n
}

func status(data []byte) DecodeStatus {
	_, _, s := DecodeFrame(data, true, MaxClientPayload)
	return s
}

func TestDecodesMaskedClientFrame(t *testing.T) {
	// RFC 6455 section 5.7: masked "Hello".
	wire := []byte{0x81, 0x85, 0x37, 0xfa, 0x21, 0x3d, 0x7f, 0x9f, 0x4d, 0x51, 0x58}
	f, n := decode(t, wire, true)
	equal(t, n, 11)
	equal(t, f.Fin, true)
	equal(t, f.Opcode, OpText)
	equal(t, string(f.Payload), "Hello")
	for _, cut := range []int{1, 6, 10} {
		equal(t, status(wire[:cut]), DecodeIncomplete)
	}
}

func TestRoundTripMasked(t *testing.T) {
	payload := make([]byte, 1000)
	for i := range payload {
		payload[i] = byte(i)
	}
	wire := EncodeMaskedFrame(OpBinary, payload, [4]byte{1, 2, 3, 4})
	equal(t, wire[1]&0x80, byte(0x80))
	f, n := decode(t, append(slices.Clone(wire), 0x81), true)
	equal(t, n, len(wire))
	equal(t, bytes.Equal(f.Payload, payload), true)
}

func TestFragmentsDecodeFrameByFrame(t *testing.T) {
	first := EncodeMaskedFrame(OpText, []byte("ab"), [4]byte{9, 8, 7, 6})
	first[0] &^= 0x80
	f, n := decode(t, append(first, EncodeMaskedFrame(OpContinuation, []byte("cd"), [4]byte{1, 1, 1, 1})...), true)
	equal(t, f.Fin, false)
	equal(t, n, len(first))
}

func TestUnmaskedClientFrameIsProtocolError(t *testing.T) {
	wire := EncodeText("x")
	equal(t, status(wire), DecodeProtocolError)
	f, n := decode(t, wire, false)
	equal(t, n, len(wire))
	equal(t, string(f.Payload), "x")
}

func TestBadFramesAreProtocolErrors(t *testing.T) {
	for what, wire := range map[string][]byte{
		"unknown opcode":  {0x83, 0x80, 0, 0, 0, 0},
		"RSV bit":         {0xC1, 0x80, 0, 0, 0, 0},
		"fragmented ping": {0x09, 0x80, 0, 0, 0, 0},
		"too big":         {0x82, 0xFF, 0, 0, 0, 0, 0x10, 0, 0, 0},
		"huge length":     {0x82, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF},
	} {
		equal(t, status(wire), DecodeProtocolError, what)
	}
}

func TestCloseFrames(t *testing.T) {
	wire := EncodeClose(4001, "session_ended")
	hasPrefix(t, wire, 0x88, 15, 0x0F, 0xA1)
	f, _ := decode(t, wire, false)
	code, reason, _ := f.CloseCode()
	equal(t, code, uint16(4001))
	equal(t, reason, "session_ended")
	code, _, _ = Frame{Opcode: OpClose}.CloseCode()
	equal(t, code, uint16(1005))
	equal(t, len(EncodeClose(1000, strings.Repeat("r", 500))), 2+125)
}

func TestHandshakeValidation(t *testing.T) {
	headers := [][2]string{{"Upgrade", "WebSocket"}, {"Connection", "Upgrade"},
		{"Sec-WebSocket-Version", "13"}, {"Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ=="}}
	key, ok := HandshakeKey(request("GET", "/ws", "", headers...))
	equal(t, ok, true)
	equal(t, key, "dGhlIHNhbXBsZSBub25jZQ==")
	for i, bad := range map[int]string{2: "8", 3: "short", 0: "h2c", 1: "close"} {
		changed := slices.Clone(headers)
		changed[i][1] = bad
		_, ok := HandshakeKey(request("GET", "/ws", "", changed...))
		equal(t, ok, false, bad)
	}
}

func TestControlMessages(t *testing.T) {
	equal(t, Hello(1920, 1080, "avc1.640028"), `{"codec":"avc1.640028","height":1080,"type":"hello","width":1920}`)
	mode := func(s string) StreamMode { m, _ := ParseMode(s); return m }
	equal(t, mode(`{"type":"mode","mode":"jpeg"}`), ModeJPEG)
	equal(t, mode(`{"type":"mode","mode":"h264"}`), ModeH264)
	for _, bad := range []string{`{"type":"mode","mode":"vp9"}`, `{"type":"other"}`, "not json", "null"} {
		_, ok := ParseMode(bad)
		equal(t, ok, false, bad)
	}
}

func TestFrameHeaderLayout(t *testing.T) {
	for _, typ := range []FrameType{FrameConfig, FrameKey, FrameDelta, FrameJPEG} {
		data := EncodeFrameHeader(typ, 0x0102030405060708, []byte{0xAA, 0xBB})
		equal(t, bytes.Equal(data, []byte{byte(typ), 1, 2, 3, 4, 5, 6, 7, 8, 0xAA, 0xBB}), true)
		back, ts, payload, ok := DecodeFrameHeader(data)
		equal(t, ok, true)
		equal(t, back, typ)
		equal(t, ts, uint64(0x0102030405060708))
		equal(t, bytes.Equal(payload, []byte{0xAA, 0xBB}), true)
	}
	equal(t, [4]FrameType{FrameConfig, FrameKey, FrameDelta, FrameJPEG}, [4]FrameType{1, 2, 3, 4})
	for _, bad := range [][]byte{{1, 2, 3}, bytes.Repeat([]byte{9}, 9)} {
		_, _, _, ok := DecodeFrameHeader(bad)
		equal(t, ok, false)
	}
}

func TestAVCDecoderConfig(t *testing.T) {
	sps := []byte{0x67, 0x64, 0x00, 0x28, 0xAC, 0xD9}
	pps := []byte{0x68, 0xEB, 0xE3}
	want := []byte{0x01, 0x64, 0x00, 0x28, 0xFF, 0xE1, 0x00, 0x06, 0x67, 0x64, 0x00, 0x28, 0xAC, 0xD9, 0x01, 0x00, 0x03, 0x68, 0xEB, 0xE3}
	if got := BuildAVCConfig([][]byte{sps}, [][]byte{pps}); !bytes.Equal(got, want) {
		t.Errorf("avcC %x", got)
	}
	codec, _ := CodecStringFromSPS(sps)
	equal(t, codec, "avc1.640028")
	equal(t, BuildAVCConfig(nil, [][]byte{pps}) == nil, true)
	equal(t, BuildAVCConfig([][]byte{sps}, nil) == nil, true)
}

func TestStreamGeometry(t *testing.T) {
	size := func(w, h int) [2]int { a, b := TargetSize(w, h); return [2]int{a, b} }
	equal(t, size(3024, 1964), [2]int{1920, 1246})
	equal(t, size(1920, 1080), [2]int{1920, 1080})
	equal(t, size(1441, 901), [2]int{1440, 900})
	equal(t, size(5120, 2880), [2]int{1920, 1080})
	equal(t, size(0, 100), [2]int{2, 2})
	equal(t, CodecString(1920, 1080), "avc1.640028")
	equal(t, CodecString(1920, 1200), "avc1.640032")
}

// types drains q: the frame type of each binary message, 0 for control.
func types(t *testing.T, q *ViewerQueue) []byte {
	out := []byte{}
	for {
		m, ok := q.PopFirst()
		if !ok {
			return out
		}
		f, _, s := DecodeFrame(m, false, 1<<30)
		equal(t, s, DecodedFrame)
		if f.Opcode == OpBinary {
			out = append(out, f.Payload[0])
		} else {
			out = append(out, 0)
		}
	}
}

func queued(t *testing.T, q *ViewerQueue, want ...byte) {
	t.Helper()
	if got := types(t, q); !bytes.Equal(got, want) {
		t.Errorf("queued %v, want %v", got, want)
	}
}

func TestWaitsForKeyFrameAndSendsConfigFirst(t *testing.T) {
	q := NewViewerQueue()
	cfg := []byte{1, 2, 3}
	equal(t, q.OfferH264(false, 1, []byte{9}, cfg), false)
	equal(t, q.Len(), 0, "deltas before the first key frame are useless")
	q.OfferH264(true, 2, []byte{9}, cfg)
	q.OfferH264(false, 3, []byte{9}, cfg)
	q.OfferH264(true, 4, []byte{9}, cfg)
	queued(t, q, 1, 2, 3, 2) // config only once while unchanged
	q.OfferH264(true, 5, []byte{9}, []byte{4})
	queued(t, q, 1, 2) // new config is sent again
}

func TestKeyFrameWithoutAnyConfigIsNotSent(t *testing.T) {
	q := NewViewerQueue()
	equal(t, q.OfferH264(true, 1, []byte{9}, nil), true)
	equal(t, q.Len(), 0)
	equal(t, q.WaitingForKey(), true)
}

func TestOverflowDropsUntilNextKeyFrame(t *testing.T) {
	q := NewViewerQueue(4)
	cfg := []byte{1}
	q.OfferH264(true, 0, []byte{0}, cfg)
	q.OfferH264(false, 1, []byte{0}, cfg)
	q.OfferH264(false, 2, []byte{0}, cfg)
	equal(t, q.Len(), 4)
	equal(t, q.OfferH264(false, 3, []byte{0}, cfg), true, "asks for a key frame")
	equal(t, q.Len(), 0)
	equal(t, q.WaitingForKey(), true)
	equal(t, q.OfferH264(false, 4, []byte{0}, cfg), false)
	equal(t, q.Len(), 0)
	q.OfferH264(true, 5, []byte{0}, cfg)
	queued(t, q, 1, 2) // dropped config is sent again
}

func TestByteLimitDropsVideo(t *testing.T) {
	q := NewViewerQueue(60, 100)
	q.OfferH264(true, 0, []byte{0}, []byte{1})
	equal(t, q.OfferH264(false, 1, make([]byte, 200), nil), true)
	equal(t, q.Len(), 0)
}

func TestJPEGModeKeepsOnlyNewestImages(t *testing.T) {
	q := NewViewerQueue()
	q.SetMode(ModeJPEG)
	q.OfferH264(true, 0, []byte{0}, []byte{1})
	equal(t, q.Len(), 0, "h264 is not sent to jpeg clients")
	for i := range 5 {
		q.OfferJPEG(uint64(i), []byte{byte(i)})
	}
	equal(t, q.Len(), 2)
	q.PushControl(EncodeText("hi"))
	queued(t, q, 0, 4, 4)
}

func TestModeSwitchBackNeedsKeyFrameAndConfig(t *testing.T) {
	q := NewViewerQueue()
	q.OfferH264(true, 0, []byte{0}, []byte{1})
	q.PopFirst()
	q.PopFirst()
	equal(t, q.SetMode(ModeJPEG), false)
	equal(t, q.SetMode(ModeH264), true)
	equal(t, q.WaitingForKey(), true)
	q.OfferH264(true, 1, []byte{0}, []byte{1})
	queued(t, q, 1, 2)
}
