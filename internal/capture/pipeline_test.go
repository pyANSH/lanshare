// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"testing"
	"time"

	"lanshare/internal/core"
)

type fakeGrabber struct {
	w, h    int
	changed bool
	err     error
	closed  bool
}

func (g *fakeGrabber) Next() (Frame, bool, error) {
	if g.err != nil {
		return Frame{}, false, g.err
	}
	if g.w == 0 {
		return Frame{}, false, nil
	}
	changed := g.changed
	g.changed = false
	return solidFrame(g.w, g.h, 255, 0, 0, true), changed, nil
}

func (g *fakeGrabber) Close() { g.closed = true }

type fakeEncoder struct {
	opts   encoderOptions
	hw     bool
	err    error
	hold   bool
	keys   []bool
	closed bool
}

func (e *fakeEncoder) encodeFrame(nv12 []byte, at time.Duration, key bool) ([]byte, error) {
	if e.err != nil || e.hold {
		return nil, e.err
	}
	if len(nv12) != e.opts.w*e.opts.h*3/2 {
		return nil, errors.New("bad frame size")
	}
	e.keys = append(e.keys, key)
	aud := []byte{0x09, 0x10}
	if key {
		return annexB(true, aud, testSPS, testPPS, testIDR), nil
	}
	return annexB(true, aud, testP), nil
}
func (e *fakeEncoder) hardware() bool { return e.hw }
func (e *fakeEncoder) close()         { e.closed = true }

type rig struct {
	s        *source
	grab     *fakeGrabber
	encoders []*fakeEncoder
	out      []core.StreamOutput
	errs     []error
	now      time.Time
	opens    int
	openErr  error
	encErr   error
}

func newRig() *rig {
	r := &rig{grab: &fakeGrabber{w: 64, h: 32, changed: true}}
	r.s = newSource(Options{OnError: func(err error) { r.errs = append(r.errs, err) }}, backend{
		open: func() (grabber, error) {
			r.opens++
			if r.openErr != nil {
				return nil, r.openErr
			}
			return r.grab, nil
		},
		newEncoder: func(o encoderOptions) (encoder, error) {
			if r.encErr != nil {
				return nil, r.encErr
			}
			e := &fakeEncoder{opts: o, hw: !o.software}
			r.encoders = append(r.encoders, e)
			return e, nil
		},
		size: func() (int, int) { return 3840, 2160 },
	})
	r.s.SetOutput(func(o core.StreamOutput) { r.out = append(r.out, o) })
	r.now = r.s.start.Add(time.Second)
	return r
}

// step advances the clock by d, runs one step and returns what it sent.
func (r *rig) step(d time.Duration) (video, pictures []core.StreamOutput) {
	r.now = r.now.Add(d)
	r.out = nil
	r.s.step(r.now)
	for _, o := range r.out {
		if o.Kind == core.OutputH264 {
			video = append(video, o)
		} else {
			pictures = append(pictures, o)
		}
	}
	return video, pictures
}

const tick = time.Second / 30

func TestNoCaptureWithoutDemand(t *testing.T) {
	r := newRig()
	if r.s.step(r.now) || r.opens != 0 {
		t.Fatal("captured without demand")
	}
	if w, h := r.s.Size(); w != 1920 || h != 1080 {
		t.Fatalf("size %dx%d", w, h)
	}
}

func TestH264KeyFramesIdleRepeatAndPayload(t *testing.T) {
	r := newRig()
	r.s.SetDemand(true, false)
	video, pictures := r.step(0)
	if len(video) != 1 || len(pictures) != 0 {
		t.Fatalf("first step: %d video, %d jpeg", len(video), len(pictures))
	}
	first := video[0]
	wantConfig := core.BuildAVCConfig([][]byte{testSPS}, [][]byte{testPPS})
	if !first.Key || !bytes.Equal(first.Config, wantConfig) {
		t.Fatalf("first: key=%v config=%x", first.Key, first.Config)
	}
	if want := append([]byte{0, 0, 0, byte(len(testIDR))}, testIDR...); !bytes.Equal(first.Payload, want) {
		t.Fatalf("payload %x (AUD, SPS and PPS must be stripped)", first.Payload)
	}
	if w, h := r.s.Size(); w != 64 || h != 32 {
		t.Fatalf("size %dx%d", w, h)
	}
	if o := r.encoders[0].opts; o.kbps != minBitrate || o.fps != 30 || o.level != core.H264Level(64, 32) {
		t.Fatalf("encoder options %+v", o)
	}

	// An unchanged screen sends nothing until a second has passed.
	if v, _ := r.step(tick); len(v) != 0 {
		t.Fatal("sent an unchanged frame")
	}
	v, _ := r.step(time.Second)
	if len(v) != 1 || v[0].Key || v[0].Config != nil || v[0].Timestamp <= first.Timestamp {
		t.Fatalf("idle repeat: %+v", v)
	}
	// A change is sent at once; a requested key frame is one.
	r.grab.changed = true
	if v, _ := r.step(tick); len(v) != 1 || v[0].Key {
		t.Fatalf("change: %+v", v)
	}
	r.s.RequestKeyFrame()
	if v, _ := r.step(tick); len(v) != 1 || !v[0].Key || v[0].Config == nil {
		t.Fatalf("requested key: %+v", v)
	}
	// At least every 2 s.
	r.grab.changed = true
	if v, _ := r.step(keyInterval); len(v) != 1 || !v[0].Key {
		t.Fatalf("periodic key: %+v", v)
	}
}

