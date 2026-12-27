package service

import (
	"testing"

	"github.com/egoist/mygo"
)

func TestSizedWindow(t *testing.T) {
	area := mygo.Rectangle{X: 0, Y: 0, Width: 2560, Height: 1400} // 4K at 150 %
	b := mygo.Rectangle{X: 600, Y: 300, Width: 1280, Height: 780}
	// The picture is 1920x924 pixels now, the film 1920x1080.
	r, ok := sizedWindow(b, area, 1.5, 0, 1080-924)
	if !ok || r.Width != 1280 || r.Height != 884 || r.Y != 248 {
		t.Fatal(r, ok)
	}
	// Twice that is higher than the screen with the bars.
	if _, ok := sizedWindow(b, area, 1.5, 1920, 2160-924); ok {
		t.Fatal("4K pixels and the bars fit no 4K screen")
	}
	// Smaller than the window may be.
	if _, ok := sizedWindow(b, area, 1.5, -1280, -560); ok {
		t.Fatal("too small")
	}
	// Near the edge it is moved in.
	b.X, b.Y = 1500, 700
	if r, ok = sizedWindow(b, area, 1.5, 300, 300); !ok || r.X+r.Width > 2560 || r.Y+r.Height > 1400 {
		t.Fatal(r, ok)
	}
}
