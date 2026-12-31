package service

import (
	"strconv"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// Only Bangumi requires the season's own IDs. Fetch each season once per
// manual batch, keeping the lookup out of Trakt-only playback.
func fillBgmSeasons(srv store.MountServer, eps []vfs.OutsideItem) {
	type key struct {
		show, id string
		number   int
	}
	cache := make(map[key]map[string]string)
	for i := range eps {
		e := &eps[i]
		if e.Type != "Episode" || e.SeasonID == "" || e.SeasonIDs != nil {
			continue
		}
		k := key{e.ShowID, e.SeasonID, e.Season}
		ids, ok := cache[k]
		if !ok {
			ids, _ = vfs.MediaServerSeasonIDs(srv, k.id, k.show, k.number)
			cache[k] = ids
		}
		e.SeasonIDs = ids
	}
}

func bgmWithSeason(srv store.MountServer, o vfs.OutsideItem) vfs.OutsideItem {
	eps := []vfs.OutsideItem{o}
	fillBgmSeasons(srv, eps)
	return eps[0]
}

// A missing ID allows other evidence. A malformed explicit ID does not.
func bgmProviderID(ids map[string]string) (int, bool) {
	raw, ok := ids["bangumi"]
	if !ok {
		return 0, true
	}
	n, err := strconv.Atoi(raw)
	return n, err == nil && n > 0 && strconv.Itoa(n) == raw
}

func (b *bgmService) serverEpisode(o vfs.OutsideItem) (bgmRef, bool) {
	if o.Season <= 0 || o.Episode <= 0 {
		return bgmRef{}, false
	}
	ep, epOK := bgmProviderID(o.IDs)
	season, seasonOK := bgmProviderID(o.SeasonIDs)
	show, showOK := bgmProviderID(o.Show)
	if !epOK || !seasonOK || !showOK {
		return bgmRef{}, false
	}
	if o.Season > 1 && season == show {
		season = 0
	}
	tmdb, err := strconv.Atoi(o.Show["tmdb"])
	var r bgmRef
	if err == nil && tmdb > 0 {
		r, _ = b.ofTMDB(true, tmdb, o.Season, o.Episode)
	}
	if r.Subject != 0 {
		// TMDB may put two Bangumi subjects in one season. Trust the split
		// only when the season tag identifies its first part.
		if season != 0 && season != r.Subject {
			first, _ := b.tables.Get().Show(tmdb, o.Season, 1)
			if first != season || r.Ep == o.Episode {
				return bgmRef{}, false
			}
		}
	} else {
		if season == 0 && o.Season == 1 {
			season = show
		}
		if season == 0 {
			return bgmRef{}, false
		}
		r = bgmRef{Subject: season, Ep: o.Episode}
	}
	r.EpisodeID = ep
	return r, true
}
