// Package shot turns a frame mpv wrote as a PNG into what a screenshot is
// kept as: an ordinary sRGB picture, or linear light for JPEG XR.
package shot

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"runtime"
	"sync"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/jxr"
)

// The transfers and primaries of a PNG's cICP chunk (ITU-T H.273).
const (
	trcPQ, trcHLG     = 16, 18
	primP3DCI, primP3 = 11, 12
	prim709           = 1
)

// sdrWhite is an SDR screen's white in nits (BT.2408), as in libplacebo;
// sdrBlack its black, at the contrast of 1000:1 libplacebo assumes.
const (
	sdrWhite = 203.0
	sdrBlack = sdrWhite / 1000
)

// hdrBlack is an HDR film's black: that of the screens it is graded on.
const hdrBlack = 0.005

// hlgPeak is the display HLG is made for (BT.2100).
const hlgPeak = 1000.0

// Picture is a frame as mpv wrote it. pix holds four big-endian 16-bit
// numbers to a pixel.
type Picture struct {
	W, H      int
	pix       []byte
	stride    int
	trc, prim byte
}

// Read decodes a PNG of mpv's.
func Read(data []byte) (*Picture, error) {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	p := &Picture{W: b.Dx(), H: b.Dy()}
	if p.W == 0 || p.H == 0 {
		return nil, errors.New("empty picture")
	}
	p.prim, p.trc = Colours(data)
	switch m := img.(type) {
	case *image.NRGBA64:
		p.pix, p.stride = m.Pix, m.Stride
	case *image.RGBA64:
		p.pix, p.stride = m.Pix, m.Stride
	case *image.NRGBA:
		p.widen(m.Pix, m.Stride)
	case *image.RGBA:
		p.widen(m.Pix, m.Stride)
	default:
		m2 := image.NewNRGBA64(image.Rect(0, 0, p.W, p.H))
		for y := range p.H {
			for x := range p.W {
				m2.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		p.pix, p.stride = m2.Pix, m2.Stride
	}
	return p, nil
}

func (p *Picture) widen(pix []byte, stride int) {
	p.stride = p.W * 8
	p.pix = make([]byte, p.stride*p.H)
	rows(p.H, func(y int) {
		in, out := pix[y*stride:][:p.W*4], p.pix[y*p.stride:]
		for i, v := range in {
			out[i*2], out[i*2+1] = v, v
		}
	})
}

// Colours reads a PNG's primaries and transfer by their numbers in H.273
// (0, 0: it doesn't say).
func Colours(data []byte) (prim, trc byte) {
	for i := 8; i+12 <= len(data); {
		n := int(binary.BigEndian.Uint32(data[i:]))
		kind := string(data[i+4 : i+8])
		if n < 0 || kind == "IDAT" || i+12+n > len(data) {
			break
		}
		if kind == "cICP" && n == 4 {
			return data[i+8], data[i+9]
		}
		i += 12 + n
	}
	return 0, 0
}

// HDR says whether the picture holds HDR light (PQ or HLG).
func (p *Picture) HDR() bool { return IsHDR(p.trc) }

// IsHDR says whether a transfer is PQ or HLG.
func IsHDR(trc byte) bool { return trc == trcPQ || trc == trcHLG }

// rows runs f for every row, on every core.
func rows(h int, f func(y int)) {
	n := min(max(1, runtime.GOMAXPROCS(0)), h)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			for y := h * i / n; y < h*(i+1)/n; y++ {
				f(y)
			}
		})
	}
	wg.Wait()
}

/* ---------- Light ---------- */

func pqToNits(e float64) float64 {
	p := math.Pow(max(e, 0), 32.0/2523)
	return 10000 * math.Pow(max(p-3424.0/4096, 0)/(2413.0/128-2392.0/128*p), 16384.0/2610)
}

func nitsToPQ(n float64) float64 {
	y := math.Pow(min(1, max(0, n/10000)), 2610.0/16384)
	return math.Pow((3424.0/4096+2413.0/128*y)/(1+2392.0/128*y), 2523.0/32)
}

// hlgToScene is HLG's signal as scene light from 0 to 1.
func hlgToScene(e float64) float64 {
	const a, b, c = 0.17883277, 0.28466892, 0.55991073
	if e <= 0.5 {
		return e * e / 3
	}
	return (math.Exp((e-c)/a) + b) / 12
}

