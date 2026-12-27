package mpv

import (
	"path"
	"strings"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// 记住播放速度: films start at the speed the player was left at. Music, live
// TV and pictures don't, and neither does a disc's menu.

const (
	minSpeed = 0.25
	maxSpeed = 4
)

// SpeedKept says that the speed set while req plays is one to remember.
func SpeedKept(req PlayRequest) bool {
	p := req.DisplayPath
	if p == "" {
		p = req.Path
	}
	name := path.Base(strings.ReplaceAll(p, `\`, "/"))
	return p != "" && !req.Live && !vfs.IsAudioFile(name) && !vfs.IsImageFile(name)
}

// startSpeed is the speed a new player starts req at.
func startSpeed(s store.SoftwareSettings, req PlayRequest) float64 {
	if !s.RememberSpeed || !SpeedKept(req) || req.BlurayMenu || s.PlayerSpeed < minSpeed || s.PlayerSpeed > maxSpeed {
		return 1
	}
	return s.PlayerSpeed
}

// nextSpeed is the speed for req following prev in the same player; ok is
// false when it stays as it is (the setting is off, or a song after a song).
func nextSpeed(s store.SoftwareSettings, prev, req PlayRequest) (speed float64, ok bool) {
	if !s.RememberSpeed || (!SpeedKept(prev) && !SpeedKept(req)) {
		return 0, false
	}
	return startSpeed(s, req), true
}
