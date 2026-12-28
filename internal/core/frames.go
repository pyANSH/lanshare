// SPDX-License-Identifier: MIT

package core

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
)

// FrameType is byte 0 of a binary video message. Bytes 1-8 are the timestamp in
// microseconds (big-endian), then the payload.
type FrameType byte

// Frame types.
const (
	FrameConfig FrameType = 1 // H.264 decoder configuration (avcC record)
	FrameKey    FrameType = 2 // H.264 key frame, AVCC
	FrameDelta  FrameType = 3 // H.264 delta frame, AVCC
	FrameJPEG   FrameType = 4 // JPEG image
)

// FrameHeaderSize is the length of the type and timestamp.
const FrameHeaderSize = 9

// EncodeFrameHeader returns the 9 byte header followed by payload.
func EncodeFrameHeader(t FrameType, timestamp uint64, payload []byte) []byte {
	out := make([]byte, 1, FrameHeaderSize+len(payload))
	out[0] = byte(t)
	out = binary.BigEndian.AppendUint64(out, timestamp)
	return append(out, payload...)
}

// DecodeFrameHeader splits a binary video message.
func DecodeFrameHeader(data []byte) (t FrameType, timestamp uint64, payload []byte, ok bool) {
	if len(data) < FrameHeaderSize || data[0] < byte(FrameConfig) || data[0] > byte(FrameJPEG) {
		return 0, 0, nil, false
	}
	return FrameType(data[0]), binary.BigEndian.Uint64(data[1:]), data[FrameHeaderSize:], true
}

// BuildAVCConfig builds the avcC record (ISO/IEC 14496-15) from SPS and PPS NAL
// units without start codes, for 4 byte NAL lengths. nil when they are unusable.
func BuildAVCConfig(sps, pps [][]byte) []byte {
	if len(sps) == 0 || len(sps[0]) < 4 || len(pps) == 0 || len(sps) > 31 || len(pps) > 255 {
		return nil
	}
	s := sps[0]
	out := []byte{1, s[1], s[2], s[3], 0xFF, 0xE0 | byte(len(sps))}
	for _, unit := range sps {
		out = binary.BigEndian.AppendUint16(out, uint16(len(unit)))
		out = append(out, unit...)
	}
	out = append(out, byte(len(pps)))
	for _, unit := range pps {
		out = binary.BigEndian.AppendUint16(out, uint16(len(unit)))
		out = append(out, unit...)
	}
	return out
}

// CodecStringFromSPS is "avc1.PPCCLL" from an SPS NAL unit.
func CodecStringFromSPS(sps []byte) (string, bool) {
	if len(sps) < 4 {
		return "", false
	}
	return fmt.Sprintf("avc1.%02x%02x%02x", sps[1], sps[2], sps[3]), true
}

// MaxStreamWidth is the default width limit of the stream.
const MaxStreamWidth = 1920

// TargetSize scales to at most maxWidth (default 1920) pixels wide, keeping the
// aspect ratio, with even sides.
func TargetSize(w, h int, maxWidth ...int) (int, int) {
	limit := MaxStreamWidth
	if len(maxWidth) > 0 {
		limit = maxWidth[0]
	}
	if w <= 0 || h <= 0 {
		return 2, 2
	}
	if w > limit {
		h = int(math.Round(float64(h) * float64(limit) / float64(w)))
		w = limit
	}
	return max(2, w&^1), max(2, h&^1)
}

// H264Level is the High profile level for the size at 30 fps: 4.0 up to 8192
// macroblocks (1080p), 5.0 above it.
func H264Level(w, h int) int {
	if ((w+15)/16)*((h+15)/16) <= 8192 {
		return 40
	}
	return 50
}

// CodecString is the codec named in the hello message.
func CodecString(w, h int) string { return fmt.Sprintf("avc1.6400%02x", H264Level(w, h)) }

// Hello is the first text message on the WebSocket.
func Hello(w, h int, codec string) string {
	data, _ := json.Marshal(map[string]any{"type": "hello", "width": w, "height": h, "codec": codec})
	return string(data)
}

// StreamMode is what a viewer asks to receive.
type StreamMode string

// Stream modes.
const (
	ModeH264 StreamMode = "h264"
	ModeJPEG StreamMode = "jpeg"
)

// ParseMode parses {"type":"mode","mode":"h264"|"jpeg"}.
func ParseMode(text string) (StreamMode, bool) {
	var object map[string]any
	if json.Unmarshal([]byte(text), &object) != nil || object["type"] != "mode" {
		return "", false
	}
	mode, _ := object["mode"].(string)
	if m := StreamMode(mode); m == ModeH264 || m == ModeJPEG {
		return m, true
	}
	return "", false
}