func TestJPEGRateQualityAndTrailingChange(t *testing.T) {
	r := newRig()
	r.s.SetDemand(false, true)
	_, p := r.step(0)
	if len(p) != 1 || len(r.encoders) != 0 {
		t.Fatalf("first: %d jpeg, %d encoders", len(p), len(r.encoders))
	}
	img, err := jpeg.Decode(bytes.NewReader(p[0].Payload))
	if err != nil || img.Bounds() != image.Rect(0, 0, 64, 32) {
		t.Fatalf("jpeg: %v", err)
	}
	if red, g, b, _ := img.At(10, 10).RGBA(); red>>8 < 240 || g>>8 > 15 || b>>8 > 15 {
		t.Fatalf("colour %d %d %d (channels swapped?)", red>>8, g>>8, b>>8)
	}
	// A change 33 ms later waits for the 100 ms interval, then still goes out.
	r.grab.changed = true
	if _, p := r.step(tick); len(p) != 0 {
		t.Fatal("more than 10/s")
	}
	if _, p := r.step(3 * tick); len(p) != 1 {
		t.Fatal("throttled change lost")
	}
	if _, p := r.step(500 * time.Millisecond); len(p) != 0 {
		t.Fatal("sent an unchanged picture")
	}
	if _, p := r.step(600 * time.Millisecond); len(p) != 1 {
		t.Fatal("no idle repeat")
	}
}

func TestSecondKindOfViewerGetsAPictureAtOnce(t *testing.T) {
	r := newRig()
	r.s.SetDemand(true, false)
	r.step(0)
	r.s.SetDemand(true, true)
	if _, p := r.step(tick); len(p) != 1 {
		t.Fatal("new JPEG viewer got nothing")
	}
	r.s.SetDemand(false, true)
	r.step(tick)
	if !r.encoders[0].closed {
		t.Fatal("encoder not closed without H.264 viewers")
	}
	r.s.SetDemand(true, true)
	if v, _ := r.step(tick); len(v) != 1 || !v[0].Key || v[0].Config == nil {
		t.Fatalf("new H.264 viewer: %+v", v)
	}
	r.s.SetDemand(false, false)
	if r.s.step(r.now) || !r.grab.closed || !r.encoders[1].closed {
		t.Fatal("capture kept running without viewers")
	}
}

func TestCaptureErrorsAreReportedAndRetried(t *testing.T) {
	r := newRig()
	r.openErr = errors.New("nope")
	r.s.SetDemand(true, false)
	r.step(0)
	r.step(tick)
	if r.opens != 1 || len(r.errs) != 1 || r.errs[0] == nil {
		t.Fatalf("opens %d errs %v", r.opens, r.errs)
	}
	r.openErr = nil
	if v, _ := r.step(grabRetry); len(v) != 1 {
		t.Fatal("no recovery")
	}
	if len(r.errs) != 2 || r.errs[1] != nil {
		t.Fatalf("errs %v", r.errs)
	}
	r.grab.err = errCaptureLost
	r.step(tick)
	if !r.grab.closed || len(r.errs) != 3 || !errors.Is(r.errs[2], errCaptureLost) {
		t.Fatalf("lost: %v", r.errs)
	}
	r.grab.err, r.grab.changed = nil, true
	if v, _ := r.step(grabRetry); len(v) != 1 || r.opens != 3 {
		t.Fatalf("not reopened: %d", r.opens)
	}
}

func TestResolutionChangeRecreatesEncoder(t *testing.T) {
	r := newRig()
	r.s.SetDemand(true, false)
	r.step(0)
	r.grab.w, r.grab.h, r.grab.changed = 2560, 1440, true
	v, _ := r.step(tick)
	if len(v) != 1 || !v[0].Key || len(r.encoders) != 2 || !r.encoders[0].closed {
		t.Fatalf("v=%d encoders=%d", len(v), len(r.encoders))
	}
	if o := r.encoders[1].opts; o.w != 1920 || o.h != 1080 || o.kbps != 8294 {
		t.Fatalf("options %+v", o)
	}
}

