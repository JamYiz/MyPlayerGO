package service

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// bgmRef is an episode of a subject, or a film (Ep 0, EpisodeID 0, !Loose).
// Loose: the number may be one counted on from the seasons before.
// EpisodeID: when set, find must match by exact episode ID and never fall back
// to another episode sharing the same number.
type bgmRef struct {
	Subject   int  `json:"subject"`
	Ep        int  `json:"ep,omitempty"`
	EpisodeID int  `json:"episodeId,omitempty"`
	Loose     bool `json:"loose,omitempty"`
}

func (r bgmRef) isFilm() bool {
	return r.Subject > 0 && r.Ep == 0 && r.EpisodeID == 0 && !r.Loose
}

func (r bgmRef) valid() bool {
	if r.Subject <= 0 {
		return false
	}
	if r.isFilm() {
		return true
	}
	return r.Ep > 0 || r.EpisodeID > 0
}

func (r bgmRef) key() string {
	if r.EpisodeID > 0 && r.Ep == 0 {
		return fmt.Sprintf("%d/id:%d", r.Subject, r.EpisodeID)
	}
	return fmt.Sprintf("%d/%d", r.Subject, r.Ep)
}

func (r bgmRef) idKey() string {
	if r.EpisodeID <= 0 {
		return ""
	}
	return fmt.Sprintf("%d/id:%d", r.Subject, r.EpisodeID)
}

func epNumberMatches(ep, sort float64, want int) bool {
	if want <= 0 {
		return false
	}
	return ep == float64(want) || sort == float64(want)
}

func (r bgmRef) findEpisode(eps []bangumi.Episode) (idx int, conflict bool) {
	if !r.valid() || r.isFilm() {
		return -1, false
	}
	if r.EpisodeID > 0 {
		idx = -1
		for i, e := range eps {
			if e.ID != r.EpisodeID {
				continue
			}
			if e.Type != 0 {
				return -1, true
			}
			if idx >= 0 {
				return -1, true
			}
			idx = i
		}
		if idx < 0 {
			return -1, true
		}
		if r.Ep > 0 && !epNumberMatches(eps[idx].Ep, eps[idx].Sort, r.Ep) {
			return -1, true
		}
		return idx, false
	}
	if r.Loose {
		return bangumi.Find(eps, r.Ep), false
	}
	return bangumi.Nth(eps, r.Ep), false
}

func (r bgmRef) find(eps []bangumi.Episode) int {
	idx, _ := r.findEpisode(eps)
	return idx
}

// bgmPending stores only public identifiers required to resolve an episode
// online via Bangumi's public API so transient failures do not drop events.
type bgmPending struct {
	Season      int `json:"season"`
	Episode     int `json:"ep"`
	EpisodeID   int `json:"episodeId"`
	SeasonBgmID int `json:"seasonSubject,omitempty"`
	ShowBgmID   int `json:"showSubject,omitempty"`
	TMDBSubject int `json:"tmdbSubject,omitempty"`
	TMDBEp      int `json:"tmdbEp,omitempty"`
}

/* ---------- Which episode it is ---------- */

type bgmIDState int

const (
	bgmIDAbsent bgmIDState = iota
	bgmIDValid
	bgmIDInvalid
)

func parsePositiveIntStrict(s string) (int, bgmIDState) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, bgmIDAbsent
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, bgmIDInvalid
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, bgmIDInvalid
	}
	return n, bgmIDValid
}

func parseOutsideID(m map[string]string, key string) (int, bgmIDState) {
	if len(m) == 0 {
		return 0, bgmIDAbsent
	}
	var found int
	state := bgmIDAbsent
	for k, v := range m {
		if !strings.EqualFold(k, key) {
			continue
		}
		n, st := parsePositiveIntStrict(v)
		switch st {
		case bgmIDAbsent:
			continue
		case bgmIDInvalid:
			return 0, bgmIDInvalid
		case bgmIDValid:
			if state == bgmIDValid && found != n {
				return 0, bgmIDInvalid
			}
			found, state = n, bgmIDValid
		}
	}
	return found, state
}

func outsideID(m map[string]string, key string) int {
	n, st := parseOutsideID(m, key)
	if st != bgmIDValid {
		return 0
	}
	return n
}

func (b *bgmService) ofMeta(m scrape.Meta) (bgmRef, bool) {
	if m.ID <= 0 {
		return bgmRef{}, false
	}
	switch m.Source {
	case "bangumi":
		if m.Kind == "tv" {
			if m.Episode <= 0 {
				return bgmRef{}, false
			}
			return bgmRef{Subject: m.ID, Ep: m.Episode, Loose: true}, true
		}
		if m.Kind == "movie" {
			return bgmRef{Subject: m.ID}, true
		}
		return bgmRef{}, false
	case "tmdb", "nfo":
		if m.Kind == "tv" {
			return b.ofTMDB(true, m.ID, m.Season, m.Episode)
		}
		if m.Kind == "movie" {
			return b.ofTMDB(false, m.ID, 0, 0)
		}
		return bgmRef{}, false
	}
	return bgmRef{}, false
}

