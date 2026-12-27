package service

import (
	"context"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// A film that carries many fonts starts without them (vfs/filmfonts.go);
// they follow while it plays, first the ones its subtitles' styles name, the
// others once enough of the film is read ahead. They are kept, as the next
// episode mostly has the same.
//
//	<DataDir>/cache/film-fonts/<key>.ttf

const (
	filmFontsLook  = 2500 * time.Millisecond // the start waits this long at most
	filmFontsAhead = 45.0                    // seconds read ahead before the others are fetched
	filmFontsKept  = 800 << 20
)

// filmFonts is the film being followed.
type filmFonts struct {
	mu   sync.Mutex
	stop context.CancelFunc
}

// lightFilm looks whether req is such a film, beside what else has to be
// found out before it starts. redirected: the address isn't the server's own.
func (a *AppAPI) lightFilm(req mpv.PlayRequest, redirected bool) func() (string, *vfs.FilmFonts) {
	none := func() (string, *vfs.FilmFonts) { return "", nil }
	srv, _ := a.serverByID(req.ServerID)
	if redirected || req.Live || req.BlurayMenu || req.DiscDevice != "" || req.Source != "" || !strings.HasPrefix(req.Path, "http") || vfs.IsDrive(srv) {
		// (A drive may refuse the second request in a row, see davSteps.)
		return none
	}
	name := req.DisplayPath
	if !store.IsMediaStream(req.Path) {
		if e := strings.ToLower(path.Ext(name)); e != ".mkv" && e != ".mks" {
			return none
		}
	} else if vfs.IsAudioFile(name) || vfs.IsImageFile(name) {
		return none
	}
	type answer struct {
		light string
		f     *vfs.FilmFonts
	}
	got := make(chan answer, 1)
	ctx, cancel := context.WithTimeout(context.Background(), filmFontsLook)
	go func() {
		defer cancel()
		light, f, err := a.gateway.LightFilm(ctx, srv, req.Path)
		if err != nil {
			log.Printf("film fonts: %v", err)
		}
		got <- answer{light, f}
	}()
	return func() (string, *vfs.FilmFonts) {
		x := <-got // the look ends by itself in time
		return x.light, x.f
	}
}

// followFilmFonts fetches the fonts of the film playing; nil ends what is
// under way for the one before.
func (a *AppAPI) followFilmFonts(req mpv.PlayRequest, f *vfs.FilmFonts) {
	ctx, cancel := context.WithCancel(context.Background())
	a.filmFonts.mu.Lock()
	if a.filmFonts.stop != nil {
		a.filmFonts.stop()
	}
	a.filmFonts.stop = cancel
	a.filmFonts.mu.Unlock()
	if f == nil || !f.Subtitles {
		cancel()
		return
	}
	go func() {
		defer cancel()
		if err := a.fetchFilmFonts(ctx, req.Path, f); err != nil && ctx.Err() == nil {
			log.Printf("film fonts: %v", err)
		}
	}()
}

func (a *AppAPI) fetchFilmFonts(ctx context.Context, film string, f *vfs.FilmFonts) error {
	fonts, err := f.Fonts(ctx)
	if len(fonts) == 0 {
		return err
	}
	dir := filepath.Join(a.store.DataDir, "cache", "film-fonts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	defer pruneFilmFonts(dir, filmFontsKept)
	file := func(x vfs.FilmFont) string { return filepath.Join(dir, x.Key+strings.ToLower(filepath.Ext(x.Name))) }
	have := func(x vfs.FilmFont) bool {
		fi, err := os.Stat(file(x))
		return x.Key != "" && err == nil && fi.Size() == x.Size
	}
	fetch := func(x vfs.FilmFont) error {
		if have(x) {
			now := time.Now()
			_ = os.Chtimes(file(x), now, now)
			return nil
		}
		if x.Key == "" {
			return nil
		}
		w, err := os.CreateTemp(dir, "*.part")
		if err != nil {
			return err
		}
		err = f.Copy(ctx, w, x)
		if e := w.Close(); err == nil {
			err = e
		}
		if err == nil {
			err = os.Rename(w.Name(), file(x))
		}
		if err != nil {
			_ = os.Remove(w.Name())
		}
		return err
	}
	ready := func(l []vfs.FilmFont) (out []string) {
		for _, x := range l {
			if have(x) {
				out = append(out, file(x))
			}
		}
		return out
	}
	named := func(x vfs.FilmFont) bool {
		return slices.ContainsFunc(f.Styles, func(s string) bool { return slices.Contains(x.Names, vfs.FontKey(s)) })
	}
	// Not before the first picture: that goes first.
	if !a.waitPlaying(ctx, film, func(s mpv.LiveSnapshot) bool { return !s.Loading }) {
		return ctx.Err()
	}
	given := 0
	give := func() bool {
		l := ready(fonts)
		if len(l) > given {
			given = len(l)
			return a.mpv.AddFilmFonts(film, l)
		}
		return true
	}
	var later []vfs.FilmFont
	for _, x := range fonts {
		if !named(x) {
			later = append(later, x)
		} else if err := fetch(x); err != nil {
			return err
		}
	}
	if !give() {
		return nil
	}
	for _, x := range later {
		if have(x) {
			continue
		}
		ahead := func(s mpv.LiveSnapshot) bool {
			return s.CacheEnd-s.TimePos > filmFontsAhead || s.Duration > 0 && s.CacheEnd > s.Duration-2
		}
		if !a.waitPlaying(ctx, film, ahead) {
			return ctx.Err()
		}
		if err := fetch(x); err != nil {
			return err
		}
	}
	give()
	return nil
}

// waitPlaying waits until ok says so of the player; false when the film isn't
// playing any more.
func (a *AppAPI) waitPlaying(ctx context.Context, film string, ok func(s mpv.LiveSnapshot) bool) bool {
	for {
		s := a.mpv.Snapshot()
		if !s.Running || s.Path != film {
			return false
		}
		if ok(s) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// pruneFilmFonts removes the fonts used longest ago beyond most bytes.
func pruneFilmFonts(dir string, most int64) {
	es, _ := os.ReadDir(dir)
	var l []os.FileInfo
	for _, e := range es {
		if fi, err := e.Info(); err == nil && !e.IsDir() {
			if strings.HasSuffix(e.Name(), ".part") {
				if time.Since(fi.ModTime()) > time.Hour {
					_ = os.Remove(filepath.Join(dir, e.Name()))
				}
				continue
			}
			l = append(l, fi)
		}
	}
	slices.SortFunc(l, func(x, y os.FileInfo) int { return y.ModTime().Compare(x.ModTime()) })
	for _, fi := range l {
		if most -= fi.Size(); most < 0 {
			_ = os.Remove(filepath.Join(dir, fi.Name()))
		}
	}
}
