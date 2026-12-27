package vfs

import (
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

func TestAdultServerItems(t *testing.T) {
	for rating, want := range map[string]bool{"JP-18+": true, "xxx": true, "R18+": false, "PG-13": false, "": false} {
		r := msRaw{OfficialRating: rating}
		r.ID, r.Type = "1", "Movie"
		r.ImageTags.Primary, r.ImageTags.Logo = "p", "l"
		r.BackdropImageTags = []string{"b"}
		m := msConvert(store.MountServer{ID: "s"}, "http://g", mbSession{}, r)
		for _, u := range []string{m.PosterURL, m.BackdropURL, m.ThumbURL, m.Media.PosterURL, m.Media.BackdropURL} {
			if u == "" || IsAdultURL(u) != want {
				t.Errorf("%q: %q", rating, u)
			}
		}
		if IsAdultURL(m.LogoURL) {
			t.Errorf("%q: the logo is marked", rating)
		}
		p := plexToMS(store.MountServer{ID: "s", Protocol: "Plex"}, "http://g", pxMeta{RatingKey: "1", Type: "movie", Thumb: "/t", Art: "/a", ContentRating: rating, Media: []pxMedia{{}}}, nil)
		if IsAdultURL(p.PosterURL) != want || p.Media != nil && IsAdultURL(p.Media.PosterURL) != want {
			t.Errorf("Plex, %q: %q", rating, p.PosterURL)
		}
	}
}