func (b *bgmService) ofTMDB(tv bool, id, season, episode int) (bgmRef, bool) {
	if id <= 0 {
		return bgmRef{}, false
	}
	if !tv {
		s := b.tables.Get().Film(id)
		if s <= 0 {
			return bgmRef{}, false
		}
		return bgmRef{Subject: s}, true
	}
	if season <= 0 || episode <= 0 {
		return bgmRef{}, false
	}
	s, n := b.tables.Get().Show(id, season, episode)
	if s <= 0 || n <= 0 {
		return bgmRef{}, false
	}
	return bgmRef{Subject: s, Ep: n}, true
}

type bgmMatchKind int

const (
	bgmMatchNone bgmMatchKind = iota
	bgmMatchRef
	bgmMatchPending
	bgmMatchConflict
	bgmMatchRetry
)

type bgmMatch struct {
	kind    bgmMatchKind
	ref     bgmRef
	pending bgmPending
	source  string
	reason  string
}

func (b *bgmService) matchServer(o vfs.OutsideItem) bgmMatch {
	switch o.Type {
	case "Movie":
		movieBgm, movieState := parseOutsideID(o.IDs, "bangumi")
		if movieState == bgmIDInvalid {
			return bgmMatch{kind: bgmMatchConflict, source: "movie_bgm", reason: "invalid_id"}
		}
		if movieState == bgmIDValid {
			return bgmMatch{kind: bgmMatchRef, ref: bgmRef{Subject: movieBgm}, source: "movie_bgm"}
		}
		if tmdbID, tmdbState := parseOutsideID(o.IDs, "tmdb"); tmdbState == bgmIDValid {
			if r, ok := b.ofTMDB(false, tmdbID, 0, 0); ok {
				return bgmMatch{kind: bgmMatchRef, ref: r, source: "movie_tmdb"}
			}
		}
		return bgmMatch{kind: bgmMatchNone, source: "movie", reason: "unmatched"}
	case "Episode":
		if o.Season <= 0 || o.Episode <= 0 {
			return bgmMatch{kind: bgmMatchNone, source: "episode", reason: "invalid_number"}
		}
		epBgmID, epState := parseOutsideID(o.IDs, "bangumi")
		seasonBgmID, seasonState := parseOutsideID(o.SeasonIDs, "bangumi")
		showBgmID, showState := parseOutsideID(o.Show, "bangumi")
		showTMDB, _ := parseOutsideID(o.Show, "tmdb")

		// Explicitly provided malformed IDs must be rejected as conflicts rather than
		// silently falling back to ordinal matching.
		if epState == bgmIDInvalid {
			return bgmMatch{kind: bgmMatchConflict, source: "episode_id", reason: "invalid_episode_id"}
		}
		if seasonState == bgmIDInvalid {
			return bgmMatch{kind: bgmMatchConflict, source: "season_id", reason: "invalid_season_id"}
		}

		tmdbSubject, tmdbEp := 0, 0
		if showTMDB > 0 {
			tmdbSubject, tmdbEp = b.tables.Get().Show(showTMDB, o.Season, o.Episode)
			if tmdbSubject <= 0 || tmdbEp <= 0 {
				tmdbSubject, tmdbEp = 0, 0
			}
		}

		// For S02+, distinguish "show lookup failed" from "show lookup succeeded with no ID":
		// if the show lookup failed, we cannot tell whether seasonBgmID reused S01's ID.
		showUnknownOnLaterSeason := o.Season > 1 && o.ShowFetchFailed
		seasonReusedShow := o.Season > 1 && seasonBgmID > 0 && showBgmID > 0 && seasonBgmID == showBgmID
		reliableSeasonID := seasonBgmID
		if seasonReusedShow || showUnknownOnLaterSeason {
			reliableSeasonID = 0
		}

		// 1. Emby Episode Bangumi ID. Never silently degrade to ep-number matching.
		if epState == bgmIDValid {
			if reliableSeasonID > 0 {
				if tmdbSubject > 0 && tmdbSubject != reliableSeasonID {
					return bgmMatch{
						kind: bgmMatchPending,
						pending: bgmPending{
							Season:      o.Season,
							Episode:     o.Episode,
							EpisodeID:   epBgmID,
							SeasonBgmID: reliableSeasonID,
							ShowBgmID:   showBgmID,
							TMDBSubject: tmdbSubject,
							TMDBEp:      tmdbEp,
						},
						source: "episode_id",
					}
				}
				epNum := o.Episode
				if tmdbSubject == reliableSeasonID && tmdbEp > 0 {
					epNum = tmdbEp
				}
				return bgmMatch{
					kind:   bgmMatchRef,
					ref:    bgmRef{Subject: reliableSeasonID, Ep: epNum, EpisodeID: epBgmID},
					source: "episode_id",
				}
			}
			return bgmMatch{
				kind: bgmMatchPending,
				pending: bgmPending{
					Season:      o.Season,
					Episode:     o.Episode,
					EpisodeID:   epBgmID,
					ShowBgmID:   showBgmID,
					TMDBSubject: tmdbSubject,
					TMDBEp:      tmdbEp,
				},
				source: "episode_id",
			}
		}

		// 2. Emby Season Bangumi ID.
		if reliableSeasonID > 0 {
			if tmdbSubject > 0 && tmdbSubject != reliableSeasonID {
				// Without an episode ID, only a known split can explain a different subject.
				first, _ := b.tables.Get().Show(showTMDB, o.Season, 1)
				if first != reliableSeasonID || tmdbEp == o.Episode {
					return bgmMatch{kind: bgmMatchConflict, source: "season_id", reason: "season_tmdb_mismatch"}
				}
				return bgmMatch{kind: bgmMatchRef, ref: bgmRef{Subject: tmdbSubject, Ep: tmdbEp}, source: "tmdb"}
			}
			epNum := o.Episode
			if tmdbSubject == reliableSeasonID && tmdbEp > 0 {
				epNum = tmdbEp
			}
			return bgmMatch{
				kind:   bgmMatchRef,
				ref:    bgmRef{Subject: reliableSeasonID, Ep: epNum},
				source: "season_id",
			}
		}

		// On S02+, if the series lookup failed and no independent episode/TMDB evidence
		// exists, stop instead of inferring from an unverified season subject.
		if showUnknownOnLaterSeason && tmdbSubject == 0 {
			return bgmMatch{kind: bgmMatchRetry, source: "season_id", reason: "show_fetch_failed"}
		}

		// 3. TMDB series ID + season + episode.
		if tmdbSubject > 0 && tmdbEp > 0 {
			return bgmMatch{
				kind:   bgmMatchRef,
				ref:    bgmRef{Subject: tmdbSubject, Ep: tmdbEp},
				source: "tmdb",
			}
		}

		// 4. Series Bangumi ID alone: strictly S01 with valid positive episode.
		if o.Season == 1 {
			if showState == bgmIDInvalid {
				return bgmMatch{kind: bgmMatchConflict, source: "series_s1", reason: "invalid_show_id"}
			}
			if showBgmID > 0 {
				return bgmMatch{
					kind:   bgmMatchRef,
					ref:    bgmRef{Subject: showBgmID, Ep: o.Episode},
					source: "series_s1",
				}
			}
		}
		if seasonReusedShow {
			return bgmMatch{kind: bgmMatchConflict, source: "season_id", reason: "season_reused_s1"}
		}
		return bgmMatch{kind: bgmMatchNone, source: "episode", reason: "unmatched"}
	}
	return bgmMatch{kind: bgmMatchNone, source: "other", reason: "unmatched"}
}

