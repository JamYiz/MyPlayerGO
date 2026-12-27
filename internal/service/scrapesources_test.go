package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

const sourceToken = "scrape-secret-token"

// fakeSource speaks our interface and knows one film.
func fakeSource(t *testing.T) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sourceToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		film := `{"id":"boats","number":"DEMO-123","title":"Paper Boats","year":2021,"poster":"p.png"}`
		switch r.URL.Path {
		case "/info":
			_, _ = io.WriteString(w, `{"api":"myplayergo-source","version":1,"name":"Attic"}`)
		case "/search":
			_, _ = io.WriteString(w, `{"results":[`+film+`]}`)
		case "/details":
			_, _ = io.WriteString(w, film)
		case "/p.png":
			_, _ = io.WriteString(w, "\x89PNG\r\n\x1a\n picture")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func sourcesOf(a *AppAPI) (names []string, tokens map[string]string) {
	s := a.store.Snapshot().Settings
	for _, x := range s.ScrapeSources {
		n := sourceTitle(x)
		if x.Off {
			n += " off"
		}
		names = append(names, n)
	}
	return names, s.ScrapeTokens
}

func TestScrapeSourcesList(t *testing.T) {
	one, two := fakeSource(t), fakeSource(t)
	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		want := func(step string, names ...string) {
			t.Helper()
			if got, _ := sourcesOf(a); !slices.Equal(got, names) {
				t.Fatalf("%s: %v, want %v", step, got, names)
			}
		}
		for _, bad := range [][2]string{{"", sourceToken}, {"http://me:pw@" + one.URL[7:], sourceToken}, {one.URL, "wrong"}} {
			if a.MetaSourceSave("", "", bad[0], bad[1]) == nil {
				t.Errorf("%v was kept", bad)
			}
		}
		want("nothing kept")
		_ = a.meta().store.Put("k0", scrape.Meta{Source: "tmdb", ID: 1, Kind: "movie"})
		must(a.MetaSourceSave("", "", one.URL+"/", sourceToken))
		must(a.MetaSourceSave("", "Second", two.URL, sourceToken))
		want("added", "Attic", "Second")
		if a.MetaSourceSave("", "", one.URL, sourceToken) == nil {
			t.Error("one address twice")
		}
		st := a.store.Snapshot().Settings
		id := st.ScrapeSources[1].ID
		must(a.MetaSourceUp(id))
		must(a.MetaSourceUp(id))
		want("moved", "Second", "Attic")
		must(a.MetaSourceSwitch(id, false))
		want("off", "Second off", "Attic")
		if o := ownSources(a.store.Snapshot().Settings); len(o) != 1 || o[0].Name != "Attic" || o[0].Token != sourceToken {
			t.Errorf("asked: %+v", o)
		}
		// A page saving all settings from before changes none of it.
		st.ScrapeSources, st.ScrapeTokens, st.Theme = nil, nil, "dark"
		must(a.SaveSettings(st))
		want("saved by a page", "Second off", "Attic")
		// Neither does a reset.
		if _, err := a.SettingsReset("library"); err != nil {
			t.Fatal(err)
		}
		want("reset", "Second off", "Attic")
		must(a.MetaSourceSave(id, "Renamed", two.URL, sourceToken))
		want("renamed", "Renamed off", "Attic")
		must(a.MetaSourceRemove(id))
		want("removed", "Attic")
		if _, tok := sourcesOf(a); len(tok) != 1 || tok[one.URL] != sourceToken {
			t.Errorf("tokens: %d", len(tok))
		}
		// An agent neither reads nor changes them.
		for _, x := range agentSettings {
			if x.Key == "scrapeSources" || x.Key == "scrapeTokens" {
				t.Error("agents see", x.Key)
			}
		}
		// The match picker gets pictures through this app only.
		s, err := a.MetaSuggest("nas|smb://nas/v/DEMO-123.mp4", "DEMO-123.mp4")
		if err != nil || len(s.Candidates) == 0 || !strings.HasPrefix(s.Candidates[0].PosterURL, a.gateway.BaseURL+"/meta/thumb/") {
			t.Fatalf("suggested: %+v %v", s, err)
		}
		resp, err := http.Get(s.Candidates[0].PosterURL)
		if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" {
			t.Errorf("picture: %v %v", resp, err)
		} else {
			resp.Body.Close()
		}
	})
}