func table(f func(float64) float64) *[1 << 16]float32 {
	t := new([1 << 16]float32)
	for i := range t {
		t[i] = float32(f(float64(i) / 65535))
	}
	return t
}

var (
	pqTable  = sync.OnceValue(func() *[1 << 16]float32 { return table(pqToNits) })
	hlgTable = sync.OnceValue(func() *[1 << 16]float32 { return table(hlgToScene) })
)

// lightRow writes a row's light in nits, in the picture's own primaries.
func (p *Picture) lightRow(y int, out []float32) {
	in := p.pix[y*p.stride:][:p.W*8]
	t := pqTable()
	if p.trc == trcHLG {
		t = hlgTable()
	}
	for x := range p.W {
		s, d := in[x*8:x*8+6], out[x*3:x*3+3]
		for i := range d {
			d[i] = t[uint16(s[i*2])<<8|uint16(s[i*2+1])]
		}
		if p.trc == trcHLG { // BT.2100's OOTF
			l := 0.2627*float64(d[0]) + 0.6780*float64(d[1]) + 0.0593*float64(d[2])
			k := float32(hlgPeak * math.Pow(l, 0.2))
			d[0], d[1], d[2] = d[0]*k, d[1]*k, d[2]*k
		}
	}
}

type matrix [9]float32

// to709 brings linear light into BT.709's primaries.
func (p *Picture) to709() matrix {
	switch p.prim {
	case prim709:
		return matrix{1, 0, 0, 0, 1, 0, 0, 0, 1}
	case primP3DCI, primP3:
		return matrix{1.224940, -0.224940, 0, -0.042057, 1.042057, 0, -0.019638, -0.078636, 1.098274}
	}
	return matrix{1.660491, -0.587641, -0.072850, -0.124550, 1.132900, -0.008349, -0.018151, -0.100579, 1.118730}
}

func (m *matrix) mul(r, g, b float32) (float32, float32, float32) {
	return m[0]*r + m[1]*g + m[2]*b, m[3]*r + m[4]*g + m[5]*b, m[6]*r + m[7]*g + m[8]*b
}

/* ---------- What it is kept as ---------- */

// JXR is the picture for a JPEG XR file: scRGB (1.0 is 80 nits, colours
// outside BT.709 as negative numbers) when it is HDR, else plain RGB.
func (p *Picture) JXR() *jxr.Image {
	im := &jxr.Image{W: p.W, H: p.H, HDR: p.HDR()}
	if !im.HDR {
		im.RGB = make([]byte, p.W*p.H*3)
		rows(p.H, func(y int) {
			in, out := p.pix[y*p.stride:], im.RGB[y*p.W*3:][:p.W*3]
			for x := range p.W {
				for i := range 3 {
					out[x*3+i] = to8(in[x*8+i*2], in[x*8+i*2+1])
				}
			}
		})
		return im
	}
	im.Half = make([]uint16, p.W*p.H*4)
	m := p.to709()
	rows(p.H, func(y int) {
		light := make([]float32, p.W*3)
		p.lightRow(y, light)
		out := im.Half[y*p.W*4:][:p.W*4]
		for x := range p.W {
			r, g, b := m.mul(light[x*3]/80, light[x*3+1]/80, light[x*3+2]/80)
			out[x*4], out[x*4+1], out[x*4+2], out[x*4+3] = half(r), half(g), half(b), 0x3c00
		}
	})
	return im
}

// YUV is a raw frame for an AV1 encoder: 10 bits (little-endian) in full
// range, 4:2:0 like the film itself, its colours by their numbers in H.273.
type YUV struct {
	W, H                        int
	Pix                         []byte
	Primaries, Transfer, Matrix int
}

