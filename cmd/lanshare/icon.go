// SPDX-License-Identifier: MIT

package main

import "encoding/binary"

// iconDIB draws the tray icon, a screen on a stand, as an icon resource: a
// BITMAPINFOHEADER, bottom-up 32 bit pixels and the (unused) 1 bit mask.
func iconDIB(size int) []byte {
	maskStride := (size + 31) / 32 * 4
	out := make([]byte, 40+size*size*4+maskStride*size)
	le := binary.LittleEndian
	le.PutUint32(out, 40)
	le.PutUint32(out[4:], uint32(size))
	le.PutUint32(out[8:], uint32(size*2)) // picture and mask
	le.PutUint16(out[12:], 1)
	le.PutUint16(out[14:], 32)
	// Shapes in sixteenths: x0, y0, x1, y1 and BGRA.
	for _, r := range []struct {
		x0, y0, x1, y1 int
		colour         [4]byte
	}{
		{0, 1, 16, 12, [4]byte{255, 255, 255, 255}}, // frame
		{1, 2, 15, 11, [4]byte{235, 130, 30, 255}},  // picture
		{7, 12, 9, 14, [4]byte{255, 255, 255, 255}}, // neck
		{4, 14, 12, 15, [4]byte{255, 255, 255, 255}},
	} {
		for y := r.y0 * size / 16; y < r.y1*size/16; y++ {
			for x := r.x0 * size / 16; x < r.x1*size/16; x++ {
				copy(out[40+((size-1-y)*size+x)*4:], r.colour[:])
			}
		}
	}
	return out
}
