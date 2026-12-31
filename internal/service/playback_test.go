package service

import (
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
)

func withPlaybackClock(t *testing.T) func(time.Duration) {
	t.Helper()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	prev := playbackNow
	playbackNow = func() time.Time { return now }
	t.Cleanup(func() { playbackNow = prev })
	return func(d time.Duration) { now = now.Add(d) }
}

// playSpan simulates realistic continuous playback from start to end on dur.
func playSpan(a *AppAPI, tick func(time.Duration), req mpv.PlayRequest, dur, start, end, speed float64) {
	if speed <= 0 {
		speed = 1
	}
	getReq := func() mpv.PlayRequest { return req }
	a.observePlayback(mpv.LiveSnapshot{Running: true, Playing: true, Path: req.Path, Duration: dur, TimePos: start, Speed: speed}, getReq)
	pos := start
	for pos < end {
		step := min(4.0*speed, end-pos)
		tick(time.Duration(step / speed * float64(time.Second)))
		pos += step
		a.observePlayback(mpv.LiveSnapshot{Running: true, Playing: true, Path: req.Path, Duration: dur, TimePos: pos, Speed: speed}, getReq)
	}
}