// YUV is the picture for an AVIF file: HDR as it is, else sRGB.
func (p *Picture) YUV() YUV {
	f := YUV{W: p.W &^ 1, H: p.H &^ 1, Primaries: prim709, Transfer: 13, Matrix: 1}
	kr, kb := float32(0.2126), float32(0.0722)
	if p.HDR() {
		f.Primaries, f.Transfer, f.Matrix = int(p.prim), int(p.trc), 9
		kr, kb = 0.2627, 0.0593
	}
	size := f.W * f.H
	f.Pix = make([]byte, size*3)
	put := func(at int, v float32) {
		binary.LittleEndian.PutUint16(f.Pix[at*2:], uint16(min(1023, max(0, v*1023+0.5))))
	}
	rows(f.H/2, func(cy int) {
		in := func(x, y int) (r, g, b float32) {
			q := p.pix[y*p.stride+x*8:]
			return float32(binary.BigEndian.Uint16(q)) / 65535, float32(binary.BigEndian.Uint16(q[2:])) / 65535, float32(binary.BigEndian.Uint16(q[4:])) / 65535
		}
		for cx := range f.W / 2 {
			var u, v float32
			for i := range 4 {
				x, y := cx*2+i&1, cy*2+i>>1
				r, g, b := in(x, y)
				l := kr*r + (1-kr-kb)*g + kb*b
				put(y*f.W+x, l)
				u += (b - l) / (2 - 2*kb) / 4
				v += (r - l) / (2 - 2*kr) / 4
			}
			at := cy*(f.W/2) + cx
			put(size+at, u+512.0/1023)
			put(size+size/4+at, v+512.0/1023)
		}
	})
	return f
}

// to8 rounds a 16-bit number (big-endian) to 8 bits.
func to8(hi, lo byte) byte { return byte((uint32(hi)<<8 | uint32(lo) + 128) / 257) }

// half is v as a 16-bit float.
func half(v float32) uint16 {
	b := math.Float32bits(v)
	sign := uint16(b >> 16 & 0x8000)
	exp, man := int(b>>23&255)-112, b&0x7fffff
	switch {
	case exp >= 31:
		return sign | 0x7bff // the largest
	case exp <= 0:
		if exp < -10 {
			return sign
		}
		man |= 0x800000
		s := uint(14 - exp)
		return sign | uint16((man+1<<(s-1))>>s)
	}
	return sign | min(0x7bff, uint16((uint32(exp)<<23|man+0x1000)>>13))
}

// SDR is the picture as an SDR screen shows it, in sRGB. HDR light is
// brought down the way the player does it there: BT.2390's roll-off from
// the frame's own peak to SDR white, bright frames a little darker.
func (p *Picture) SDR() *image.NRGBA {
	out := image.NewNRGBA(image.Rect(0, 0, p.W, p.H))
	if !p.HDR() {
		rows(p.H, func(y int) {
			in, o := p.pix[y*p.stride:][:p.W*8], out.Pix[y*out.Stride:]
			for i := range p.W * 4 {
				o[i] = to8(in[i*2], in[i*2+1])
			}
		})
		return out
	}
	peak, avg := p.light()
	expose := 1.0
	if peak > sdrWhite {
		expose = exposure(avg)
	}
	curve := rollOff(peak * expose)
	expose32 := float32(expose)
	enc := srgbTable()
	m := p.to709()
	rows(p.H, func(y int) {
		light := make([]float32, p.W*3)
		p.lightRow(y, light)
		o := out.Pix[y*out.Stride:]
		for x := range p.W {
			r, g, b := light[x*3]*expose32, light[x*3+1]*expose32, light[x*3+2]*expose32
			k := curve.gain(max(r, g, b)) / sdrWhite
			r, g, b = fit(m.mul(r*k, g*k, b*k))
			q := o[x*4 : x*4+4]
			q[0], q[1], q[2], q[3] = enc[int(r*65535+.5)], enc[int(g*65535+.5)], enc[int(b*65535+.5)], 255
		}
	})
	return out
}

// fit brings a colour outside BT.709 in by mixing it with its own grey:
// its hue and brightness stay.
func fit(r, g, b float32) (float32, float32, float32) {
	l := min(1, max(0, 0.2126*r+0.7152*g+0.0722*b))
	k := float32(1)
	for _, v := range [3]float32{r, g, b} {
		if v < 0 {
			k = min(k, l/(l-v))
		} else if v > 1 {
			k = min(k, (1-l)/(v-l))
		}
	}
	if k < 1 {
		r, g, b = l+(r-l)*k, l+(g-l)*k, l+(b-l)*k
	}
	in := func(v float32) float32 { return min(1, max(0, v)) }
	return in(r), in(g), in(b)
}

