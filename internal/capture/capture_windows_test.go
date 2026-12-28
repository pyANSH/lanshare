// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"lanshare/internal/core"
)

// These need an interactive desktop and, for video, a Media Foundation H.264
// encoder; they skip where there is none. CAPTURE_DUMP=<dir> keeps the output.

func needDesktop(t *testing.T) monitor {
	t.Helper()
	setDPIAware()
	m, err := primaryMonitor()
	if err != nil {
		t.Skip(err)
	}
	g, err := openGDI()
	if err != nil {
		t.Skip("no desktop: ", err)
	}
	defer g.Close()
	if _, _, err := g.Next(); err != nil {
		t.Skip("no desktop: ", err)
	}
	return m
}

func dump(t *testing.T, name string, b []byte) {
	if dir := os.Getenv("CAPTURE_DUMP"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Error(err)
		}
	}
}

func TestBackends(t *testing.T) {
	m := needDesktop(t)
	for name, open := range map[string]func() (grabber, error){"dxgi": openDXGI, "gdi": openGDIGrabber} {
		t.Run(name, func(t *testing.T) {
			g, err := open()
			if err != nil {
				t.Skip(err)
			}
			defer g.Close()
			var f Frame
			for i := 0; i < 20 && f.W == 0; i++ {
				if f, _, err = g.Next(); err != nil {
					t.Skip(err)
				}
			}
			if name == "dxgi" && f.W == 0 {
				t.Skip("duplication gives no picture (display off?)")
			}
			if f.W != m.w || f.H != m.h || !f.valid() {
				t.Fatalf("frame %dx%d, monitor %+v", f.W, f.H, m)
			}
			img := image.NewRGBA(image.Rect(0, 0, f.W, f.H))
			scaleRGBA(img, f)
			var b bytes.Buffer
			if err := jpeg.Encode(&b, img, nil); err != nil {
				t.Fatal(err)
			}
			dump(t, name+".jpg", b.Bytes())
		})
	}
}

func TestPointerIsDrawn(t *testing.T) {
	m := needDesktop(t)
	s := currentPointer(m)
	if s.handle == 0 {
		t.Skip("no pointer shown")
	}
	// On black and on white at least one must differ (any pointer shape).
	changed := 0
	var p pointerPainter
	defer p.close()
	for _, v := range []byte{0, 255} {
		f := solidFrame(300, 200, v, v, v, true)
		before := bytes.Clone(f.Pix)
		p.draw(f, pointerState{s.handle, 100, 80})
		if !bytes.Equal(before, f.Pix) {
			changed++
		}
		// Clipped at the edges without going out of bounds.
		p.draw(f, pointerState{s.handle, 0, 0})
		p.draw(f, pointerState{s.handle, 299, 199})
	}
	if changed == 0 {
		t.Fatal("pointer not drawn")
	}
}

func TestEncoders(t *testing.T) {
	for name, software := range map[string]bool{"default": false, "software": true} {
		t.Run(name, func(t *testing.T) {
			e, err := openH264(encoderOptions{w: 1280, h: 720, fps: 30, kbps: 4000, level: 40, software: software})
			if err != nil {
				t.Skip("no encoder: ", err)
			}
			defer e.close()
			t.Logf("%s hardware=%v %v", e.info.name, e.info.hardware, e.notes)
			if software && e.hardware() {
				t.Fatal("asked for software")
			}
			nv12 := BGRAToNV12(nil, solidFrame(1280, 720, 200, 40, 40, true), 1280, 720)
			var stream []byte
			keys := 0
			for i := range 10 {
				au, err := e.encodeFrame(nv12, time.Duration(i)*time.Second/30, i == 0 || i == 5)
				if err != nil {
					t.Fatal(err)
				}
				if IsKeyAU(au) {
					keys++
					_, sps, pps := annexBToAVCC(au)
					if core.BuildAVCConfig(sps, pps) == nil {
						t.Fatal("key frame without SPS/PPS")
					}
					t.Logf("SPS % x", sps[0])
				}
				stream = append(stream, au...)
			}
			if keys != 2 {
				t.Fatalf("%d key frames, want 2 (first and forced)", keys)
			}
			dump(t, name+".h264", stream)
		})
	}
}

