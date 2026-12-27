package service

import (
	"strings"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// Adult films are told by their source, rating or number; ordinary films
// named a little like a number are not.
func TestAdultPictures(t *testing.T) {
	pc := newTestPC(t, "Alice", 1)
	own := scrape.OwnID("http://nas:8080")
	pc.run(func(a *AppAPI) {
		for _, c := range []struct {
			name string
			m    scrape.Meta
			want bool
		}{
			{"DEMO-123.mp4", scrape.Meta{Source: own, Adult: true}, true},
			{"DEMO-123.mp4", scrape.Meta{Source: own}, true},
			{"Paper Boats.mkv", scrape.Meta{Source: own}, false},
			{"Paper Boats.mkv", scrape.Meta{Source: "nfo", OfficialRating: "JP-18+"}, true},
			{"DEMO-123-C.mp4", scrape.Meta{Source: "nfo"}, true},
			{"DEMO-123.mp4", scrape.Meta{Source: "local"}, true},
			{"DEMO-123.mp4", scrape.Meta{Source: "tmdb"}, false},
			{"Dune-2021.mkv", scrape.Meta{Source: "nfo"}, false},
			{"Kill Bill.mkv", scrape.Meta{Source: "tmdb", OfficialRating: "R18+"}, false},
			{"Shame.mkv", scrape.Meta{Source: "nfo", OfficialRating: "NC-17"}, false},
		} {
			c.m.Poster, c.m.Backdrop, c.m.Logo = "a.jpg", "", "l.png"
			v := a.meta().view(a, `s1|\\nas\films\`+c.name, c.m)
			if got := vfs.IsAdultURL(v.PosterURL); got != c.want {
				t.Errorf("%s (%s, %q): adult %v", c.name, c.m.Source, c.m.OfficialRating, got)
			}
			if v.BackdropURL != "" || strings.Contains(v.LogoURL, "?") {
				t.Errorf("%s: %q %q", c.name, v.BackdropURL, v.LogoURL)
			}
		}
	})
	u, none := "http://x/i?w=1", ""
	vfs.MarkAdult(&u, &none)
	vfs.MarkAdult(&u)
	if u != "http://x/i?w=1&adult=1" || none != "" {
		t.Errorf("marked %q, %q", u, none)
	}
}
