package vfs

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

// SeriesRef is a series of a media server with what tells which one it is.
type SeriesRef struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Original string `json:"original,omitempty"`
	Year     int    `json:"year,omitempty"`
	TMDB     int    `json:"tmdb,omitempty"`
	Bangumi  int    `json:"bangumi,omitempty"`
	// Seasons are those the server has; nil where its list doesn't say.
	Seasons []SeasonRef `json:"seasons"`
}

type SeasonRef struct {
	ID      string `json:"id"`
	N       int    `json:"n"`
	Bangumi int    `json:"bangumi,omitempty"`
}

// seriesPage is how many series and seasons one request asks for: all of
// nearly every library.
const seriesPage = 5000

// MediaServerSeriesIndex lists all series of a server with their IDs
// elsewhere, with as few requests as its API allows.
func MediaServerSeriesIndex(srv store.MountServer) ([]SeriesRef, error) {
	switch srv.Protocol {
	case "Plex":
		return plexSeriesIndex(srv)
	case Feiniu:
		return fnSeriesIndex(srv)
	}
	type item struct {
		ID           string            `json:"Id"`
		Type         string            `json:"Type"`
		Name         string            `json:"Name"`
		Original     string            `json:"OriginalTitle"`
		Year         int               `json:"ProductionYear"`
		SeriesID     string            `json:"SeriesId"`
		Index        int               `json:"IndexNumber"`
		LocationType string            `json:"LocationType"`
		IDs          map[string]string `json:"ProviderIds"`
	}
	var all []item
	err := mbCall(srv, func(s mbSession) error {
		all = nil
		for {
			q := url.Values{"IncludeItemTypes": {"Series,Season"}, "Recursive": {"true"}, "Fields": {"ProviderIds,OriginalTitle,ProductionYear"},
				"EnableImages": {"false"}, "EnableUserData": {"false"}, "SortBy": {"SortName"}, "Limit": {strconv.Itoa(seriesPage)}, "StartIndex": {strconv.Itoa(len(all))}}
			var page struct {
				Items []item `json:"Items"`
			}
			if err := mbGetJSON(srv, s, fmt.Sprintf("%s/Users/%s/Items?%s", mbBase(srv), s.userID, q.Encode()), &page); err != nil {
				return err
			}
			all = append(all, page.Items...)
			if len(page.Items) < seriesPage {
				return nil
			}
		}
	})
	if err != nil {
		return nil, err
	}
	b := newSeriesIndex()
	for _, it := range all {
		if it.Type == "Series" {
			ids := lowerKeys(it.IDs)
			b.series(SeriesRef{ID: it.ID, Name: it.Name, Original: it.Original, Year: it.Year, TMDB: idNumber(ids["tmdb"]), Bangumi: idNumber(ids["bangumi"]), Seasons: []SeasonRef{}})
		}
	}
	for _, it := range all {
		if it.Type == "Season" && it.LocationType != "Virtual" {
			b.season(it.SeriesID, SeasonRef{ID: it.ID, N: it.Index, Bangumi: idNumber(lowerKeys(it.IDs)["bangumi"])})
		}
	}
	return b.list, nil
}

type seriesIndex struct {
	list []SeriesRef
	at   map[string]int
}

func newSeriesIndex() *seriesIndex { return &seriesIndex{list: []SeriesRef{}, at: map[string]int{}} }

func (x *seriesIndex) series(s SeriesRef) {
	if _, had := x.at[s.ID]; s.ID != "" && !had {
		x.at[s.ID] = len(x.list)
		x.list = append(x.list, s)
	}
}

func (x *seriesIndex) season(series string, s SeasonRef) {
	if i, ok := x.at[series]; ok {
		x.list[i].Seasons = append(x.list[i].Seasons, s)
	}
}

func idNumber(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return max(n, 0)
}

func plexSeriesIndex(srv store.MountServer) ([]SeriesRef, error) {
	secs, err := plexSectionList(srv)
	if err != nil {
		return nil, err
	}
	b := newSeriesIndex()
	for _, d := range secs {
		if d.Type != "show" {
			continue
		}
		all := "/library/sections/" + url.PathEscape(sectionKey(d)) + "/all?type="
		shows, err := plexGet(srv, all+"2&includeGuids=1")
		if err != nil {
			return nil, err
		}
		seasons, err := plexGet(srv, all+"3")
		if err != nil {
			return nil, err
		}
		for _, m := range shows.Metadata {
			s := SeriesRef{ID: string(m.RatingKey), Name: m.Title, Original: m.OriginalTitle, Year: int(m.Year), Seasons: []SeasonRef{}}
			for _, g := range m.Guid {
				if v, ok := strings.CutPrefix(g.ID, "tmdb://"); ok {
					s.TMDB = idNumber(v)
				}
			}
			// The agent of older libraries: com.plexapp.agents.themoviedb://1396?lang=zh
			if v, ok := strings.CutPrefix(m.GuidAgent, "com.plexapp.agents.themoviedb://"); ok && s.TMDB == 0 {
				v, _, _ = strings.Cut(v, "?")
				s.TMDB = idNumber(v)
			}
			b.series(s)
		}
		for _, m := range seasons.Metadata {
			b.season(string(m.ParentRatingKey), SeasonRef{ID: string(m.RatingKey), N: int(m.Index)})
		}
	}
	return b.list, nil
}

// fnSeriesIndex: 飞牛影视 tells neither TMDB's IDs nor the seasons in a list.
func fnSeriesIndex(srv store.MountServer) ([]SeriesRef, error) {
	list, err := fnQuery{types: []string{"TV"}}.all(srv)
	if err != nil {
		return nil, err
	}
	b := newSeriesIndex()
	for _, it := range list {
		b.series(SeriesRef{ID: it.GUID, Name: it.name(), Original: it.OriginalTitle, Year: it.year()})
	}
	return b.list, nil
}
