package service

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

// 自定义刮削源: servers the user names by their address (scrape/own.go). The
// list belongs to the account and is synced; the tokens stay on this PC, by
// address, and reach no log, no error and no sync file.

const maxScrapeSources = 10

// ownSources are the ones switched on, as the scraper takes them.
func ownSources(s store.SoftwareSettings) []scrape.OwnSource {
	var out []scrape.OwnSource
	for _, x := range s.ScrapeSources {
		// The list may come from the account's file: nothing is taken as given.
		if x.Off || !scrape.ValidOwnID(x.ID) || x.URL == "" || scrape.CleanOwnURL(x.URL) != x.URL ||
			x.Kind != scrape.OwnMetaTube && x.Kind != scrape.OwnJSON || len(out) >= maxScrapeSources {
			continue
		}
		out = append(out, scrape.OwnSource{ID: x.ID, Name: sourceTitle(x), Kind: x.Kind, URL: x.URL, Token: s.ScrapeTokens[x.URL]})
	}
	return out
}

// sourceTitle is a source's name, or its host without one.
func sourceTitle(x store.ScrapeSource) string {
	if x.Name != "" {
		return x.Name
	}
	if u, err := url.Parse(x.URL); err == nil && u.Host != "" {
		return u.Host
	}
	return x.ID
}

// sourceName is what the user calls the source of a match, "" for the
// usual ones and those that are gone.
func (a *AppAPI) sourceName(id string) string {
	if !scrape.ValidOwnID(id) {
		return ""
	}
	for _, x := range a.store.Snapshot().Settings.ScrapeSources {
		if x.ID == id {
			return sourceTitle(x)
		}
	}
	return ""
}

// ownPosters gives candidates of the user's own sources pictures the pages
// can show: through this app, never from the server itself.
func (a *AppAPI) ownPosters(cs []scrape.Candidate) []scrape.Candidate {
	for i := range cs {
		if name, ok := strings.CutPrefix(cs[i].PosterURL, scrape.OwnPoster); ok {
			cs[i].PosterURL = a.gateway.BaseURL + "/meta/thumb/" + url.PathEscape(name)
		}
	}
	return cs
}

func (a *AppAPI) handleOwnThumb(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	b := a.meta().sc.Thumb(ctx, strings.TrimPrefix(r.URL.Path, "/meta/thumb/"))
	if b == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(b))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=600")
	_, _ = w.Write(b)
}

// ScrapeSourceTest is what the server at an address said.
type ScrapeSourceTest struct {
	URL  string `json:"url"`  // the address as it is kept
	Kind string `json:"kind"` // "metatube" or "json"
	Name string `json:"name"` // what it calls itself, "" if it doesn't say
}

// MetaSourceTest asks an address which interface it speaks and whether it
// takes the token. Nothing is kept, and nothing searched for.
func (a *AppAPI) MetaSourceTest(address, token string) (ScrapeSourceTest, error) {
	u := scrape.CleanOwnURL(address)
	if u == "" {
		return ScrapeSourceTest{}, errors.New(i18n.T("svc.err.sourceAddress"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	kind, name, err := scrape.TestOwn(ctx, nil, u, strings.TrimSpace(token))
	if err != nil {
		return ScrapeSourceTest{}, err
	}
	return ScrapeSourceTest{URL: u, Kind: kind, Name: name}, nil
}

// MetaSourceSave checks a source and adds it (id "") or changes the one with
// that ID.
func (a *AppAPI) MetaSourceSave(id, name, address, token string) error {
	u := scrape.CleanOwnURL(address)
	for _, x := range a.store.Snapshot().Settings.ScrapeSources {
		if u != "" && x.URL == u && x.ID != id {
			return errors.New(i18n.T("svc.err.sourceTwice"))
		}
	}
	t, err := a.MetaSourceTest(address, token)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = t.Name
	}
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	return a.changeSources(true, func(s *store.SoftwareSettings) error {
		n := store.ScrapeSource{ID: id, Name: name, Kind: t.Kind, URL: t.URL}
		if id == "" {
			if len(s.ScrapeSources) >= maxScrapeSources {
				return errors.New(i18n.T("svc.err.sourceMany", maxScrapeSources))
			}
			n.ID = scrape.OwnID(t.URL)
			// A source that moved keeps its ID; its old address may be used again.
			for i := 1; slices.ContainsFunc(s.ScrapeSources, func(x store.ScrapeSource) bool { return x.ID == n.ID }); i++ {
				n.ID = scrape.OwnID(t.URL + "#" + strings.Repeat("+", i))
			}
			s.ScrapeSources = append(s.ScrapeSources, n)
		} else {
			i := sourceAt(*s, id)
			if i < 0 {
				return errors.New(i18n.T("svc.err.sourceGone"))
			}
			n.Off = s.ScrapeSources[i].Off
			s.ScrapeSources[i] = n
		}
		if tok := strings.TrimSpace(token); tok != "" {
			s.ScrapeTokens[t.URL] = tok
		} else {
			delete(s.ScrapeTokens, t.URL)
		}
		return nil
	})
}

// MetaSourceRemove takes a source away. What it matched stays.
func (a *AppAPI) MetaSourceRemove(id string) error {
	return a.changeSources(false, func(s *store.SoftwareSettings) error {
		s.ScrapeSources = slices.DeleteFunc(s.ScrapeSources, func(x store.ScrapeSource) bool { return x.ID == id })
		return nil
	})
}

// MetaSourceSwitch switches a source on or off.
func (a *AppAPI) MetaSourceSwitch(id string, on bool) error {
	return a.changeSources(on, func(s *store.SoftwareSettings) error {
		i := sourceAt(*s, id)
		if i < 0 {
			return errors.New(i18n.T("svc.err.sourceGone"))
		}
		s.ScrapeSources[i].Off = !on
		return nil
	})
}

// MetaSourceUp moves a source one place forward among the user's own.
func (a *AppAPI) MetaSourceUp(id string) error {
	return a.changeSources(false, func(s *store.SoftwareSettings) error {
		if i := sourceAt(*s, id); i > 0 {
			l := s.ScrapeSources
			l[i-1], l[i] = l[i], l[i-1]
		}
		return nil
	})
}

func sourceAt(s store.SoftwareSettings, id string) int {
	return slices.IndexFunc(s.ScrapeSources, func(x store.ScrapeSource) bool { return x.ID == id })
}

// changeSources saves a change of the list and tells every window. retry:
// the files that found no match are tried again. Tokens of addresses no
// source has any more are dropped.
func (a *AppAPI) changeSources(retry bool, change func(s *store.SoftwareSettings) error) error {
	var failed error
	err := a.store.Update(func(st *store.State) {
		s := st.Settings
		s.ScrapeSources = slices.Clone(s.ScrapeSources)
		if s.ScrapeTokens = maps.Clone(s.ScrapeTokens); s.ScrapeTokens == nil {
			s.ScrapeTokens = map[string]string{}
		}
		if failed = change(&s); failed != nil {
			return
		}
		maps.DeleteFunc(s.ScrapeTokens, func(u, _ string) bool {
			return !slices.ContainsFunc(s.ScrapeSources, func(x store.ScrapeSource) bool { return x.URL == u })
		})
		st.Settings = s
	})
	if failed != nil {
		return failed
	}
	if err != nil {
		return err
	}
	if retry {
		_, _ = a.meta().store.ClearFailures()
	}
	SettingsChangedEvent.Broadcast(a.settingsState())
	a.settingsChanged("")
	return nil
}
