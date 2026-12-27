package mpv

import (
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

func TestSubLift(t *testing.T) {
	at := func(pos int) store.SubtitleStyleSettings { return store.SubtitleStyleSettings{VerticalPos: pos} }
	under := store.SubtitleStyleSettings{VerticalPos: 100, SecondaryPos: "bottom"}
	srt, ass, pgs := &TrackInfo{Codec: "subrip"}, &TrackInfo{Codec: "ass"}, &TrackInfo{Codec: "hdmv_pgs_subtitle", Image: true}
	full := osdDims{W: 1920, H: 1080}
	for name, c := range map[string]struct {
		style     store.SubtitleStyleSettings
		t, second *TrackInfo
		styled    bool
		bar       float64
		want      int
	}{
		"text":                          {at(100), srt, nil, false, 0.13, 9},
		"no bars":                       {at(100), srt, nil, false, 0, 0},
		"set higher":                    {at(95), srt, nil, false, 0.13, 4},
		"above the bars already":        {at(80), srt, nil, false, 0.13, 0},
		"our copy of a text file":       {at(100), ass, nil, true, 0.13, 13},
		"a script":                      {at(100), ass, nil, false, 0.13, 0},
		"pictures":                      {at(100), pgs, nil, false, 0.13, 0},
		"none":                          {at(100), nil, srt, false, 0.13, 0},
		"a second one below too":        {under, srt, srt, false, 0.13, 9},
		"a second one of pictures":      {under, srt, pgs, false, 0.13, 0},
		"pictures at the top":           {at(100), srt, pgs, false, 0.13, 9},
		"never out of a small window's": {at(100), srt, nil, false, 0.9, maxSubLift},
	} {
		if got := subLift(c.style, c.t, c.second, c.styled, full, c.bar); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}

// A wide film: our ASS copy lies above the black border already.
func TestSubLiftWideFilm(t *testing.T) {
	style, ass := store.SubtitleStyleSettings{VerticalPos: 100}, &TrackInfo{Codec: "ass"}
	if got := subLift(style, ass, nil, true, osdDims{W: 1920, H: 1080, MT: 138, MB: 138}, 0.11); got != 0 {
		t.Errorf("%d", got)
	}
	if got := subLift(style, ass, nil, true, osdDims{W: 1920, H: 1080, MT: 40, MB: 40}, 0.11); got != 8 {
		t.Errorf("a narrow border: %d", got)
	}
}

func TestSubBarOrder(t *testing.T) {
	c := &Controller{}
	c.subStyle.VerticalPos = 100
	c.snap.SubID = 2
	c.snap.Tracks = []TrackInfo{{ID: 1, Type: "sub", Codec: "ass"}, {ID: 2, Type: "sub", Codec: "subrip"}}
	c.SetSubBar(0.13, 20)
	c.SetSubBar(0, 10) // late
	if c.subLifted != 9 {
		t.Errorf("lifted %d", c.subLifted)
	}
	c.snap.SubID = 1 // a script picked while the bars show
	c.applySubPos()
	if c.subLifted != 0 {
		t.Errorf("a script lifted %d", c.subLifted)
	}
	c.snap.SubID = 2
	c.applySubPos()
	c.resetSubBar()
	c.SetSubBar(0.13, 30) // from before full screen ended
	if c.subLifted != 0 {
		t.Errorf("after full screen: %d", c.subLifted)
	}
}
