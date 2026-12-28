// SPDX-License-Identifier: MIT

package core

import (
	"bytes"
	"slices"
)

// Default bounds of a ViewerQueue.
const (
	MaxMessages = 60
	MaxBytes    = 8 * 1024 * 1024
)

// ViewerQueue holds the outgoing WebSocket messages of one viewer, bounded so a
// slow client can never make the sender buffer without limit. It is not safe
// for concurrent use.
//
// H.264: deltas are only useful after their key frame. When the queue overflows
// it is emptied and deltas are skipped until the next key frame (the caller
// should then ask the encoder for one). The avcC config is sent in front of a
// key frame whenever this client has not seen it yet. JPEG: only the newest
// images are kept.
type ViewerQueue struct {
	mode          StreamMode
	waitingForKey bool
	maxMessages   int
	maxBytes      int
	messages      [][]byte
	queuedBytes   int
	sentConfig    []byte
}

// NewViewerQueue has the default bounds, or maxMessages (and maxBytes).
func NewViewerQueue(bounds ...int) *ViewerQueue {
	q := &ViewerQueue{mode: ModeH264, waitingForKey: true, maxMessages: MaxMessages, maxBytes: MaxBytes}
	if len(bounds) > 0 {
		q.maxMessages = bounds[0]
	}
	if len(bounds) > 1 {
		q.maxBytes = bounds[1]
	}
	return q
}

// Mode is what the viewer asked for (H.264 until it says otherwise).
func (q *ViewerQueue) Mode() StreamMode { return q.mode }

// WaitingForKey reports that deltas are being skipped.
func (q *ViewerQueue) WaitingForKey() bool { return q.waitingForKey }

// Len is the number of queued messages.
func (q *ViewerQueue) Len() int { return len(q.messages) }

// SetMode switches mode and reports whether a key frame is needed.
func (q *ViewerQueue) SetMode(mode StreamMode) bool {
	if mode == q.mode {
		return false
	}
	q.mode = mode
	q.dropVideo()
	q.waitingForKey = true
	q.sentConfig = nil
	return mode == ModeH264
}

// PushControl queues a control or text message in front of pending video.
func (q *ViewerQueue) PushControl(message []byte) {
	q.messages = slices.Insert(q.messages, 0, message)
	q.queuedBytes += len(message)
}

// OfferH264 offers an access unit. It reports that the caller should force a
// key frame (this client is waiting for one or just overflowed).
func (q *ViewerQueue) OfferH264(isKey bool, timestamp uint64, payload, config []byte) bool {
	if q.mode != ModeH264 || (!isKey && q.waitingForKey) {
		return false
	}
	if isKey {
		unsent := func() bool { return config != nil && (q.sentConfig == nil || !bytes.Equal(config, q.sentConfig)) }
		needed := len(payload) + FrameHeaderSize + 14
		if unsent() {
			needed += len(config) + FrameHeaderSize + 14
		}
		if len(q.messages)+2 > q.maxMessages || q.queuedBytes+needed > q.maxBytes {
			q.dropVideo()
		}
		if unsent() {
			q.append(EncodeFrame(OpBinary, EncodeFrameHeader(FrameConfig, timestamp, config)))
			q.sentConfig = append([]byte{}, config...)
		}
		if q.sentConfig == nil {
			// Cannot decode a key frame without ever having had a config.
			q.waitingForKey = true
			return true
		}
		q.append(EncodeFrame(OpBinary, EncodeFrameHeader(FrameKey, timestamp, payload)))
		q.waitingForKey = false
		return false
	}
	frame := EncodeFrame(OpBinary, EncodeFrameHeader(FrameDelta, timestamp, payload))
	if len(q.messages)+1 > q.maxMessages || q.queuedBytes+len(frame) > q.maxBytes {
		q.dropVideo()
		q.waitingForKey = true
		return true
	}
	q.append(frame)
	return false
}

// OfferJPEG offers an image; older queued images are dropped if the client lags.
func (q *ViewerQueue) OfferJPEG(timestamp uint64, payload []byte) {
	if q.mode != ModeJPEG {
		return
	}
	frame := EncodeFrame(OpBinary, EncodeFrameHeader(FrameJPEG, timestamp, payload))
	// Keep at most one waiting image besides the new one.
	for n := q.videoCount(); n >= 2 || (q.queuedBytes+len(frame) > q.maxBytes && n > 0); n = q.videoCount() {
		q.removeOldestVideo()
	}
	q.append(frame)
}

// PopFirst takes the next message to send.
func (q *ViewerQueue) PopFirst() ([]byte, bool) {
	if len(q.messages) == 0 {
		return nil, false
	}
	first := q.messages[0]
	q.messages = slices.Delete(q.messages, 0, 1)
	q.queuedBytes -= len(first)
	return first, true
}

func (q *ViewerQueue) append(message []byte) {
	q.messages = append(q.messages, message)
	q.queuedBytes += len(message)
}

func isVideo(message []byte) bool { return len(message) > 0 && Opcode(message[0]&0x0F) == OpBinary }

func (q *ViewerQueue) videoCount() int {
	n := 0
	for _, m := range q.messages {
		if isVideo(m) {
			n++
		}
	}
	return n
}

func (q *ViewerQueue) removeOldestVideo() {
	if i := slices.IndexFunc(q.messages, isVideo); i >= 0 {
		q.queuedBytes -= len(q.messages[i])
		q.messages = slices.Delete(q.messages, i, i+1)
	}
}

func (q *ViewerQueue) dropVideo() {
	q.messages = slices.DeleteFunc(q.messages, isVideo)
	q.queuedBytes = 0
	for _, m := range q.messages {
		q.queuedBytes += len(m)
	}
	// A dropped config may never have reached the browser: send it again in
	// front of the next key frame.
	q.sentConfig = nil
}
