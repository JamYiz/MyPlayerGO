package jxr

import (
	"math"
	"testing"
)

// What is written comes back: HDR light within one percent, 80 to 4000
// nits and a colour outside BT.709, and plain pictures as they were.
func TestEncodeDecode(t *testing.T) {
	if !Supported {
		if _, err := Encode(&Image{W: 1, H: 1, RGB: make([]byte, 3)}); err == nil {
			t.Error("wrote JPEG XR without an encoder")
		}
		return
	}
	const w, h, patch = 256, 64, 64
	want := [][3]float32{{1, 1, 1}, {12.5, 12.5, 12.5}, {50, 50, 50}, {12.5, -0.75, 0.5}}
	code := [][3]uint16{{0x3c00, 0x3c00, 0x3c00}, {0x4a40, 0x4a40, 0x4a40}, {0x5240, 0x5240, 0x5240}, {0x4a40, 0xba00, 0x3800}}
	im := &Image{W: w, H: h, HDR: true, Half: make([]uint16, w*h*4)}
	rgb := &Image{W: w, H: h, RGB: make([]byte, w*h*3)}
	plain := [][3]byte{{255, 255, 255}, {200, 30, 10}, {0, 0, 0}, {16, 128, 235}}
	for i := range w * h {
		k := i % w / patch
		copy(im.Half[i*4:], code[k][:])
		im.Half[i*4+3] = 0x3c00
		copy(rgb.RGB[i*3:], plain[k][:])
	}
	data, err := Encode(im)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(data)
	if err != nil || !got.HDR || got.W != w || got.H != h {
		t.Fatalf("%+v, %v", got, err)
	}
	for k, c := range want {
		at := (h/2*w + k*patch + patch/2) * 4
		for i, v := range c {
			if g := halves()[got.Half[at+i]]; math.Abs(float64(g-v)) > max(0.02, 0.01*math.Abs(float64(c[0]))) {
				t.Errorf("patch %d, channel %d: %v, want %v", k, i, g, v)
			}
		}
	}
	if data, err = Encode(rgb); err != nil {
		t.Fatal(err)
	}
	if got, err = Decode(data); err != nil || got.HDR {
		t.Fatalf("%+v, %v", got, err)
	}
	for k, c := range plain {
		at := (h/2*w + k*patch + patch/2) * 3
		for i, v := range c {
			if g := got.RGB[at+i]; math.Abs(float64(g)-float64(v)) > 2 {
				t.Errorf("plain patch %d, channel %d: %d, want %d", k, i, g, v)
			}
		}
	}
	if _, err := Encode(&Image{W: 5, H: 5, HDR: true}); err == nil {
		t.Error("wrote a picture without pixels")
	}
}
