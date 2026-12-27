package shot

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"testing"
)

// framePNG is a PNG of 16-bit patches, 20 pixels wide each, tagged like
// mpv's (trc 0: no tag).
func framePNG(t *testing.T, prim, trc byte, patches ...[3]float64) []byte {
	t.Helper()
	im := image.NewNRGBA64(image.Rect(0, 0, 20*len(patches), 20))
	for i, c := range patches {
		q := func(v float64) uint16 { return uint16(math.Round(v * 65535)) }
		for y := range 20 {
			for x := range 20 {
				im.SetNRGBA64(i*20+x, y, color.NRGBA64{R: q(c[0]), G: q(c[1]), B: q(c[2]), A: 65535})
			}
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	if trc == 0 {
		return b.Bytes()
	}
	chunk := []byte{0, 0, 0, 4, 'c', 'I', 'C', 'P', prim, trc, 0, 1}
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	d := b.Bytes()
	return append(append(append([]byte{}, d[:33]...), chunk...), d[33:]...)
}

func grey(v float64) [3]float64 { return [3]float64{v, v, v} }

func read(t *testing.T, data []byte) *Picture {
	t.Helper()
	p, err := Read(data)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func unhalf(h uint16) float64 {
	v := math.Ldexp(float64(h&1023|1024), int(h>>10&31)-25)
	if h>>10&31 == 0 {
		v = math.Ldexp(float64(h&1023), -24)
	}
	if h>>15 == 1 {
		v = -v
	}
	return v
}

// HDR10's light arrives in scRGB as the nits it stands for.
func TestJXRLight(t *testing.T) {
	nits := []float64{0, 1, 100, 203, 1000, 4000, 10000}
	var in [][3]float64
	for _, n := range nits {
		in = append(in, grey(nitsToPQ(n)))
	}
	p := read(t, framePNG(t, 9, 16, in...))
	im := p.JXR()
	if !p.HDR() || !im.HDR {
		t.Fatal("not HDR")
	}
	for i, n := range nits {
		at := (10*im.W + i*20 + 10) * 4
		for c := range 3 {
			if got := unhalf(im.Half[at+c]) * 80; math.Abs(got-n) > 0.002*n+0.001 {
				t.Errorf("%v nits, channel %d: %v", n, c, got)
			}
		}
	}
	// A pure BT.2020 red lies outside BT.709: negative green and blue.
	im = read(t, framePNG(t, 9, 16, [3]float64{nitsToPQ(1000), 0, 0})).JXR()
	if r, g, b := unhalf(im.Half[0]), unhalf(im.Half[1]), unhalf(im.Half[2]); math.Abs(r-20.756) > 0.05 || math.Abs(g+1.557) > 0.01 || math.Abs(b+0.227) > 0.01 {
		t.Errorf("BT.2020 red: %v %v %v", r, g, b)
	}
}

// HLG on the display it is made for: full signal is 1000 nits, 75 % (its
// white) 203.
func TestHLGLight(t *testing.T) {
	im := read(t, framePNG(t, 9, 18, grey(1), grey(0.75), grey(0))).JXR()
	for i, n := range []float64{1000, 203, 0} {
		if got := unhalf(im.Half[(i*20+10)*4]) * 80; math.Abs(got-n) > 0.01*n {
			t.Errorf("patch %d: %v nits, want %v", i, got, n)
		}
	}
}

// The SDR picture of an HDR frame against mpv's own for an SDR screen
// (0.42.0-297, bt.2390), for a dark, a bright and a glaring frame: no
// washed-out greys, nothing burnt out below the peak.
func TestSDRLikeThePlayer(t *testing.T) {
	nits := []float64{0, .1, 1, 10, 50, 100, 203, 400, 600, 1000}
	for _, f := range []struct {
		rest float64 // what most of the frame is
		mpv  []float64
	}{
		{2, []float64{0, 4.2, 20.4, 64.5, 133.6, 173.0, 210.9, 239.6, 250.0, 255.0}},
		{80, []float64{0, 4.1, 20.0, 63.5, 131.7, 171.6, 210.1, 239.3, 249.9, 255.0}},
		{250, []float64{0, 3.9, 19.0, 60.8, 126.7, 167.7, 207.8, 238.4, 249.6, 255.0}},
	} {
		var in [][3]float64
		for _, n := range nits {
			in = append(in, grey(nitsToPQ(n)))
		}
		for range 70 {
			in = append(in, grey(nitsToPQ(f.rest)))
		}
		im := read(t, framePNG(t, 9, 16, in...)).SDR()
		for i, want := range f.mpv {
			c := im.NRGBAAt(i*20+10, 10)
			if math.Abs(float64(c.R)-want) > 2 || c.R != c.G || c.G != c.B || c.A != 255 {
				t.Errorf("%v nits among %v: %v, mpv has %v", nits[i], f.rest, c, want)
			}
		}
	}
	// The film's black (0.005 nits, as mpv writes it) is the screen's.
	if c := read(t, framePNG(t, 9, 16, grey(nitsToPQ(0.005)), grey(nitsToPQ(1000)))).SDR().NRGBAAt(5, 5); c.R != 0 {
		t.Errorf("black: %v", c)
	}
	// A dark frame is not touched: 100 nits stay 100 nits.
	c := read(t, framePNG(t, 9, 16, grey(nitsToPQ(100)), grey(0))).SDR().NRGBAAt(5, 5)
	if c.R < 183 || c.R > 190 {
		t.Errorf("100 nits in a dark frame: %v", c)
	}
	// Colours outside BT.709 come in without losing their hue.
	c = read(t, framePNG(t, 9, 16, [3]float64{nitsToPQ(150), 0, 0})).SDR().NRGBAAt(5, 5)
	if c.R < 180 || c.G > 70 || c.B > 70 {
		t.Errorf("BT.2020 red: %v", c)
	}
}

// The raw frame for AVIF gives its colours back by the matrix it names.
func TestYUV(t *testing.T) {
	want := [3]float64{0.6358, 0.386, 0.0251}
	for _, c := range []struct {
		prim, trc    byte
		kr, kb       float64
		p, tr, matrx int
	}{{9, 16, 0.2627, 0.0593, 9, 16, 9}, {9, 18, 0.2627, 0.0593, 9, 18, 9}, {0, 0, 0.2126, 0.0722, 1, 13, 1}} {
		f := read(t, framePNG(t, c.prim, c.trc, want, grey(0.5))).YUV()
		if f.W != 40 || f.H != 20 || len(f.Pix) != 40*20*3 || f.Primaries != c.p || f.Transfer != c.tr || f.Matrix != c.matrx {
			t.Fatalf("%d×%d, %d bytes, %d/%d/%d", f.W, f.H, len(f.Pix), f.Primaries, f.Transfer, f.Matrix)
		}
		at := func(i int) float64 { return float64(binary.LittleEndian.Uint16(f.Pix[i*2:])) / 1023 }
		y, u, v := at(4*40+4), at(800+2*20+2)-512.0/1023, at(1000+2*20+2)-512.0/1023
		r, b := y+(2-2*c.kr)*v, y+(2-2*c.kb)*u
		g := (y - c.kr*r - c.kb*b) / (1 - c.kr - c.kb)
		for i, got := range []float64{r, g, b} {
			if math.Abs(got-want[i]) > 0.002 {
				t.Errorf("transfer %d, channel %d: %.4f, want %.4f", c.trc, i, got, want[i])
			}
		}
		if y, u := at(4*40+30), at(800+2*20+15); math.Abs(y-0.5) > 0.001 || math.Abs(u*1023-512) > 0.5 {
			t.Errorf("grey: %v %v", y, u*1023)
		}
	}
	if f := read(t, framePNG(t, 0, 0, grey(1))).YUV(); f.W%2 != 0 || f.H%2 != 0 {
		t.Error("an odd size")
	}
}

func TestPlainPictures(t *testing.T) {
	p := read(t, framePNG(t, 0, 0, [3]float64{1, 0.5, 0}))
	if p.HDR() || p.JXR().HDR {
		t.Error("an untagged picture is HDR")
	}
	im := p.SDR()
	if c := im.NRGBAAt(3, 3); c != (color.NRGBA{R: 255, G: 128, B: 0, A: 255}) {
		t.Error(c)
	}
	if got := p.JXR().RGB[:3]; !bytes.Equal(got, []byte{255, 128, 0}) {
		t.Error(got)
	}
	data, err := PNG(im)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data[:80], []byte("sRGB")) {
		t.Error("no sRGB chunk")
	}
	if back, err := png.Decode(bytes.NewReader(data)); err != nil || back.Bounds() != im.Bounds() {
		t.Error(err)
	}
	if data, err = JPEG(im); err != nil {
		t.Fatal(err)
	}
	if back, err := jpeg.Decode(bytes.NewReader(data)); err != nil || back.Bounds() != im.Bounds() {
		t.Error(err)
	}
	if _, err := Read([]byte("no picture")); err == nil {
		t.Error("read something from nothing")
	}
}