func TestOpenStreams(t *testing.T) {
	needDesktop(t)
	var fail error
	src, err := Open(Options{OnError: func(err error) {
		if err != nil {
			fail = err
		}
	}})
	if err != nil {
		t.Skip(err)
	}
	out := make(chan core.StreamOutput, 256)
	src.SetOutput(func(o core.StreamOutput) {
		select {
		case out <- o:
		default:
		}
	})
	w, h := src.Size()
	if w <= 0 || h <= 0 || w%2 != 0 || h%2 != 0 || w > 1920 {
		t.Fatalf("size %dx%d", w, h)
	}
	src.SetDemand(true, true)
	src.RequestKeyFrame()
	var video, pictures, keys int
	var annex, last []byte
	deadline := time.After(4 * time.Second)
collect:
	for {
		select {
		case o := <-out:
			if o.Kind == core.OutputJPEG {
				pictures++
				last = o.Payload
				continue
			}
			if video == 0 && (!o.Key || len(o.Config) < 7) {
				t.Fatal("stream does not start with a key frame and config")
			}
			video++
			if o.Key {
				keys++
				_, sps, pps := annexBToAVCC(seqHeaderAnnexB(o.Config))
				if len(sps) != 1 || len(pps) != 1 {
					t.Fatalf("config % x", o.Config)
				}
				annex = append(annex, seqHeaderAnnexB(o.Config)...)
			}
			b := avccToAnnexB(nil, o.Payload)
			if b == nil {
				t.Fatal("payload is not AVCC")
			}
			annex = append(annex, b...)
		case <-deadline:
			break collect
		}
	}
	// Close waits for the capture goroutine, so fail is safe to read after it.
	src.Close()
	t.Logf("%dx%d: %d video (%d key), %d jpeg, error %v", w, h, video, keys, pictures, fail)
	if pictures < 3 || pictures > 45 {
		t.Fatalf("%d jpeg in 4 s (error %v)", pictures, fail)
	}
	img, err := jpeg.Decode(bytes.NewReader(last))
	if err != nil || img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatalf("jpeg: %v", err)
	}
	dump(t, "stream.jpg", last)
	if video == 0 {
		t.Skip("no H.264 encoder: ", fail)
	}
	if video < 3 || video > 125 || keys < 2 {
		t.Fatalf("%d video, %d key frames in 4 s", video, keys)
	}
	dump(t, "stream.h264", annex)
}

// movingGrabber is a 1080p picture that changes on every call.
type movingGrabber struct {
	f Frame
	n int
}

func (g *movingGrabber) Next() (Frame, bool, error) {
	g.n++
	row := g.f.Pix[(g.n*8%g.f.H)*g.f.Stride:]
	for i := range g.f.W * 4 {
		row[i] = 255
	}
	return g.f, true, nil
}

func (g *movingGrabber) Close() {}

// A screen that keeps changing is encoded near 30 fps at 1080p, without a
// desktop.
func TestSustainedEncoding(t *testing.T) {
	for name, software := range map[string]bool{"default": false, "software": true} {
		t.Run(name, func(t *testing.T) {
			probe, err := openH264(encoderOptions{w: 1920, h: 1080, software: software})
			if err != nil {
				t.Skip("no encoder: ", err)
			}
			probe.close()
			var fail error
			s := newSource(Options{OnError: func(err error) { fail = err }}, backend{
				open: func() (grabber, error) {
					return &movingGrabber{f: solidFrame(1920, 1080, 20, 90, 160, true)}, nil
				},
				newEncoder: func(o encoderOptions) (encoder, error) {
					o.software = o.software || software
					return openH264(o)
				},
				size: func() (int, int) { return 1920, 1080 },
			})
			video, pictures := 0, 0
			s.SetOutput(func(o core.StreamOutput) {
				s.mu.Lock()
				defer s.mu.Unlock()
				if o.Kind == core.OutputH264 {
					video++
				} else {
					pictures++
				}
			})
			s.run()
			s.SetDemand(true, true)
			time.Sleep(3 * time.Second)
			s.Close()
			t.Logf("%d video, %d jpeg in 3 s", video, pictures)
			if fail != nil || video < 45 || video > 92 || pictures < 12 || pictures > 31 {
				t.Fatalf("%d video, %d jpeg, error %v", video, pictures, fail)
			}
		})
	}
}