func TestFailingHardwareEncoderFallsBackToSoftware(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		r := newRig()
		r.s.SetDemand(true, false)
		r.step(0)
		steps := 1
		if stuck {
			r.encoders[0].hold, steps = true, encoderStuck
		} else {
			r.encoders[0].err = errors.New("driver reset")
		}
		for range steps {
			r.grab.changed = true
			r.step(tick)
		}
		if !r.encoders[0].closed || len(r.errs) != 1 || r.errs[0] == nil {
			t.Fatalf("stuck=%v: errs %v", stuck, r.errs)
		}
		r.grab.changed = true
		v, _ := r.step(encoderRetry)
		if len(r.encoders) != 2 || !r.encoders[1].opts.software || len(v) != 1 || !v[0].Key {
			t.Fatalf("stuck=%v: no software fallback", stuck)
		}
		if v[0].Timestamp != uint64(r.now.Sub(r.s.start).Microseconds())+1 {
			t.Fatalf("stale timestamp %d", v[0].Timestamp)
		}
	}
}

func TestNoEncoderStillServesJPEG(t *testing.T) {
	r := newRig()
	r.encErr = errors.New("no Media Foundation")
	r.s.SetDemand(true, true)
	v, p := r.step(0)
	if len(v) != 0 || len(p) != 1 || len(r.errs) != 1 {
		t.Fatalf("v=%d p=%d errs=%v", len(v), len(p), r.errs)
	}
	// The error stands until the encoder works; idle ticks do not clear it.
	for range 100 {
		r.step(tick)
	}
	if len(r.errs) != 1 {
		t.Fatalf("errs %v", r.errs)
	}
	r.encErr = nil
	r.grab.changed = true
	if v, _ := r.step(encoderRetry); len(v) != 1 || len(r.errs) != 2 || r.errs[1] != nil {
		t.Fatalf("no recovery: %v", r.errs)
	}
}

func TestRunAndClose(t *testing.T) {
	r := newRig()
	got := make(chan core.OutputKind, 100)
	r.s.SetOutput(func(o core.StreamOutput) {
		select {
		case got <- o.Kind:
		default:
		}
	})
	r.s.run()
	r.s.SetDemand(true, true)
	seen := map[core.OutputKind]bool{}
	for len(seen) < 2 {
		select {
		case k := <-got:
			seen[k] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("only %v", seen)
		}
	}
	r.s.Close()
	r.s.Close()
	if !r.grab.closed || !r.encoders[0].closed {
		t.Fatal("not released")
	}
}

func TestFallbackGrabber(t *testing.T) {
	now := time.Unix(100, 0)
	var primaries []*fakeGrabber
	primaryErr := errors.New("no duplication")
	secondary := &fakeGrabber{w: 8, h: 8}
	next := func() *fakeGrabber { return &fakeGrabber{w: 16, h: 16} }
	g := &fallbackGrabber{
		now: func() time.Time { return now },
		openPrimary: func() (grabber, error) {
			if primaryErr != nil {
				return nil, primaryErr
			}
			p := next()
			primaries = append(primaries, p)
			return p, nil
		},
		openSecondary: func() (grabber, error) {
			*secondary = fakeGrabber{w: 8, h: 8}
			return secondary, nil
		},
	}
	width := func() int {
		f, _, err := g.Next()
		if err != nil {
			t.Fatal(err)
		}
		return f.W
	}
	if width() != 8 {
		t.Fatal("no fallback")
	}
	primaryErr = nil
	if width() != 8 {
		t.Fatal("retried too soon")
	}
	now = now.Add(primaryRetry)
	if width() != 16 || !secondary.closed {
		t.Fatal("primary not taken back")
	}
	// Lost access: recreated within the same call.
	primaries[0].err = errCaptureLost
	if width() != 16 || len(primaries) != 2 || !primaries[0].closed {
		t.Fatal("not recreated")
	}
	// Keeps failing: GDI takes over.
	primaries[1].err = errCaptureLost
	next = func() *fakeGrabber { return &fakeGrabber{err: errCaptureLost} }
	if width() != 8 {
		t.Fatal("no fallback after loss")
	}
	// A duplication without a picture yet is covered by GDI, and kept.
	next = func() *fakeGrabber { return &fakeGrabber{} }
	now = now.Add(primaryRetry)
	n := len(primaries)
	if width() != 8 || width() != 8 || len(primaries) != n+1 {
		t.Fatal("empty picture")
	}
	g.Close()
	if !primaries[n].closed || !secondary.closed {
		t.Fatal("not closed")
	}
}

func TestScaleRGBA(t *testing.T) {
	dst := image.NewRGBA(image.Rect(0, 0, 8, 4))
	for _, size := range [][2]int{{8, 4}, {32, 16}} {
		scaleRGBA(dst, solidFrame(size[0], size[1], 10, 20, 30, true))
		if got := dst.Pix[len(dst.Pix)-4:]; !bytes.Equal(got, []byte{10, 20, 30, 255}) {
			t.Fatalf("%v: %v", size, got)
		}
	}
	scaleRGBA(dst, Frame{W: 8, H: 4, Stride: 32})
	if dst.Pix[0] != 0 {
		t.Fatal("short frame not blank")
	}
}
