package scrape

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
)

const ownToken = "own-secret-token"

// fakeOwn is a server of the user's own: MetaTube's interface under /tube,
// ours under /json. Every request is checked for what must never reach it.
type fakeOwn struct {
	t     *testing.T
	srv   *httptest.Server
	mu    sync.Mutex
	seen  []string // "<path>?<q>" in order
	fail  int      // status for everything
	token string
	items []mtMovie
	extra func(w http.ResponseWriter, r *http.Request) bool
}

var pngBytes = []byte("\x89PNG\r\n\x1a\n fake picture")

func newFakeOwn(t *testing.T) *fakeOwn {
	f := &fakeOwn{t: t, token: ownToken, items: []mtMovie{
		{ID: "demo00123", Number: "DEMO-123", Title: "Paper Boats", Summary: "Two boats.", Provider: "Alpha", Director: "A. Maker", Actors: []string{"Ann Example"}, Maker: "Harbour", Genres: []string{"Short"}, Score: 4.5, Runtime: 95, ReleaseDate: "2021-03-04T00:00:00Z"},
		{ID: "x/9", Number: "DEMO-123", Title: "Paper Boats", Provider: "Beta", ReleaseDate: "2021-03-04T00:00:00Z"},
		{ID: "demo00124", Number: "DEMO-124", Title: "Tin Kites", Provider: "Alpha", ReleaseDate: "0001-01-01T00:00:00Z"},
		{ID: "77", Number: "FC2-1234567", Title: "Cloud Study", Provider: "Alpha"},
		{ID: "78", Number: "QUIET-900", Title: "The Quiet Orchard", Provider: "Alpha", ReleaseDate: "2019-01-01T00:00:00Z"},
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOwn) paths() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.seen, " ")
}

func (f *fakeOwn) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = nil
}

