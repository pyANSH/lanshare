// SPDX-License-Identifier: MIT

// Package capture captures the primary display and encodes it as H.264 and
// JPEG. It is the Windows counterpart of Sources/LANShare/ScreenStreamer.swift.
package capture

import (
	"errors"
	"time"
)

// ErrUnsupported: screen capture is not available on this system.
var ErrUnsupported = errors.New("screen capture is not supported on this system")

// errCaptureLost: the capture must be reopened (display mode change, secure
// desktop, display unplugged).
var errCaptureLost = errors.New("screen capture lost")

// Options configures a source. Zero fields take the defaults.
type Options struct {
	MaxWidth     int           // 1920
	FPS          int           // 30
	JPEGInterval time.Duration // 100 ms
	JPEGQuality  int           // 60
	IdleRepeat   time.Duration // 1 s
	// OnError, when set, is told why capture or encoding stopped working, and
	// nil when it works again. It is called on the capture goroutine.
	OnError func(error)
}

func (o Options) withDefaults() Options {
	if o.MaxWidth <= 0 {
		o.MaxWidth = 1920
	}
	if o.FPS <= 0 {
		o.FPS = 30
	}
	if o.JPEGInterval <= 0 {
		o.JPEGInterval = 100 * time.Millisecond
	}
	if o.JPEGQuality <= 0 {
		o.JPEGQuality = 60
	}
	if o.IdleRepeat <= 0 {
		o.IdleRepeat = time.Second
	}
	return o
}

// Frame is a picture in CPU memory, 4 bytes per pixel.
type Frame struct {
	Pix    []byte
	Stride int
	W, H   int
	BGRA   bool // else RGBA
}

func (f Frame) valid() bool {
	return f.W > 0 && f.H > 0 && f.Stride >= f.W*4 && len(f.Pix) >= (f.H-1)*f.Stride+f.W*4
}

// grabber captures the display. Next returns the latest picture (valid until
// the following call) and whether it differs from the one before.
type grabber interface {
	Next() (f Frame, changed bool, err error)
	Close()
}

type encoderOptions struct {
	w, h     int // even
	fps      int
	kbps     int
	level    int  // H.264 level times ten
	software bool // skip hardware encoders
}

type encoderInfo struct {
	name     string
	hardware bool
}

// encoder compresses NV12 frames into Annex B access units with SPS and PPS
// before every IDR. au is nil when the encoder held the frame back.
type encoder interface {
	encodeFrame(nv12 []byte, at time.Duration, key bool) (au []byte, err error)
	hardware() bool
	close()
}
