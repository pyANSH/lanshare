// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"runtime"
	"sync"
	"time"

	"lanshare/internal/core"
)

const (
	keyInterval  = 2 * time.Second // a key frame at least this often
	grabRetry    = time.Second
	encoderRetry = 2 * time.Second
	encoderStuck = 30   // frames held back in a row before the encoder is given up
	minBitrate   = 2000 // kbit/s
	bitsPerPixel = 4    // bits per second per pixel
)

type backend struct {
	open       func() (grabber, error)
	newEncoder func(encoderOptions) (encoder, error)
	// size is the display's size, asked while nothing is being captured.
	size func() (w, h int)
}

// source implements core.VideoSource. One goroutine (run) captures and encodes
// H.264; a second encodes JPEG so that it never delays the video.
type source struct {
	opts    Options
	backend backend

	mu       sync.Mutex
	wantH264 bool
	wantJPEG bool
	forceKey bool
	output   func(core.StreamOutput)
	w, h     int // streamed size while capturing, else 0

	wake      chan struct{}
	quit      chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once

	// Owned by the capture goroutine.
	grab        grabber
	grabAt      time.Time // no capture attempt before this
	enc         encoder
	encW, encH  int
	encAt       time.Time
	software    bool
	held        int
	stamps      []uint64
	config      []byte
	nv12        []byte
	start       time.Time
	lastSent    time.Time // last picture handed to the H.264 or JPEG encoder
	lastKey     time.Time
	lastJPEG    time.Time
	jpegPending bool // a change the JPEG viewers have not seen
	hadJPEG     bool
	hadH264     bool
	failure     string
	jpegJobs    chan jpegJob // nil: encode on the capture goroutine
}

type jpegJob struct {
	img    *image.RGBA
	micros uint64
}

func newSource(opts Options, b backend) *source {
	return &source{
		opts:    opts.withDefaults(),
		backend: b,
		wake:    make(chan struct{}, 1),
		quit:    make(chan struct{}),
		start:   time.Now(),
	}
}

func (s *source) run() {
	s.jpegJobs = make(chan jpegJob, 1)
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		for {
			select {
			case job := <-s.jpegJobs:
				s.encodeJPEG(job)
			case <-s.quit:
				return
			}
		}
	}()
	go func() {
		defer s.wg.Done()
		runtime.LockOSThread() // GDI objects belong to their thread
		defer s.stopCapture()
		ticker := time.NewTicker(time.Second / time.Duration(s.opts.FPS))
		defer ticker.Stop()
		for {
			if s.step(time.Now()) {
				select {
				case <-ticker.C:
				case <-s.quit:
					return
				}
				continue
			}
			select {
			case <-s.wake:
			case <-s.quit:
				return
			}
		}
	}()
}

// step captures and encodes at most one picture. It returns false when nobody
// watches.
func (s *source) step(now time.Time) bool {
	s.mu.Lock()
	wantH264, wantJPEG := s.wantH264, s.wantJPEG
	s.mu.Unlock()

	if !wantH264 {
		s.closeEncoder()
		s.software, s.encAt = false, time.Time{}
	}
	if wantJPEG && !s.hadJPEG {
		s.jpegPending = true
	}
	newH264 := wantH264 && !s.hadH264
	s.hadH264, s.hadJPEG = wantH264, wantJPEG
	if !wantH264 && !wantJPEG {
		s.stopCapture()
		return false
	}

	if s.grab == nil {
		if now.Before(s.grabAt) {
			return true
		}
		g, err := s.backend.open()
		if err != nil {
			s.grabAt = now.Add(grabRetry)
			s.report(fmt.Errorf("screen capture failed: %w", err))
			return true
		}
		s.grab = g
	}
	f, changed, err := s.grab.Next()
	if err != nil {
		s.grab.Close()
		s.grab = nil
		s.grabAt = now.Add(grabRetry)
		s.report(fmt.Errorf("screen capture failed: %w", err))
		return true
	}
	if !f.valid() {
		return true
	}
	w, h := core.TargetSize(f.W, f.H, s.opts.MaxWidth)

	s.mu.Lock()
	s.w, s.h = w, h
	force := s.forceKey
	s.forceKey = false
	s.mu.Unlock()

	if changed {
		s.jpegPending = wantJPEG
	}
	idle := now.Sub(s.lastSent) >= s.opts.IdleRepeat
	video := wantH264 && (changed || force || newH264 || idle)
	picture := wantJPEG && (s.jpegPending || idle) && now.Sub(s.lastJPEG) >= s.opts.JPEGInterval

	micros := uint64(now.Sub(s.start).Microseconds()) + 1
	ok := true
	if video {
		ok = s.encodeH264(f, w, h, now, micros, force)
		s.lastSent = now
	} else if force {
		s.requestKey() // keep it for the next video picture
	}
	if picture {
		s.sendJPEG(f, w, h, now, micros)
	}
	// An idle tick says nothing about an encoder that failed.
	if ok && (!wantH264 || s.enc != nil) {
		s.report(nil)
	}
	return true
}

