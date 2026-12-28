// SPDX-License-Identifier: MIT

package capture

import (
	"image"
	"time"

	"lanshare/internal/core"
)

// Open captures the primary monitor. Capture starts with the first demand.
func Open(o Options) (core.VideoSource, error) {
	setDPIAware()
	m, err := primaryMonitor()
	if err != nil {
		return nil, err
	}
	last := m
	s := newSource(o, backend{
		open: func() (grabber, error) {
			return &fallbackGrabber{openPrimary: openDXGI, openSecondary: openGDIGrabber, now: time.Now}, nil
		},
		newEncoder: func(o encoderOptions) (encoder, error) {
			e, err := openH264(o)
			if err != nil {
				return nil, err
			}
			return e, nil
		},
		size: func() (int, int) {
			if now, err := primaryMonitor(); err == nil {
				return now.w, now.h
			}
			return last.w, last.h
		},
	})
	s.run()
	return s, nil
}

func openGDIGrabber() (grabber, error) {
	g, err := openGDI()
	if err != nil {
		return nil, err
	}
	return g, nil
}

// dxgiGrabber is desktop duplication plus the mouse pointer.
type dxgiGrabber struct {
	m       monitor
	dupl    *ddDuplicator
	pointer pointerPainter
	drawn   pointerState
	buf     []byte // the desktop image with the pointer
}

func openDXGI() (grabber, error) {
	m, err := primaryMonitor()
	if err != nil {
		return nil, err
	}
	d, err := openDuplicator(m)
	if err != nil {
		return nil, err
	}
	return &dxgiGrabber{m: m, dupl: d}, nil
}

func (g *dxgiGrabber) Next() (Frame, bool, error) {
	f, changed, err := g.dupl.Next(image.Rect(0, 0, g.m.w, g.m.h), 0)
	if err != nil {
		return Frame{}, false, err
	}
	if f.W == 0 {
		return Frame{}, false, nil
	}
	pointer := currentPointer(g.m)
	n := f.W * f.H * 4
	changed = changed || pointer != g.drawn || len(g.buf) != n
	out := Frame{Stride: f.W * 4, W: f.W, H: f.H, BGRA: true}
	if changed {
		if len(g.buf) != n {
			g.buf = make([]byte, n)
		}
		for y := range f.H {
			copy(g.buf[y*out.Stride:(y+1)*out.Stride], f.Pix[y*f.Stride:])
		}
		out.Pix = g.buf
		g.pointer.draw(out, pointer)
		g.drawn = pointer
	}
	out.Pix = g.buf
	return out, changed, nil
}

func (g *dxgiGrabber) Close() {
	g.pointer.close()
	g.dupl.Close()
}
