//go:build windows

package jxr

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	containerJXR = windows.GUID{Data1: 0x57a37caa, Data2: 0x367a, Data3: 0x4540, Data4: [8]byte{0x91, 0x6b, 0xf1, 0x83, 0xc5, 0x09, 0x3a, 0x4b}}
	fmtBGR24     = wicFormat(0x0c)
)

// propBag is a PROPBAG2: an encoder option by name.
type propBag struct {
	kind   uint32
	vt, cf uint16
	hint   uint32
	name   *uint16
	clsid  windows.GUID
}

// variant is a VARIANT that holds a float.
type variant struct {
	vt uint16
	_  [3]uint16
	f  float32
	_  uint32
	_  uintptr
}

// quality of the files, 1 is lossless: the light comes back within one
// percent, at a fraction of the size.
const quality = 0.95

// Encode writes the picture as a JPEG XR file: HDR ones as 16-bit floats
// (what Windows' own HDR screenshots are), others in 8 bits.
func Encode(im *Image) ([]byte, error) {
	if im == nil || im.W <= 0 || im.H <= 0 || im.W*im.H > maxPixels {
		return nil, errors.New("no picture")
	}
	format, stride := fmtBGR24, im.W*3
	var pix unsafe.Pointer
	if im.HDR {
		format, stride = fmtHalf, im.W*8
		if len(im.Half) < im.W*im.H*4 {
			return nil, errors.New("no picture")
		}
		pix = unsafe.Pointer(&im.Half[0])
	} else {
		if len(im.RGB) < im.W*im.H*3 {
			return nil, errors.New("no picture")
		}
		bgr := make([]byte, im.W*im.H*3)
		for i := 0; i < len(bgr); i += 3 {
			bgr[i], bgr[i+1], bgr[i+2] = im.RGB[i+2], im.RGB[i+1], im.RGB[i]
		}
		pix = unsafe.Pointer(&bgr[0])
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if hr, _, _ := procCoInitializeEx.Call(0, 0); int32(hr) >= 0 {
		defer procCoUninitialize.Call()
	}
	var f, stream, enc, frame, bag *obj
	defer func() {
		for _, o := range []*obj{bag, frame, enc, stream, f} {
			o.release()
		}
	}()
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidWICFactory)), 0, 1, uintptr(unsafe.Pointer(&iidWICFactory)), uintptr(unsafe.Pointer(&f))); int32(hr) < 0 || f == nil {
		return nil, fmt.Errorf("WIC: %#x", uint32(hr))
	}
	p, _, _ := procSHCreateMemStrm.Call(0, 0)
	if p == 0 {
		return nil, errors.New("no memory")
	}
	stream = *(**obj)(unsafe.Pointer(&p))
	if err := f.call(8, uintptr(unsafe.Pointer(&containerJXR)), 0, uintptr(unsafe.Pointer(&enc))); err != nil { // CreateEncoder
		return nil, err
	}
	if err := enc.call(3, uintptr(unsafe.Pointer(stream)), 2); err != nil { // Initialize(stream, no cache)
		return nil, err
	}
	if err := enc.call(10, uintptr(unsafe.Pointer(&frame)), uintptr(unsafe.Pointer(&bag))); err != nil { // CreateNewFrame
		return nil, err
	}
	name, _ := windows.UTF16PtrFromString("ImageQuality")
	opt, val := propBag{name: name}, variant{vt: 4, f: quality}                                          // VT_R4
	if err := bag.call(4, 1, uintptr(unsafe.Pointer(&opt)), uintptr(unsafe.Pointer(&val))); err != nil { // IPropertyBag2::Write
		return nil, err
	}
	runtime.KeepAlive(&opt)
	runtime.KeepAlive(&val)
	if err := frame.call(3, uintptr(unsafe.Pointer(bag))); err != nil { // Initialize
		return nil, err
	}
	if err := frame.call(4, uintptr(uint32(im.W)), uintptr(uint32(im.H))); err != nil { // SetSize
		return nil, err
	}
	got := format
	if err := frame.call(6, uintptr(unsafe.Pointer(&got))); err != nil { // SetPixelFormat
		return nil, err
	}
	if got != format {
		return nil, errors.New("WIC: pixel format refused")
	}
	if err := frame.call(10, uintptr(uint32(im.H)), uintptr(uint32(stride)), uintptr(uint32(stride*im.H)), uintptr(pix)); err != nil { // WritePixels
		return nil, err
	}
	runtime.KeepAlive(im)
	runtime.KeepAlive(pix)
	if err := frame.call(12); err != nil { // Commit
		return nil, err
	}
	if err := enc.call(11); err != nil { // Commit
		return nil, err
	}
	return readAll(stream)
}

// readAll is what was written to a stream in memory.
func readAll(s *obj) ([]byte, error) {
	var size uint64
	if err := s.call(5, 0, 2, uintptr(unsafe.Pointer(&size))); err != nil { // Seek to the end
		return nil, err
	}
	if err := s.call(5, 0, 0, 0); err != nil {
		return nil, err
	}
	if size == 0 || size > 1<<31 {
		return nil, errors.New("WIC: nothing written")
	}
	out := make([]byte, size)
	var n uint32
	if err := s.call(3, uintptr(unsafe.Pointer(&out[0])), uintptr(uint32(size)), uintptr(unsafe.Pointer(&n))); err != nil { // Read
		return nil, err
	}
	if uint64(n) != size {
		return nil, errors.New("WIC: cut short")
	}
	return out, nil
}