// encodeH264 returns false when the encoder does not work.
func (s *source) encodeH264(f Frame, w, h int, now time.Time, micros uint64, force bool) bool {
	if s.enc != nil && (w != s.encW || h != s.encH) {
		s.closeEncoder()
	}
	if s.enc == nil {
		if now.Before(s.encAt) {
			return false
		}
		enc, err := s.backend.newEncoder(encoderOptions{
			w: w, h: h, fps: s.opts.FPS,
			kbps:     max(minBitrate, w*h*bitsPerPixel/1000),
			level:    core.H264Level(w, h),
			software: s.software,
		})
		if err != nil {
			s.encAt = now.Add(encoderRetry)
			s.report(fmt.Errorf("H.264 encoder: %w", err))
			return false
		}
		s.enc, s.encW, s.encH = enc, w, h
		s.lastKey = time.Time{}
	}
	key := force || s.lastKey.IsZero() || now.Sub(s.lastKey) >= keyInterval
	if key {
		s.lastKey = now
	}
	s.nv12 = BGRAToNV12(s.nv12, f, w, h)
	s.stamps = append(s.stamps, micros)
	au, err := s.enc.encodeFrame(s.nv12, time.Duration(micros)*time.Microsecond, key)
	if err == nil && au == nil {
		if s.held++; s.held >= encoderStuck {
			err = errors.New("no output")
		}
	}
	if err != nil {
		// A hardware encoder that fails is replaced by the software one.
		s.software = s.software || s.enc.hardware()
		s.closeEncoder()
		s.encAt = now.Add(encoderRetry)
		s.report(fmt.Errorf("H.264 encoder: %w", err))
		return false
	}
	if au != nil {
		s.held = 0
		s.deliver(au)
	}
	return true
}

func (s *source) deliver(au []byte) {
	stamp := s.stamps[0]
	s.stamps = s.stamps[1:]
	isKey := IsKeyAU(au)
	payload, sps, pps := annexBToAVCC(au)
	if isKey {
		if config := core.BuildAVCConfig(sps, pps); config != nil {
			s.config = config
		}
	}
	if s.config == nil { // nothing can be decoded yet
		s.lastKey = time.Time{}
		return
	}
	if len(payload) == 0 {
		return
	}
	out := core.StreamOutput{Kind: core.OutputH264, Key: isKey, Timestamp: stamp, Payload: payload}
	if isKey {
		out.Config = s.config
	}
	s.emit(out)
}

func (s *source) sendJPEG(f Frame, w, h int, now time.Time, micros uint64) {
	if s.jpegJobs != nil && len(s.jpegJobs) > 0 {
		return // still busy: jpegPending stays set
	}
	job := jpegJob{img: image.NewRGBA(image.Rect(0, 0, w, h)), micros: micros}
	scaleRGBA(job.img, f)
	s.lastJPEG, s.lastSent, s.jpegPending = now, now, false
	if s.jpegJobs == nil {
		s.encodeJPEG(job)
		return
	}
	s.jpegJobs <- job // room: this goroutine is the only sender
}

func (s *source) encodeJPEG(job jpegJob) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, job.img, &jpeg.Options{Quality: s.opts.JPEGQuality}); err != nil {
		return
	}
	s.emit(core.StreamOutput{Kind: core.OutputJPEG, Timestamp: job.micros, Payload: b.Bytes()})
}

func (s *source) emit(out core.StreamOutput) {
	s.mu.Lock()
	output := s.output
	s.mu.Unlock()
	if output != nil {
		output(out)
	}
}

func (s *source) report(err error) {
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text == s.failure {
		return
	}
	s.failure = text
	if s.opts.OnError != nil {
		s.opts.OnError(err)
	}
}

func (s *source) closeEncoder() {
	if s.enc != nil {
		s.enc.close()
		s.enc = nil
	}
	s.encW, s.encH, s.held = 0, 0, 0
	s.stamps, s.config = nil, nil
}

func (s *source) stopCapture() {
	s.closeEncoder()
	if s.grab != nil {
		s.grab.Close()
		s.grab = nil
	}
	s.grabAt, s.lastSent, s.jpegPending = time.Time{}, time.Time{}, false
	s.mu.Lock()
	s.w, s.h = 0, 0
	s.mu.Unlock()
}

// Size is the streamed size: of the running capture, else from the display.
func (s *source) Size() (int, int) {
	s.mu.Lock()
	w, h := s.w, s.h
	s.mu.Unlock()
	if w == 0 || h == 0 {
		dw, dh := s.backend.size()
		return core.TargetSize(dw, dh, s.opts.MaxWidth)
	}
	return w, h
}

// SetDemand never blocks.
func (s *source) SetDemand(h264, jpeg bool) {
	s.mu.Lock()
	s.wantH264, s.wantJPEG = h264, jpeg
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *source) requestKey() {
	s.mu.Lock()
	s.forceKey = true
	s.mu.Unlock()
}

// RequestKeyFrame asks for the next H.264 picture to be a key frame.
func (s *source) RequestKeyFrame() { s.requestKey() }

// SetOutput sets where encoded pictures go.
func (s *source) SetOutput(f func(core.StreamOutput)) {
	s.mu.Lock()
	s.output = f
	s.mu.Unlock()
}

// Close stops capturing and waits for the goroutines. Do not call it from the
// output function.
func (s *source) Close() {
	s.closeOnce.Do(func() { close(s.quit) })
	s.wg.Wait()
}
