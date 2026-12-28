// SPDX-License-Identifier: MIT

package core

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"strings"
)

const webSocketGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// MaxClientPayload is the largest client frame accepted.
const MaxClientPayload = 64 * 1024

// Opcode is a WebSocket frame type (RFC 6455).
type Opcode byte

// Opcodes.
const (
	OpContinuation Opcode = 0x0
	OpText         Opcode = 0x1
	OpBinary       Opcode = 0x2
	OpClose        Opcode = 0x8
	OpPing         Opcode = 0x9
	OpPong         Opcode = 0xA
)

// Frame is one decoded frame.
type Frame struct {
	Fin     bool
	Opcode  Opcode
	Payload []byte
}

// CloseCode returns the code and reason of a close frame (1005 when none given).
func (f Frame) CloseCode() (code uint16, reason string, ok bool) {
	if f.Opcode != OpClose {
		return 0, "", false
	}
	if len(f.Payload) < 2 {
		return 1005, "", true
	}
	return binary.BigEndian.Uint16(f.Payload), string(f.Payload[2:]), true
}

// DecodeStatus says what DecodeFrame found.
type DecodeStatus int

// Results of DecodeFrame.
const (
	DecodedFrame DecodeStatus = iota
	DecodeIncomplete
	DecodeProtocolError
)

// AcceptKey is Sec-WebSocket-Accept for a client's Sec-WebSocket-Key.
func AcceptKey(clientKey string) string {
	digest := sha1.Sum([]byte(strings.Trim(clientKey, " \t") + webSocketGUID))
	return base64.StdEncoding.EncodeToString(digest[:])
}

// HandshakeKey validates the upgrade headers and returns the client key.
func HandshakeKey(req Request) (string, bool) {
	upgrade, _ := req.Header("Upgrade")
	connection, _ := req.Header("Connection")
	version, _ := req.Header("Sec-WebSocket-Version")
	key, _ := req.Header("Sec-WebSocket-Key")
	if req.Method != "GET" || !strings.EqualFold(upgrade, "websocket") || version != "13" {
		return "", false
	}
	hasUpgrade := false
	for _, token := range strings.Split(connection, ",") {
		if strings.EqualFold(strings.Trim(token, " \t"), "upgrade") {
			hasUpgrade = true
		}
	}
	raw, err := base64.StdEncoding.DecodeString(key)
	if !hasUpgrade || err != nil || len(raw) != 16 {
		return "", false
	}
	return key, true
}

// HandshakeResponse is the 101 answer.
func HandshakeResponse(key string) Response {
	return Response{Status: 101, Headers: [][2]string{
		{"Upgrade", "websocket"},
		{"Connection", "Upgrade"},
		{"Sec-WebSocket-Accept", AcceptKey(key)},
	}}
}

// EncodeFrame encodes one final, unmasked (server) frame.
func EncodeFrame(opcode Opcode, payload []byte) []byte {
	n := len(payload)
	out := make([]byte, 2, 10+n)
	out[0] = 0x80 | byte(opcode)
	switch {
	case n < 126:
		out[1] = byte(n)
	case n <= 0xFFFF:
		out[1] = 126
		out = binary.BigEndian.AppendUint16(out, uint16(n))
	default:
		out[1] = 127
		out = binary.BigEndian.AppendUint64(out, uint64(n))
	}
	return append(out, payload...)
}

// EncodeMaskedFrame encodes a client frame (used by tests).
func EncodeMaskedFrame(opcode Opcode, payload []byte, mask [4]byte) []byte {
	out := EncodeFrame(opcode, payload)
	start := len(out) - len(payload)
	masked := append(append([]byte{}, out[:start]...), mask[:]...)
	masked[1] |= 0x80
	for i, b := range payload {
		masked = append(masked, b^mask[i&3])
	}
	return masked
}

// EncodeText encodes a text frame.
func EncodeText(text string) []byte { return EncodeFrame(OpText, []byte(text)) }

// EncodeClose encodes a close frame.
func EncodeClose(code uint16, reason string) []byte {
	payload := binary.BigEndian.AppendUint16(nil, code)
	return EncodeFrame(OpClose, append(payload, reason[:min(len(reason), 123)]...))
}

// DecodeFrame decodes the first frame in data. The server side passes
// requireMask true: unmasked client frames are a protocol error. Fragments are
// returned frame by frame (Fin false, then OpContinuation).
func DecodeFrame(data []byte, requireMask bool, maxPayload int) (frame Frame, consumed int, status DecodeStatus) {
	if len(data) < 2 {
		return Frame{}, 0, DecodeIncomplete
	}
	fin := data[0]&0x80 != 0
	if data[0]&0x70 != 0 { // no extensions negotiated
		return Frame{}, 0, DecodeProtocolError
	}
	opcode := Opcode(data[0] & 0x0F)
	switch opcode {
	case OpContinuation, OpText, OpBinary, OpClose, OpPing, OpPong:
	default:
		return Frame{}, 0, DecodeProtocolError
	}
	masked := data[1]&0x80 != 0
	if requireMask && !masked {
		return Frame{}, 0, DecodeProtocolError
	}
	length := uint64(data[1] & 0x7F)
	offset := 2
	switch length {
	case 126:
		if len(data) < 4 {
			return Frame{}, 0, DecodeIncomplete
		}
		length, offset = uint64(binary.BigEndian.Uint16(data[2:])), 4
	case 127:
		if len(data) < 10 {
			return Frame{}, 0, DecodeIncomplete
		}
		length, offset = binary.BigEndian.Uint64(data[2:]), 10
	}
	if opcode&0x8 != 0 && (length > 125 || !fin) {
		return Frame{}, 0, DecodeProtocolError
	}
	if length > uint64(maxPayload) {
		return Frame{}, 0, DecodeProtocolError
	}
	var mask []byte
	if masked {
		if len(data) < offset+4 {
			return Frame{}, 0, DecodeIncomplete
		}
		mask = data[offset : offset+4]
		offset += 4
	}
	if uint64(len(data)-offset) < length {
		return Frame{}, 0, DecodeIncomplete
	}
	n := int(length)
	payload := append([]byte{}, data[offset:offset+n]...)
	if masked {
		for i := range payload {
			payload[i] ^= mask[i&3]
		}
	}
	return Frame{Fin: fin, Opcode: opcode, Payload: payload}, offset + n, DecodedFrame
}
