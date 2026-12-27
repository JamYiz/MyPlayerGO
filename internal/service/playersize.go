package service

import (
	"math"

	"github.com/egoist/mygo"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/winx"
)

// 窗口大小: the player window at half, once or twice the film's own size,
// pixel for pixel.

// PlayerSizes are the sizes that fit the screen, in percent, and the one the
// window has now (0: none of them).
type PlayerSizes struct {
	Fit []int `json:"fit"`
	Now int   `json:"now"`
}

const playerMinW, playerMinH = 760, 460

// How the window's bounds are read and set, and how it stops being maximized
// (Linux has its own ways: playersize_linux.go).
var (
	sizeBounds     = (*mygo.Window).Bounds
	sizeSetBounds  = (*mygo.Window).SetBounds
	sizeUnmaximize = (*mygo.Window).Unmaximize
)

// sizedWindow is the window's bounds with its picture room pixels larger, on
// the screen's work area; false when it doesn't fit there. scale is how many
// pixels a unit of the bounds has.
func sizedWindow(b, area mygo.Rectangle, scale, dw, dh float64) (mygo.Rectangle, bool) {
	r := b
	r.Width += int(math.Round(dw / scale))
	r.Height += int(math.Round(dh / scale))
	if r.Width < playerMinW || r.Height < playerMinH || r.Width > area.Width || r.Height > area.Height {
		return b, false
	}
	// Around the same middle, all of it on the screen.
	r.X = max(area.X, min(b.X+(b.Width-r.Width)/2, area.X+area.Width-r.Width))
	r.Y = max(area.Y, min(b.Y+(b.Height-r.Height)/2, area.Y+area.Height-r.Height))
	return r, true
}

// playerSizing is what a new size is worked out from.
type playerSizing struct {
	w      *mygo.Window
	host   *winx.VideoHost
	b      mygo.Rectangle
	area   mygo.Rectangle
	scale  float64
	hw, hh float64 // the picture's room now, in pixels
	fw, fh float64 // the film, in pixels
}

func (a *AppAPI) playerSizing() (playerSizing, bool) {
	ps := a.playerShell()
	ps.mu.Lock()
	s := playerSizing{w: ps.win, host: ps.host}
	fs, trans := ps.fullscreen, ps.fsTransition
	ps.mu.Unlock()
	if s.w == nil || s.w.IsDestroyed() || s.host == nil || fs || trans {
		return s, false
	}
	fw, fh := a.mpv.FilmSize()
	hw, hh := s.host.Size()
	s.b = sizeBounds(s.w)
	d := mygo.Screen.DisplayMatching(s.b)
	s.area, s.scale = d.WorkArea, d.ScaleFactor
	s.fw, s.fh, s.hw, s.hh = float64(fw), float64(fh), float64(hw), float64(hh)
	return s, fw > 0 && fh > 0 && hw > 1 && hh > 1 && s.scale > 0
}

func (s playerSizing) at(percent int) (mygo.Rectangle, bool) {
	k := float64(percent) / 100
	return sizedWindow(s.b, s.area, s.scale, math.Round(s.fw*k)-s.hw, math.Round(s.fh*k)-s.hh)
}

// PlayerSizes says which sizes the window can have.
func (a *AppAPI) PlayerSizes() PlayerSizes {
	out := PlayerSizes{Fit: []int{}}
	s, ok := a.playerSizing()
	if !ok {
		return out
	}
	for _, p := range []int{50, 100, 200} {
		if _, ok := s.at(p); ok {
			out.Fit = append(out.Fit, p)
		}
		k := float64(p) / 100
		if math.Abs(s.fw*k-s.hw) <= 1.5 && math.Abs(s.fh*k-s.hh) <= 1.5 && !s.w.IsMaximized() {
			out.Now = p
		}
	}
	return out
}

// PlayerSetSize gives the window the film's size, times percent.
func (a *AppAPI) PlayerSetSize(percent int) PlayerSizes {
	if s, ok := a.playerSizing(); ok && s.w.IsMaximized() {
		sizeUnmaximize(s.w)
	}
	if s, ok := a.playerSizing(); ok {
		if r, ok := s.at(percent); ok {
			ps := a.playerShell()
			ps.mu.Lock()
			ps.sizing = true // the picture's shape changes: behind the curtain
			ps.mu.Unlock()
			sizeSetBounds(s.w, r)
			// At 125 % or 175 % the bounds don't hit every pixel.
			hw, hh := s.host.Size()
			k := float64(percent) / 100
			dx, dy := int(math.Round(s.fw*k))-int(hw), int(math.Round(s.fh*k))-int(hh)
			if dx|dy != 0 && abs(dx) < 4 && abs(dy) < 4 {
				mygo.RunOnMain(func() { winx.GrowWindow(s.w.NativeHandle(), dx, dy) })
			}
			ps.mu.Lock()
			ps.sizing = false
			ps.mu.Unlock()
		}
	}
	return a.PlayerSizes()
}
