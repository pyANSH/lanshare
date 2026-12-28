// SPDX-License-Identifier: MIT

package core

// OutputKind says what a StreamOutput holds.
type OutputKind int

// Output kinds.
const (
	OutputH264 OutputKind = iota
	OutputJPEG
)

// StreamOutput is one encoded picture from a VideoSource.
type StreamOutput struct {
	Kind OutputKind
	Key  bool
	// Timestamp is in microseconds.
	Timestamp uint64
	// Payload is an AVCC (length prefixed) access unit or JPEG bytes. The
	// receiver copies it, so the source may reuse the buffer.
	Payload []byte
	// Config is the avcC record, set on every key frame.
	Config []byte
}

// VideoSource captures and encodes the screen.
type VideoSource interface {
	// Size is the streamed size in pixels.
	Size() (w, h int)
	// SetDemand says which encodings have viewers; with neither, capture stops.
	SetDemand(h264, jpeg bool)
	// RequestKeyFrame asks for the next H.264 picture to be a key frame.
	RequestKeyFrame()
	// SetOutput sets where encoded pictures go.
	SetOutput(func(StreamOutput))
	// Close releases the capture.
	Close()
}
