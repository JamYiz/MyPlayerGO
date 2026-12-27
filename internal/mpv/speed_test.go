package mpv

import (
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

func TestStartSpeed(t *testing.T) {
	on := store.SoftwareSettings{RememberSpeed: true, PlayerSpeed: 1.5}
	film := PlayRequest{Path: "http://127.0.0.1/stream?x", DisplayPath: "smb://nas/a/b.mkv"}
	song := PlayRequest{Path: `D:\music\a.flac`}
	live := PlayRequest{Path: "http://tv/1.m3u8", Live: true}
	picture := PlayRequest{Path: `D:\a.jpg`}
	for name, c := range map[string]struct {
		s    store.SoftwareSettings
		req  PlayRequest
		want float64
	}{
		"film":     {on, film, 1.5},
		"off":      {store.SoftwareSettings{PlayerSpeed: 1.5}, film, 1},
		"none yet": {store.SoftwareSettings{RememberSpeed: true}, film, 1},
		"nonsense": {store.SoftwareSettings{RememberSpeed: true, PlayerSpeed: 90}, film, 1},
		"song":     {on, song, 1},
		"live":     {on, live, 1},
		"picture":  {on, picture, 1},
		"menu":     {on, PlayRequest{Path: `D:\disc.iso`, BlurayMenu: true}, 1},
	} {
		if got := startSpeed(c.s, c.req); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	for name, c := range map[string]struct {
		s         store.SoftwareSettings
		prev, req PlayRequest
		want      float64
		ok        bool
	}{
		"episode after episode": {on, film, film, 1.5, true},
		"song after film":       {on, film, song, 1, true},
		"film after song":       {on, song, film, 1.5, true},
		"song after song":       {on, song, song, 0, false},
		"off":                   {store.SoftwareSettings{PlayerSpeed: 1.5}, film, film, 0, false},
	} {
		if got, ok := nextSpeed(c.s, c.prev, c.req); got != c.want || ok != c.ok {
			t.Errorf("%s: %v %v", name, got, ok)
		}
	}
}