// The list and matches by hand reach the account's other PCs, the token
// none; a version that knows neither loses neither.
func TestScrapeSourcesSync(t *testing.T) {
	src := fakeSource(t)
	dav, port := testDav(t)
	film := "smb://nas/movies/DEMO-123.mkv"
	server := store.MountServer{ID: "srv-1", Name: "NAS", Protocol: "SMB", Host: "nas", Path: "movies"}
	give := func(pc *testPC) {
		_ = pc.a.store.Update(func(s *store.State) { s.Servers = []store.MountServer{server} })
	}
	var id string
	a := newTestPC(t, "Alice", port)
	give(a)
	a.run(func(a *AppAPI) {
		if err := a.MetaSourceSave("", "", src.URL, sourceToken); err != nil {
			t.Fatal(err)
		}
		id = a.store.Snapshot().Settings.ScrapeSources[0].ID
		cs, err := a.MetaSearch("DEMO-123", 0, "", id)
		if err != nil || len(cs) != 1 {
			t.Fatal(cs, err)
		}
		if _, err := a.MetaApply("srv-1|"+film, id, "movie", cs[0].ID, 0, 0); err != nil {
			t.Fatal(err)
		}
	})
	a.sync(t)
	noToken := func(step string) {
		t.Helper()
		files := accountFiles(t, dav)
		if len(files) != 1 {
			t.Fatalf("%s: %v", step, files)
		}
		raw, _ := os.ReadFile(filepath.Join(dav, "shared", files[0]))
		if strings.Contains(string(raw), sourceToken) || strings.Contains(string(raw), "scrapeTokens") {
			t.Fatalf("%s: the token is in the account's file", step)
		}
		if !strings.Contains(string(raw), src.URL) || !strings.Contains(string(raw), `"boats"`) {
			t.Fatalf("%s: the source or its match is gone from the account's file", step)
		}
	}
	noToken("first PC")
	join := func(name string) *testPC {
		pc := newTestPC(t, name, port)
		give(pc)
		_ = pc.a.store.Update(func(s *store.State) {
			p, _ := a.a.activeProfile()
			s.Profiles[0].SyncID = p.SyncID
		})
		return pc
	}

	// v0.2.2 and older: neither the section nor the source is known there.
	all := syncSections
	old := join("Old")
	syncSections = slices.DeleteFunc(slices.Clone(all), func(d syncSectionDef) bool { return d.name == "scrapeSources" })
	defer func() { syncSections = all }()
	old.sync(t)
	old.run(func(a *AppAPI) {
		s := a.store.Snapshot().Settings
		s.Theme, s.ScrapeProviders = "dark", []string{"bangumi", "tmdb"}
		_ = a.SaveSettings(s)
	})
	old.sync(t)
	old.sync(t)
	syncSections = all
	old.run(func(a *AppAPI) {
		if len(a.store.Snapshot().Settings.ScrapeSources) != 0 {
			t.Error("the older version took the list")
		}
	})
	noToken("older version")

	b := join("Bob")
	b.sync(t)
	b.run(func(a *AppAPI) {
		s := a.store.Snapshot().Settings
		if len(s.ScrapeSources) != 1 || s.ScrapeSources[0].ID != id || len(s.ScrapeTokens) != 0 || s.Theme != "dark" {
			t.Fatalf("second PC: %+v", s.ScrapeSources)
		}
		if _, ok := a.meta().store.Get("srv-1|" + film); ok {
			t.Error("matched without the token")
		}
		// The token is entered here: the match follows with the next sync.
		if err := a.MetaSourceSave(id, "Attic", src.URL, sourceToken); err != nil {
			t.Fatal(err)
		}
	})
	b.sync(t)
	b.run(func(a *AppAPI) {
		m, ok := a.meta().store.Get("srv-1|" + film)
		if !ok || !m.Locked || m.Ref != "boats" || m.Title != "DEMO-123 Paper Boats" {
			t.Errorf("second PC's match: %+v", m)
		}
		if v := a.meta().view(a, "k", m); v.SourceName != "Attic" {
			t.Errorf("source: %q", v.SourceName)
		}
	})
	noToken("second PC")
	a.sync(t)
	a.run(func(a *AppAPI) {
		if n, tok := sourcesOf(a); len(n) != 1 || tok[src.URL] != sourceToken {
			t.Errorf("first PC after all: %v", n)
		}
		if err := a.MetaSourceRemove(id); err != nil {
			t.Fatal(err)
		}
	})
	a.sync(t)
	b.sync(t)
	b.run(func(a *AppAPI) {
		if n, _ := sourcesOf(a); len(n) != 0 {
			t.Errorf("removed on one PC, still on the other: %v", n)
		}
	})
}

// What an account's file claims to be a source isn't taken as given, and a
// token goes only to the address it was entered for.
func TestScrapeSourcesUntrusted(t *testing.T) {
	good := store.ScrapeSource{ID: "x0123456789", Name: "Good", Kind: "json", URL: "http://nas:8080"}
	s := store.SoftwareSettings{ScrapeTokens: map[string]string{"http://nas:8080": sourceToken}}
	for _, x := range []store.ScrapeSource{
		{ID: `..\..\x`, Kind: "json", URL: "http://nas:1"},
		{ID: "tmdb", Kind: "json", URL: "http://nas:2"},
		{ID: "x0123456780", Kind: "json", URL: "file:///etc"},
		{ID: "x0123456781", Kind: "other", URL: "http://nas:3"},
	} {
		s.ScrapeSources = append(s.ScrapeSources, x)
	}
	s.ScrapeSources = append(s.ScrapeSources, good, store.ScrapeSource{ID: "x0123456782", Kind: "json", URL: "http://moved:8080"})
	o := ownSources(s)
	if len(o) != 2 || o[0].Name != "Good" || o[0].Token != sourceToken || o[1].Token != "" || o[1].Name != "moved:8080" {
		t.Errorf("%+v", o)
	}
}