func (f *fakeOwn) serve(w http.ResponseWriter, r *http.Request) {
	dump := r.URL.String()
	for k, v := range r.Header {
		dump += k + strings.Join(v, "")
	}
	if strings.Contains(dump, keyV3) || strings.Contains(dump, "api_key") {
		f.t.Errorf("the TMDB key reached the user's server: %s", r.URL.Path)
	}
	f.mu.Lock()
	f.seen = append(f.seen, r.URL.EscapedPath()+"?"+r.URL.Query().Get("q"))
	fail := f.fail
	f.mu.Unlock()
	if f.extra != nil && f.extra(w, r) {
		return
	}
	if fail != 0 {
		w.WriteHeader(fail)
		return
	}
	say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	auth := f.token == "" || r.Header.Get("Authorization") == "Bearer "+f.token
	q := r.URL.Query()
	p := r.URL.Path
	if strings.HasPrefix(p, "/tube/v1/images/") {
		w.Write(pngBytes)
		return
	}
	if p == "/tube/v1/providers" {
		say(map[string]any{"data": map[string]any{"movie_providers": map[string]string{"Alpha": "http://alpha.invalid"}}})
		return
	}
	if !auth {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case p == "/tube/v1/movies/search":
		if q.Get("q") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var out []mtMovie
		for _, m := range f.items {
			if sameNumber(m.Number, q.Get("q")) || strings.EqualFold(m.Title, q.Get("q")) {
				out = append(out, m)
			}
		}
		if out == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		say(map[string]any{"data": out})
	case strings.HasPrefix(p, "/tube/v1/movies/"):
		for _, m := range f.items {
			if p == "/tube/v1/movies/"+m.Provider+"/"+m.ID {
				say(map[string]any{"data": m})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case p == "/json/info":
		say(map[string]any{"api": "myplayergo-source", "version": 1, "name": "Attic"})
	case p == "/json/search":
		say(map[string]any{"results": []any{
			map[string]any{"id": "show/1", "kind": "tv", "title": "Lantern Street", "year": 2018, "poster": "pics/1.png"},
			map[string]any{"id": "bad", "title": "Elsewhere", "poster": "http://elsewhere.invalid/p.png"},
			map[string]any{"title": "No ID"},
		}})
	case p == "/json/details" && q.Get("id") == "show/1":
		say(map[string]any{"id": "show/1", "kind": "tv", "title": "Lantern Street", "year": 2018, "rating": 99, "poster": "pics/1.png",
			"backdrop": "http://elsewhere.invalid/b.png", "cast": []any{map[string]any{"name": "Bo Sample", "role": "Baker", "photo": "/json/pics/bo.png"}}})
	case p == "/json/episode" && q.Get("season") == "1" && q.Get("episode") == "2":
		say(map[string]any{"title": "The Second Lamp", "runtime": 41, "still": "pics/s.png"})
	case strings.HasPrefix(p, "/json/pics/"):
		w.Write(pngBytes)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeOwn) source(kind string) OwnSource {
	u := f.srv.URL + map[string]string{OwnMetaTube: "/tube", OwnJSON: "/json"}[kind]
	return OwnSource{ID: OwnID(u), Name: "Mine", Kind: kind, URL: u, Token: f.token}
}

// ownScraper has TMDB (fake) and one source of the user's own.
func ownScraper(t *testing.T, tm *fakeTMDB, own ...OwnSource) *Scraper {
	sc := New(NewStore(t.TempDir()), func() Config {
		return Config{TMDBKey: keyV3, TMDBBase: tm.api.URL, ImageBase: tm.img.URL, Providers: []string{"tmdb"}, Own: own}
	})
	for _, o := range own {
		sc.limits[o.ID], sc.limits[o.ID+"/img"] = &limiter{}, &limiter{}
	}
	return sc
}

func TestNumberOf(t *testing.T) {
	for in, want := range map[string]string{
		"ABC-123.mp4":                         "ABC-123!",
		"abc-123-C.mkv":                       "ABC-123!",
		"abc_123ch.mp4":                       "ABC-123!",
		"ABC-1234 Some Title.mp4":             "ABC-1234!",
		"[site.example] ABC-123 1080p.mp4":    "ABC-123!",
		"www.site.example@ABC-123.mp4":        "ABC-123!",
		"[ABC-123] Title.mp4":                 "ABC-123!",
		"300MIUM-123.mp4":                     "300MIUM-123!",
		"FC2-PPV-1234567.mp4":                 "FC2-1234567!",
		"FC2PPV-1234567-1.mp4":                "FC2-1234567!",
		"fc2-1234567.mp4":                     "FC2-1234567!",
		"ABC-123-cd2.mp4":                     "ABC-123!",
		"Dune-2021.mkv":                       "DUNE-2021",
		"Dune-1080.mkv":                       "DUNE-1080",
		"ABC-123 (2019).mkv":                  "ABC-123",
		"Dune.2021.2160p.WEB-DL.x265-ABC.mkv": "",
		"The.Martian.2015.mkv":                "",
		"Interstellar-720.mkv":                "",
		"Apollo-13.mkv":                       "",
		"THX-1138.mkv":                        "",
		"UFC-300.mkv":                         "",
		"H264-123.mkv":                        "",
		"IMG-1234.mp4":                        "",
		"Se7en.mkv":                           "",
		"Blade Runner 2049.mkv":               "",
		"Show.S01E02.mkv":                     "",
		"[Group] Show Name - 123 [1080p].mkv": "",
		"ABC-1234567.mp4":                     "",
		"流浪地球-2023.mkv":                       "",
		"X-123.mkv":                           "",
		"2023-01-02 12-30-11.mp4":             "",
		"Mission-Impossible-Fallout-2018.mkv": "",
		"Spider-Man.No.Way.Home.2021.mkv":     "",
		"WALL-E.mkv":                          "",
		"District-9.mkv":                      "",
		"DTS-1080 test.mkv":                   "",
		"SAMPLE-123.mkv":                      "",
		"The-Last-of-Us-S01E01-1080p.WEB.mkv": "",
		"Ocean's-Eleven.mkv":                  "",
		"VID-20230101-123.mp4":                "",
		"MIB-3.mkv":                           "",
	} {
		n, sure := numberOf(in)
		if sure {
			n += "!"
		}
		if n != want {
			t.Errorf("%s: %q, want %q", in, n, want)
		}
	}
	for _, c := range []struct{ key, name, want string }{
		{`nas|smb://nas/v/ABC-123/video.mp4`, "video.mp4", "ABC-123"},
		{`nas|smb://nas/v/ABC-123/ABC-123-B.mp4`, "ABC-123-B.mp4", "ABC-123"},
		{`nas|smb://nas/v/ABC-123/The Quiet Orchard.mp4`, "The Quiet Orchard.mp4", ""},
		{`nas|smb://nas/v/ABC-123/ABC-123-trailer.mp4`, "ABC-123-trailer.mp4", ""},
	} {
		if n, _ := fileNumber(c.key, c.name); n != c.want {
			t.Errorf("%s: %q, want %q", c.key, n, c.want)
		}
	}
	if !sameNumber("abc00123", "ABC-123") || !sameNumber("FC2-PPV-1234567", "fc2-1234567") || sameNumber("ABC-123", "ABC-124") || sameNumber("", "") {
		t.Error("sameNumber")
	}
}

func TestCleanOwnURL(t *testing.T) {
	for in, want := range map[string]string{
		"nas:8080":                      "http://nas:8080",
		" https://NAS.example/tube/ ":   "https://nas.example/tube",
		"http://nas:8080/v1/":           "http://nas:8080",
		"http://nas:8080/?token=secret": "http://nas:8080",
		"http://me:pw@nas:8080":         "",
		"ftp://nas":                     "",
		"":                              "",
		"http://":                       "",
	} {
		if got := CleanOwnURL(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A file with a number goes to the user's source first and gets exactly
// that entry; the usual sources aren't asked.
func TestOwnNumberFirst(t *testing.T) {
	f, tm := newFakeOwn(t), newFake(t, keyV3)
	sc := ownScraper(t, tm, f.source(OwnMetaTube))
	m, err := sc.Auto(t.Context(), "nas|smb://nas/v/[site] demo-123-C.mp4", "[site] demo-123-C.mp4")
	if err != nil {
		t.Fatal(err)
	}
	src := f.source(OwnMetaTube)
	if m.Source != src.ID || m.Ref != "Alpha:demo00123" || m.ID != refID(m.Ref) || m.Title != "DEMO-123 Paper Boats" || m.Year != 2021 ||
		m.Kind != "movie" || m.Rating != 9 || m.RuntimeMin != 95 || len(m.Cast) != 1 || m.Cast[0].Name != "Ann Example" || m.Studios[0] != "Harbour" {
		t.Fatalf("match: %+v", m)
	}
	if m.Poster == "" || m.Backdrop == "" {
		t.Fatalf("pictures: %q %q", m.Poster, m.Backdrop)
	}
	if b, _ := os.ReadFile(sc.store.ImagePath(m.Poster)); !bytes.Equal(b, pngBytes) {
		t.Error("the poster isn't in our cache")
	}
	if tm.calls() != 0 {
		t.Errorf("TMDB was asked %d times", tm.calls())
	}
	if m.ID <= 0 || m.ID >= 1<<53 {
		t.Errorf("ID %d is no JavaScript integer", m.ID)
	}
	// Another number, an unknown one, and one whose neighbour exists.
	if m, err := sc.Auto(t.Context(), "k2", "FC2-PPV-1234567.mp4"); err != nil || m.Title != "FC2-1234567 Cloud Study" || m.Year != 0 {
		t.Errorf("FC2: %+v %v", m, err)
	}
	if _, err := sc.Auto(t.Context(), "k3", "DEMO-125.mp4"); !errors.Is(err, ErrNoMatch) {
		t.Errorf("unknown number: %v", err)
	}
}

// Ordinary films stay with the usual sources.
func TestOwnLastForOthers(t *testing.T) {
	f, tm := newFakeOwn(t), newFake(t, keyV3)
	sc := ownScraper(t, tm, f.source(OwnMetaTube))
	if m, err := sc.Auto(t.Context(), "k1", f1Name); err != nil || m.Source != "tmdb" {
		t.Fatalf("%+v %v", m, err)
	}
	if f.paths() != "" {
		t.Fatalf("a film TMDB knows was sent on: %s", f.paths())
	}
	// Nobody else knows it: then the title must be the entry's own.
	if m, err := sc.Auto(t.Context(), "k2", "The.Quiet.Orchard.2019.1080p.mkv"); err != nil || m.Source != f.source(OwnMetaTube).ID || m.Ref != "Alpha:78" {
		t.Fatalf("last resort: %+v %v", m, err)
	}
	// Another year is another film.
	if _, err := sc.Auto(t.Context(), "k3", "The.Quiet.Orchard.1961.1080p.mkv"); !errors.Is(err, ErrNoMatch) {
		t.Errorf("1961: %v", err)
	}
	// Episodes aren't asked of a source that has films only; junk of none.
	f.reset()
	for _, n := range []string{"Some.Unknown.Show.S01E02.mkv", "VID_20230101_123456.mp4", "Paper Boats trailer.mp4"} {
		if _, err := sc.Auto(t.Context(), "k|"+n, n); !errors.Is(err, ErrNoMatch) {
			t.Errorf("%s: %v", n, err)
		}
	}
	if f.paths() != "" {
		t.Errorf("sent on: %s", f.paths())
	}
	// TMDB failing isn't TMDB finding nothing.
	tm.mu.Lock()
	tm.status = 500
	tm.mu.Unlock()
	if _, err := sc.Auto(t.Context(), "k9", "The.Quiet.Orchard.2019.mkv"); err == nil || errors.Is(err, ErrNoMatch) {
		t.Errorf("TMDB down: %v", err)
	}
	if f.paths() != "" {
		t.Errorf("sent on while TMDB was down: %s", f.paths())
	}
}

// Two different entries that fit equally: none is taken.
func TestOwnAmbiguous(t *testing.T) {
	g := Guess{Title: "Paper Boats", Kind: "movie"}
	mk := func(id, year int, title string) *cand {
		c := &cand{firstFor: map[string]bool{}, aliases: []string{"Paper Boats"}}
		c.ID, c.Kind, c.Title, c.Year = id, "movie", title, year
		return c
	}
	two := []*cand{mk(1, 2001, "AAA-111 Paper Boats"), mk(2, 2010, "BBB-222 Paper Boats")}
	scoreAll(g, two)
	if _, ok := pickOwn(g, two); ok {
		t.Error("two films of one name")
	}
	same := []*cand{mk(1, 2001, "AAA-111 Paper Boats"), mk(2, 2001, "AAA-111 Paper Boats")}
	scoreAll(g, same)
	if _, ok := pickOwn(g, same); !ok {
		t.Error("one film listed twice")
	}
	home := Guess{Title: "Home", Kind: "movie"}
	c := mk(3, 2001, "Home")
	c.aliases = nil
	one := []*cand{c}
	scoreAll(home, one)
	if _, ok := pickOwn(home, one); ok {
		t.Error("a short name without a year")
	}
}

// A usual source's film named like a part of the number isn't it.
func TestOwnNumberNotAFilm(t *testing.T) {
	f, tm := newFakeOwn(t), newFake(t, keyV3)
	tm.search["movie|ABCDEF-123"] = []tmdbResult{movie(7, "Abcdef", "Abcdef", "2001-01-01", 50)}
	tm.objects["/movie/7"] = detail("movie", 7, "Abcdef", "Abcdef", "2001-01-01")
	sc := ownScraper(t, tm, f.source(OwnMetaTube))
	if m, err := sc.Auto(t.Context(), "k", "ABCDEF-123.mp4"); !errors.Is(err, ErrNoMatch) {
		t.Errorf("%+v %v", m, err)
	}
	// Without such a source nothing changes.
	if m, err := ownScraper(t, tm).Auto(t.Context(), "k", "ABCDEF-123.mp4"); err != nil || m.ID != 7 {
		t.Errorf("before: %+v %v", m, err)
	}
}

// Search: "" never asks the user's sources (the search box uses it), "all"
// asks them for numbers and as the last, an ID asks that one alone.
func TestOwnSearch(t *testing.T) {
	f, tm := newFakeOwn(t), newFake(t, keyV3)
	src := f.source(OwnMetaTube)
	sc := ownScraper(t, tm, src)
	for _, q := range []string{"DEMO-123", "Nothing Known"} {
		if _, err := sc.Search(t.Context(), q, 0, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sc.Search(t.Context(), "La La Land", 0, "", AllSources); err != nil || f.paths() != "" {
		t.Fatalf("%v, sent on: %s", err, f.paths())
	}
	cs, err := sc.Search(t.Context(), "demo-123", 0, "", AllSources)
	if err != nil || len(cs) != 2 || cs[0].Source != src.ID || cs[0].SourceName != "Mine" || !strings.HasPrefix(cs[0].PosterURL, OwnPoster) {
		t.Fatalf("number: %+v %v", cs, err)
	}
	if b := sc.Thumb(t.Context(), strings.TrimPrefix(cs[0].PosterURL, OwnPoster)); !bytes.Equal(b, pngBytes) {
		t.Error("thumbnail")
	}
	if sc.Thumb(t.Context(), "unknown.jpg") != nil {
		t.Error("a picture no search found")
	}
	if cs, err := sc.Search(t.Context(), "Paper Boats", 0, "", AllSources); err != nil || len(cs) != 2 {
		t.Errorf("last: %+v %v", cs, err)
	}
	f.reset()
	calls := tm.calls()
	if cs, err := sc.Search(t.Context(), "La La Land", 0, "", src.ID); err != nil || len(cs) != 0 || f.paths() == "" || tm.calls() != calls {
		t.Errorf("that one alone: %+v %v", cs, err)
	}
	// The picker's first search.
	g, cs, err := sc.Suggest(t.Context(), "nas|smb://nas/v/DEMO-124.mp4", "DEMO-124.mp4")
	if err != nil || len(cs) == 0 || cs[0].Title != "DEMO-124 Tin Kites" || g.Title == "" {
		t.Errorf("suggest: %+v %v", cs, err)
	}
	f.reset()
	if _, cs, err = sc.Suggest(t.Context(), "nas|x/"+f1Name, f1Name); err != nil || len(cs) == 0 || f.paths() != "" {
		t.Errorf("suggest sent a known film on: %v %s", err, f.paths())
	}
}

// A match by hand is refreshed from its entry after a restart, and stays as
// it is when its source is gone.
func TestOwnLocked(t *testing.T) {
	f, tm := newFakeOwn(t), newFake(t, keyV3)
	src := f.source(OwnMetaTube)
	sc := ownScraper(t, tm, src)
	cs, err := sc.Search(t.Context(), "DEMO-124", 0, "", src.ID)
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	if _, err := sc.Apply(t.Context(), "k", src.ID, "movie", cs[0].ID, 0, 0); err != nil {
		t.Fatal(err)
	}
	f.items[2].Title = "Tin Kites II"
	again := ownScraper(t, tm, src)
	again.store = NewStore(sc.store.dir)
	if m, err := again.auto(t.Context(), Job{Key: "k", Name: "whatever.mkv", Force: true}); err != nil || m.Title != "DEMO-124 Tin Kites II" || !m.Locked {
		t.Errorf("refreshed: %+v %v", m, err)
	}
	gone := ownScraper(t, tm)
	gone.store = NewStore(sc.store.dir)
	if m, err := gone.auto(t.Context(), Job{Key: "k", Name: "whatever.mkv", Force: true}); err != nil || m.Title != "DEMO-124 Tin Kites II" || !m.Locked {
		t.Errorf("source gone: %+v %v", m, err)
	}
	// Without its text ID an entry can't be fetched, and another's isn't.
	if _, err := again.Fetch(t.Context(), src.ID, "movie", 12345, 0, 0); !errors.Is(err, errNotFound) {
		t.Errorf("unknown ID: %v", err)
	}
	if again.Remember(src.ID, 12345, "Alpha:demo00123") == nil {
		t.Error("an ID that isn't the entry's")
	}
}

func TestOwnJSON(t *testing.T) {
	f, tm := newFakeOwn(t), newFake(t, keyV3)
	src := f.source(OwnJSON)
	sc := ownScraper(t, tm, src)
	m, err := sc.Auto(t.Context(), "k", "Lantern.Street.S01E02.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != src.ID || m.Kind != "tv" || m.Season != 1 || m.Episode != 2 || m.EpisodeTitle != "The Second Lamp" || m.RuntimeMin != 41 || m.Still == "" || m.Rating != 10 {
		t.Errorf("episode: %+v", m)
	}
	if m.Poster == "" || m.Backdrop != "" || len(m.Cast) != 1 || m.Cast[0].Profile == "" {
		t.Errorf("pictures (another server's must be left out): %+v", m)
	}
	cs, err := sc.Search(t.Context(), "x", 0, "", src.ID)
	if err != nil || len(cs) != 2 || cs[1].PosterURL != "" {
		t.Errorf("results: %+v %v", cs, err)
	}
}

func TestOwnTest(t *testing.T) {
	f := newFakeOwn(t)
	try := func(p, tok string) (string, string, error) { return TestOwn(t.Context(), nil, f.srv.URL+p, tok) }
	if k, n, err := try("/tube", ownToken); err != nil || k != OwnMetaTube || n != "MetaTube" {
		t.Error(k, n, err)
	}
	if k, n, err := try("/json", ownToken); err != nil || k != OwnJSON || n != "Attic" {
		t.Error(k, n, err)
	}
	for _, p := range []string{"/tube", "/json"} {
		if _, _, err := try(p, "wrong"); !errors.Is(err, errOwnToken) {
			t.Error(p, err)
		}
	}
	if _, _, err := try("/other", ownToken); !errors.Is(err, errOwnUnknown) {
		t.Error("neither:", err)
	}
	f.extra = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Write([]byte("<html>a router</html>"))
		return true
	}
	if _, _, err := try("/tube", ownToken); !errors.Is(err, errOwnUnknown) {
		t.Error("a web page:", err)
	}
	if strings.Contains(f.paths(), "?DEMO") {
		t.Error("the test searched")
	}
	f.srv.Close()
	if _, _, err := try("/tube", ownToken); err == nil || strings.Contains(err.Error(), ownToken) || errors.Is(err, errOwnUnknown) {
		t.Error("nobody there:", err)
	}
}

// Nothing leaves for another host, too much isn't read, and no error tells
// the token.
func TestOwnLimits(t *testing.T) {
	f, tm := newFakeOwn(t), newFake(t, keyV3)
	var other int
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other++ }))
	defer elsewhere.Close()
	src := f.source(OwnMetaTube)
	sc := ownScraper(t, tm, src)
	ask := func() error {
		_, err := sc.Search(t.Context(), "DEMO-123", 0, "", src.ID)
		if err == nil || strings.Contains(err.Error(), ownToken) {
			t.Errorf("error: %v", err)
		}
		return err
	}
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
		return true
	}
	ask()
	if other != 0 {
		t.Error("followed to another host")
	}
	f.extra = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Write([]byte(`{"data":"`))
		w.Write(bytes.Repeat([]byte("a"), ownMaxJSON))
		return true
	}
	ask()
	f.extra = nil
	f.fail = 401
	if !errors.Is(ask(), errOwnToken) {
		t.Error("401")
	}
	f.fail = 503
	ask()
	if _, err := sc.Auto(t.Context(), "k", "DEMO-123.mp4"); err == nil || errors.Is(err, ErrNoMatch) {
		t.Errorf("a server that is down is no missing film: %v", err)
	}
	// A picture that is none.
	f.fail = 0
	f.extra = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, "/images/") {
			w.Write([]byte("<html><script>"))
			return true
		}
		return false
	}
	if m, err := sc.Auto(context.Background(), "k2", "DEMO-124.mp4"); err != nil || m.Poster != "" || m.Backdrop != "" {
		t.Errorf("pictures: %+v %v", m, err)
	}
	a, _ := url.Parse("http://nas:8080/x")
	for u, want := range map[string]bool{"http://nas:8080/y": true, "https://nas:8080/": false, "http://nas:81/": false, "http://other:8080/": false} {
		b, _ := url.Parse(u)
		if sameServer(a, b) != want {
			t.Error(u)
		}
	}
}