func (b *bgmService) ofServer(o vfs.OutsideItem) (bgmRef, bool) {
	m := b.matchServer(o)
	if m.kind != bgmMatchRef || !m.ref.valid() {
		return bgmRef{}, false
	}
	return m.ref, true
}

func bgmSource(s string) string {
	if s == "" {
		return "queue"
	}
	return s
}

func logServerMatchSkip(o vfs.OutsideItem, m bgmMatch) {
	if o.Type != "Episode" && o.Type != "Movie" {
		return
	}
	result := "unmatched"
	switch m.kind {
	case bgmMatchConflict:
		result = "conflict"
	case bgmMatchRetry:
		result = "retry"
	}
	if o.Type == "Episode" {
		log.Printf("bangumi: match source=%s S%02dE%02d ep_id=%d season_subject=%d show_subject=%d result=%s",
			bgmSource(m.source), o.Season, o.Episode,
			outsideID(o.IDs, "bangumi"), outsideID(o.SeasonIDs, "bangumi"), outsideID(o.Show, "bangumi"), result)
	} else {
		log.Printf("bangumi: match source=%s subject=%d result=%s", bgmSource(m.source), outsideID(o.IDs, "bangumi"), result)
	}
}

func fillServerSeasons(srv store.MountServer, items []vfs.OutsideItem) {
	if srv.ID == "" || !vfs.IsMediaServer(srv.Protocol) || srv.Protocol == "Plex" || srv.Protocol == vfs.Feiniu {
		return
	}
	type key struct {
		seasonID string
		showID   string
		season   int
	}
	cache := map[key]map[string]string{}
	for i := range items {
		o := &items[i]
		if o.Type != "Episode" || o.Season <= 0 || o.SeasonID == "" || len(o.SeasonIDs) > 0 {
			continue
		}
		k := key{seasonID: o.SeasonID, showID: o.ShowID, season: o.Season}
		if ids, ok := cache[k]; ok {
			o.SeasonIDs = ids
			continue
		}
		ids, err := vfs.MediaServerSeasonIDs(srv, o.SeasonID, o.ShowID, o.Season)
		if err != nil {
			cache[k] = nil
			continue // preserve already-fetched episode evidence
		}
		cache[k] = ids
		o.SeasonIDs = ids
	}
}

