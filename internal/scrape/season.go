package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Uses reports whether a source is switched on and ready.
func (sc *Scraper) Uses(id string) bool {
	c := sc.config()
	if !slices.Contains(c.Providers, id) {
		return false
	}
	_, err := sc.provider(c, id)
	return err == nil
}

// Known are an entry's details if they were ever fetched, however old.
func (sc *Scraper) Known(source, kind string, id int) (Meta, bool) {
	return sc.store.getDetail(source, kind, id, 0)
}

// SeasonEpisode is an episode of a season as TMDB lists it. Still is the name
// StillImage takes.
type SeasonEpisode struct {
	N          int    `json:"n"`
	Title      string `json:"title,omitempty"`
	Overview   string `json:"overview,omitempty"`
	Air        string `json:"air,omitempty"`
	Still      string `json:"still,omitempty"`
	RuntimeMin int    `json:"runtimeMin,omitempty"`
}

type seasonFile struct {
	At   int64           `json:"at"` // unix ms
	Lang string          `json:"lang"`
	List []SeasonEpisode `json:"list"`
}

// seasonTTL: what airs gets its titles and pictures from day to day.
const seasonTTL = 12 * time.Hour

// SeasonEpisodes are the episodes of a show's season on TMDB, with one
// request, kept for half a day (for longer while TMDB can't be reached).
func (sc *Scraper) SeasonEpisodes(ctx context.Context, id, season int) ([]SeasonEpisode, error) {
	c, err := sc.tmdb()
	if err != nil {
		return nil, err
	}
	file := filepath.Join(sc.store.itemsDir(), "tmdb-tv-"+strconv.Itoa(id)+"-season-"+strconv.Itoa(season)+".json")
	var kept seasonFile
	if b, err := os.ReadFile(file); err != nil || json.Unmarshal(b, &kept) != nil || kept.Lang != c.cfg.Language {
		kept = seasonFile{}
	}
	if kept.At > 0 && sc.nowMs()-kept.At < seasonTTL.Milliseconds() {
		return kept.List, nil
	}
	var body struct {
		Episodes []struct {
			tmdbEpisode
			N   int    `json:"episode_number"`
			Air string `json:"air_date"`
		} `json:"episodes"`
	}
	if err := c.get(ctx, fmt.Sprintf("/tv/%d/season/%d", id, season), url.Values{"language": {c.cfg.Language}}, &body); err != nil {
		if kept.At > 0 {
			return kept.List, nil
		}
		return nil, err
	}
	kept = seasonFile{At: sc.nowMs(), Lang: c.cfg.Language, List: []SeasonEpisode{}}
	for _, e := range body.Episodes {
		s := SeasonEpisode{N: e.N, Title: e.Name, Overview: e.Overview, Air: e.Air, RuntimeMin: e.Runtime}
		if n := strings.TrimPrefix(e.StillPath, "/"); reStill.MatchString(n) {
			s.Still = n
		}
		kept.List = append(kept.List, s)
	}
	if b, err := json.Marshal(kept); err == nil {
		_ = writeAtomic(file, b)
	}
	return kept.List, nil
}