var srgbTable = sync.OnceValue(func() *[1 << 16]byte {
	t := new([1 << 16]byte)
	for i := range t {
		x := float64(i) / 65535
		if x <= 0.0031308 {
			x *= 12.92
		} else {
			x = 1.055*math.Pow(x, 1/2.4) - 0.055
		}
		t[i] = byte(x*255 + 0.5)
	}
	return t
})

// light is how bright the frame is, in nits: its peak, single stray pixels
// (one in 100,000) left out, and its average.
func (p *Picture) light() (peak, avg float64) {
	const steps = 1024
	var mu sync.Mutex
	var all [steps]int
	rows(p.H, func(y int) {
		light := make([]float32, p.W*3)
		p.lightRow(y, light)
		var own [steps]int
		var sum float64
		for x := range p.W {
			top := max(light[x*3], light[x*3+1], light[x*3+2])
			sum += float64(top)
			if top > sdrWhite { // nothing below needs mapping
				own[min(steps-1, int(math.Sqrt(float64(top)/10000)*steps))]++
			}
		}
		mu.Lock()
		avg += sum
		for i, n := range own {
			all[i] += n
		}
		mu.Unlock()
	})
	avg /= float64(p.W * p.H)
	left := p.W * p.H / 100000
	for i := steps - 1; i >= 0; i-- {
		if left -= all[i]; left < 0 {
			v := float64(i+1) / steps
			return v * v * 10000, avg
		}
	}
	return sdrWhite, avg
}

// exposure is how far the player darkens a frame of this average on an SDR
// screen (fitted to mpv 0.42.0-297: 0.95 at 30 nits, 0.84 at 250, 0.43 at
// 900).
func exposure(avg float64) float64 {
	return max(0.4, 0.96-0.0005*avg-0.00012*max(0, avg-250))
}

// roll is a tone curve: the factor for light of every brightness, by the
// square root of its share of 10,000 nits.
type roll [4097]float32

func (t *roll) gain(n float32) float32 {
	i := float32(math.Sqrt(float64(min(1, n/10000)))) * 4096
	j := min(4095, int(i))
	f := i - float32(j)
	return t[j]*(1-f) + t[j+1]*f
}

// rollOff is BT.2390's curve from peak to SDR white, with the knee the
// player uses (offset 1).
func rollOff(peak float64) *roll {
	t := new(roll)
	base := nitsToPQ(hdrBlack)
	top := nitsToPQ(max(peak, sdrWhite)) - base
	most, low := (nitsToPQ(sdrWhite)-base)/top, (nitsToPQ(sdrBlack)-base)/top
	knee := 2*most - 1
	for i := range t {
		n := math.Pow(float64(i)/4096, 2) * 10000
		if n <= hdrBlack {
			continue
		}
		e := min(1, (nitsToPQ(n)-base)/top)
		if e > knee && most < 1 {
			x := (e - knee) / (1 - knee)
			e = (2*x*x*x-3*x*x+1)*knee + (x*x*x-2*x*x+x)*(1-knee) + (-2*x*x*x+3*x*x)*most
		}
		e += low * math.Pow(1-e, 4)
		// The screen's own black comes on top of the picture's.
		v := (pqToNits(e*top+base) - sdrBlack) * sdrWhite / (sdrWhite - sdrBlack)
		t[i] = float32(max(0, v) / n)
	}
	return t
}

// srgbChunk says "sRGB" in a PNG.
var srgbChunk = []byte{0, 0, 0, 1, 's', 'R', 'G', 'B', 0, 0xae, 0xce, 0x1c, 0xe9}

// PNG is an sRGB picture as a PNG file.
func PNG(im *image.NRGBA) ([]byte, error) {
	var b bytes.Buffer
	e := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := e.Encode(&b, im); err != nil {
		return nil, err
	}
	const head = 8 + 25 // the signature and IHDR
	d := b.Bytes()
	out := make([]byte, 0, len(d)+len(srgbChunk))
	return append(append(append(out, d[:head]...), srgbChunk...), d[head:]...), nil
}

// JPEG is an sRGB picture as a JPEG file.
func JPEG(im *image.NRGBA) ([]byte, error) {
	// The encoder is several times faster with RGBA; the picture is opaque.
	rgba := &image.RGBA{Pix: im.Pix, Stride: im.Stride, Rect: im.Rect}
	var b bytes.Buffer
	err := jpeg.Encode(&b, rgba, &jpeg.Options{Quality: 95})
	return b.Bytes(), err
}