type bgmResolveOutcome int

const (
	bgmResolveOK bgmResolveOutcome = iota
	bgmResolveUnmatched
	bgmResolveConflict
)

func (b *bgmService) resolvePending(ctx context.Context, p bgmPending, epsCache map[int][]bangumi.Episode) (bgmRef, bgmResolveOutcome, error) {
	if p.EpisodeID <= 0 || p.Season <= 0 || p.Episode <= 0 {
		return bgmRef{}, bgmResolveUnmatched, nil
	}
	fetchPublic := func(subject int) ([]bangumi.Episode, error) {
		if eps, ok := epsCache[subject]; ok {
			return eps, nil
		}
		eps, err := b.cl.Episodes(ctx, "", subject, false)
		if err != nil {
			return nil, err
		}
		epsCache[subject] = eps
		return eps, nil
	}

	// Case 1: Both reliable season subject and episode ID exist, but TMDB maps elsewhere.
	// Agreement between episode and season beats an outdated TMDB table; otherwise
	// split-cour requires mutual confirmation from TMDB and public /v0/episodes/{id}.
	if p.SeasonBgmID > 0 {
		eps, err := fetchPublic(p.SeasonBgmID)
		if err != nil && bangumi.Again(err) {
			return bgmRef{}, bgmResolveUnmatched, err
		}
		if err == nil {
			candidate := bgmRef{Subject: p.SeasonBgmID, Ep: p.Episode, EpisodeID: p.EpisodeID}
			if idx, _ := candidate.findEpisode(eps); idx >= 0 {
				return candidate, bgmResolveOK, nil
			}
		}
		if p.TMDBSubject <= 0 || p.TMDBEp <= 0 || p.TMDBSubject == p.SeasonBgmID {
			return bgmRef{}, bgmResolveConflict, nil
		}
		info, err := b.cl.EpisodeInfo(ctx, p.EpisodeID)
		if err != nil {
			if bangumi.Again(err) {
				return bgmRef{}, bgmResolveUnmatched, err
			}
			return bgmRef{}, bgmResolveUnmatched, nil
		}
		if info.ID != p.EpisodeID || info.Subject != p.TMDBSubject || info.Type != 0 {
			return bgmRef{}, bgmResolveConflict, nil
		}
		if !epNumberMatches(info.Ep, info.Sort, p.TMDBEp) && !epNumberMatches(info.Ep, info.Sort, p.Episode) {
			return bgmRef{}, bgmResolveConflict, nil
		}
		return bgmRef{Subject: p.TMDBSubject, Ep: p.TMDBEp, EpisodeID: p.EpisodeID}, bgmResolveOK, nil
	}

	// Case 2: Episode ID without reliable season subject.
	info, err := b.cl.EpisodeInfo(ctx, p.EpisodeID)
	if err != nil {
		if bangumi.Again(err) {
			return bgmRef{}, bgmResolveUnmatched, err
		}
		return bgmRef{}, bgmResolveUnmatched, nil
	}
	if info.ID != p.EpisodeID || info.Subject <= 0 || info.Type != 0 {
		return bgmRef{}, bgmResolveConflict, nil
	}
	if p.Season > 1 && p.ShowBgmID > 0 && info.Subject == p.ShowBgmID && p.TMDBSubject != info.Subject {
		return bgmRef{}, bgmResolveConflict, nil
	}
	if p.TMDBSubject > 0 && p.TMDBSubject != info.Subject {
		return bgmRef{}, bgmResolveConflict, nil
	}
	epNum := p.Episode
	if p.TMDBSubject == info.Subject && p.TMDBEp > 0 {
		if epNumberMatches(info.Ep, info.Sort, p.TMDBEp) {
			epNum = p.TMDBEp
		} else if !epNumberMatches(info.Ep, info.Sort, p.Episode) {
			return bgmRef{}, bgmResolveConflict, nil
		}
	} else if !epNumberMatches(info.Ep, info.Sort, p.Episode) {
		return bgmRef{}, bgmResolveConflict, nil
	}
	return bgmRef{Subject: info.Subject, Ep: epNum, EpisodeID: p.EpisodeID}, bgmResolveOK, nil
}
