// SPDX-License-Identifier: MIT

package capture

import (
	"bytes"
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The primary monitor, the mouse pointer and the GDI fallback capture.
// Coordinates are physical pixels: the process is made per-monitor DPI aware.

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	procSetDPIAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procMonitorFromPoint       = user32.NewProc("MonitorFromPoint")
	procGetMonitorInfoW        = user32.NewProc("GetMonitorInfoW")
	procGetDC                  = user32.NewProc("GetDC")
	procReleaseDC              = user32.NewProc("ReleaseDC")
	procGetCursorInfo          = user32.NewProc("GetCursorInfo")
	procGetIconInfo            = user32.NewProc("GetIconInfo")
	procDrawIconEx             = user32.NewProc("DrawIconEx")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGdiFlush               = gdi32.NewProc("GdiFlush")
)

const (
	srcCopy          = 0x00CC0020
	cursorShowing    = 0x1
	diNormal         = 0x3
	monitorToPrimary = 1
	cursorMax        = 256 // the largest pointer Windows draws
)

type monitor struct{ x, y, w, h int }

type rect struct{ Left, Top, Right, Bottom int32 }

type monitorInfo struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
}

// setDPIAware makes monitor sizes and the pointer position physical pixels,
// as desktop duplication has them. It fails harmlessly when already set.
func setDPIAware() {
	if procSetDPIAwarenessContext.Find() == nil {
		procSetDPIAwarenessContext.Call(^uintptr(3)) // PER_MONITOR_AWARE_V2
	}
}

func primaryMonitor() (monitor, error) {
	hmon, _, _ := procMonitorFromPoint.Call(0, monitorToPrimary) // POINT{0, 0}
	info := monitorInfo{}
	info.Size = uint32(unsafe.Sizeof(info))
	if ok, _, err := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&info))); ok == 0 {
		return monitor{}, fmt.Errorf("no display: GetMonitorInfo: %w", err)
	}
	r := info.Monitor
	m := monitor{int(r.Left), int(r.Top), int(r.Right - r.Left), int(r.Bottom - r.Top)}
	if m.w <= 0 || m.h <= 0 {
		return monitor{}, errors.New("no display")
	}
	return m, nil
}

// dib is a top-down BGRA bitmap selected into its own memory DC.
type dib struct {
	mem, bmp, old uintptr
	bits          unsafe.Pointer // owned by GDI
	w, h          int
}

type bitmapInfoHeader struct {
	Size                       uint32
	Width, Height              int32
	Planes, BitCount           uint16
	Compression, SizeImage     uint32
	XPelsPerMeter, YPelsPerMtr int32
	ClrUsed, ClrImportant      uint32
}

func newDIB(w, h int) (*dib, error) {
	d := &dib{w: w, h: h}
	d.mem, _, _ = procCreateCompatibleDC.Call(0)
	if d.mem == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	bi := bitmapInfoHeader{Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}
	bi.Size = uint32(unsafe.Sizeof(bi))
	d.bmp, _, _ = procCreateDIBSection.Call(d.mem, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&d.bits)), 0, 0)
	if d.bmp == 0 || d.bits == nil {
		d.close()
		return nil, errors.New("CreateDIBSection failed")
	}
	d.old, _, _ = procSelectObject.Call(d.mem, d.bmp)
	return d, nil
}

func (d *dib) pix() []byte { return unsafe.Slice((*byte)(d.bits), d.w*d.h*4) }

func (d *dib) close() {
	if d.old != 0 {
		procSelectObject.Call(d.mem, d.old)
	}
	if d.bmp != 0 {
		procDeleteObject.Call(d.bmp)
	}
	if d.mem != 0 {
		procDeleteDC.Call(d.mem)
	}
	*d = dib{}
}

// pointerState is what the drawn pointer depends on; x, y are the hotspot
// relative to the monitor.
type pointerState struct {
	handle uintptr
	x, y   int
}

type cursorInfo struct {
	Size, Flags uint32
	Cursor      uintptr
	X, Y        int32
}

type iconInfo struct {
	Icon                 int32
	XHotspot, YHotspot   uint32
	MaskBmp, ColorBitmap uintptr
}

