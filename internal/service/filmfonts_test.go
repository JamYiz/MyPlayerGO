package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/fonts"
)

func TestFilmFontsKept(t *testing.T) {
	dir := t.TempDir()
	put := func(name string, size int, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		_ = os.Chtimes(p, at, at)
		return p
	}
	old, mid, last := put("old.ttf", 100, 3*time.Hour), put("mid.ttf", 100, 2*time.Hour), put("new.ttf", 100, 0)
	left, now := put("1.part", 10, 2*time.Hour), put("2.part", 10, 0)
	pruneFilmFonts(dir, 250)
	for p, want := range map[string]bool{old: false, mid: true, last: true, left: false, now: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s: %v", filepath.Base(p), err)
		}
	}
	// They stay staged when a subtitle file is added, and go with the film.
	idx := fonts.NewIndexer(filepath.Join(dir, "stage"))
	stage := idx.AddFilmFonts([]string{mid, last})
	there := func() int { es, _ := os.ReadDir(stage); return len(es) }
	if there() != 2 {
		t.Fatal(there())
	}
	if d, _ := idx.StageForVideo(filepath.Join(dir, "a.ass")); d != stage || there() != 2 {
		t.Fatal(d, there())
	}
	idx.DropFilmFonts()
	if d, _ := idx.StageForVideo(filepath.Join(dir, "b.mkv")); d != "" || there() != 0 {
		t.Fatal(d, there())
	}
}
