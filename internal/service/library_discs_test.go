package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/library"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

func TestLocalLibraryDiscVersionsAndWebhookCycles(t *testing.T) {
	a := newLibraryTestAPI(t)
	root := t.TempDir()
	lib := store.LocalLibrary{ID: "discs", Name: "Movies", Type: "movie", Folders: []string{root}, Scrape: store.LibraryScrapePolicy{Mode: "off"}}
	if err := a.store.Update(func(s *store.State) { s.Libraries = []store.LocalLibrary{lib} }); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"Film-CD1.strm", "Film-CD2.strm", "Film-CD1.mkv", "Film-CD2.mkv", "Other-CD1.mkv", "Other-CD2.strm", "Single.mkv"} {
		if err := os.WriteFile(filepath.Join(root, n), []byte("fake"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	res, err := a.libraries().ScanSync(context.Background(), lib, false)
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.LocalLibraryQuery(lib.ID, library.Query{})
	if err != nil || page.Total != 4 || res.Status.UnitCount != 4 {
		t.Fatalf("cards=%d units=%d err=%v", page.Total, res.Status.UnitCount, err)
	}
	for _, card := range page.Items {
		if len(card.Parts) == 0 {
			continue
		}
		if len(card.Parts) != 2 || card.Parts[0].Order != 1 || card.Parts[1].Order != 2 {
			t.Fatal("invalid disc order")
		}
	}
	c := webhookConfig{}
	check := func(n string, progress float64, want bool) {
		t.Helper()
		got := a.movieWebhookReady(a.store.AccountDir(), c, filepath.Join(root, n), progress)
		if got != want {
			t.Errorf("%s at %v: got %v, want %v", n, progress, got, want)
		}
	}
	check("Single.mkv", 80, true)
	check("Film-CD2.strm", 100, false)
	check("Film-CD2.strm", 100, false)
	check("Film-CD1.mkv", 100, false)
	check("Film-CD1.strm", 90, false)
	check("Film-CD1.strm", 95, true)
	check("Film-CD2.mkv", 100, true)
	check("Film-CD1.strm", 100, false)
	check("Film-CD2.strm", 100, true)
}

func TestLocalLibraryLockedDuringIngest(t *testing.T) {
	s := scrape.NewStore(t.TempDir())
	const key = "local|movie.mkv"
	if err := s.Put(key, scrape.Meta{Locked: true, Source: "tmdb", ID: 42}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutDeferred(key, scrape.Meta{Source: "nfo"}); err != nil {
		t.Fatal(err)
	}
	if m, ok := s.Get(key); !ok || !m.Locked || m.ID != 42 {
		t.Fatal("pending scan overwrote manual selection")
	}
}