// currentPointer is the zero state when no pointer shows.
func currentPointer(m monitor) pointerState {
	ci := cursorInfo{}
	ci.Size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 || ci.Flags&cursorShowing == 0 || ci.Cursor == 0 {
		return pointerState{}
	}
	return pointerState{ci.Cursor, int(ci.X) - m.x, int(ci.Y) - m.y}
}

// pointerPainter draws the pointer into a BGRA frame: neither duplication nor
// BitBlt captures it.
type pointerPainter struct{ patch *dib }

func (p *pointerPainter) draw(f Frame, s pointerState) {
	if s.handle == 0 || !f.valid() || s.x < 0 || s.y < 0 || s.x >= f.W || s.y >= f.H {
		return
	}
	ii := iconInfo{}
	if r, _, _ := procGetIconInfo.Call(s.handle, uintptr(unsafe.Pointer(&ii))); r == 0 {
		return
	}
	for _, b := range []uintptr{ii.MaskBmp, ii.ColorBitmap} {
		if b != 0 {
			procDeleteObject.Call(b)
		}
	}
	if p.patch == nil {
		d, err := newDIB(cursorMax, cursorMax)
		if err != nil {
			return
		}
		p.patch = d
	}
	// Copy the area under the pointer out, let GDI draw (it handles alpha and
	// inverting pointers), copy it back.
	x0, y0 := s.x-int(ii.XHotspot), s.y-int(ii.YHotspot)
	left, top := max(x0, 0), max(y0, 0)
	right, bottom := min(x0+cursorMax, f.W), min(y0+cursorMax, f.H)
	if left >= right || top >= bottom {
		return
	}
	patch := p.patch.pix()
	row := func(y int) (frame, part []byte) {
		return f.Pix[y*f.Stride+left*4 : y*f.Stride+right*4], patch[((y-y0)*cursorMax+left-x0)*4:]
	}
	procGdiFlush.Call()
	for y := top; y < bottom; y++ {
		frame, part := row(y)
		copy(part, frame)
	}
	procDrawIconEx.Call(p.patch.mem, 0, 0, s.handle, 0, 0, 0, 0, diNormal) // 0×0: the pointer's own size
	procGdiFlush.Call()
	for y := top; y < bottom; y++ {
		frame, part := row(y)
		copy(frame, part)
	}
}

func (p *pointerPainter) close() {
	if p.patch != nil {
		p.patch.close()
		p.patch = nil
	}
}

// gdiGrabber copies the primary monitor with BitBlt. Use it from one locked OS
// thread.
type gdiGrabber struct {
	m       monitor
	screen  uintptr
	image   *dib
	last    []byte
	pointer pointerPainter
}

func openGDI() (*gdiGrabber, error) {
	m, err := primaryMonitor()
	if err != nil {
		return nil, err
	}
	g := &gdiGrabber{m: m}
	g.screen, _, _ = procGetDC.Call(0)
	if g.screen == 0 {
		return nil, errors.New("GetDC failed")
	}
	if g.image, err = newDIB(m.w, m.h); err != nil {
		g.Close()
		return nil, err
	}
	return g, nil
}

func (g *gdiGrabber) Next() (Frame, bool, error) {
	if m, err := primaryMonitor(); err != nil || m != g.m {
		return Frame{}, false, errCaptureLost
	}
	if r, _, _ := procBitBlt.Call(g.image.mem, 0, 0, uintptr(g.m.w), uintptr(g.m.h), g.screen, uintptr(g.m.x), uintptr(g.m.y), srcCopy); r == 0 {
		return Frame{}, false, errors.New("screen capture failed (locked or secure desktop?)")
	}
	procGdiFlush.Call()
	f := Frame{Pix: g.image.pix(), Stride: g.m.w * 4, W: g.m.w, H: g.m.h, BGRA: true}
	g.pointer.draw(f, currentPointer(g.m))
	changed := !bytes.Equal(f.Pix, g.last)
	if changed {
		g.last = append(g.last[:0], f.Pix...)
	}
	return f, changed, nil
}

func (g *gdiGrabber) Close() {
	g.pointer.close()
	if g.image != nil {
		g.image.close()
		g.image = nil
	}
	if g.screen != 0 {
		procReleaseDC.Call(0, g.screen)
		g.screen = 0
	}
}
