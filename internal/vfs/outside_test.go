package vfs

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestEmbyOutsideSeasonAndEpisodeEvidence(t *testing.T) {
	var seasonReqs atomic.Int32
	srv := mbFake(t, "Emby", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/u1/Items/ep-1208":
			fmt.Fprint(w, `{
				"Id":"ep-1208","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-12",
				"ParentIndexNumber":12,"IndexNumber":8,
				"ProviderIds":{"Bangumi":" 487582 ","Tvdb":"4688894"}
			}`)
		case "/Users/u1/Items/series-fg":
			fmt.Fprint(w, `{
				"Id":"series-fg","Type":"Series",
				"ProviderIds":{"Tmdb":"1434","Bangumi":"123735"}
			}`)
		case "/Users/u1/Items/season-12":
			seasonReqs.Add(1)
			fmt.Fprint(w, `{
				"Id":"season-12","Type":"Season","SeriesId":"series-fg","IndexNumber":12,
				"ProviderIds":{"Bangumi":"126512"}
			}`)
		case "/Users/u1/Items/season-wrong-series":
			fmt.Fprint(w, `{
				"Id":"season-wrong-series","Type":"Season","SeriesId":"series-other","IndexNumber":12,
				"ProviderIds":{"Bangumi":"999999"}
			}`)
		case "/Users/u1/Items/season-wrong-num":
			fmt.Fprint(w, `{
				"Id":"season-wrong-num","Type":"Season","SeriesId":"series-fg","IndexNumber":1,
				"ProviderIds":{"Bangumi":"123735"}
			}`)
		case "/Users/u1/Items/ep-missing-series":
			fmt.Fprint(w, `{
				"Id":"ep-missing-series","Type":"Episode","SeriesId":"series-gone","SeasonId":"season-gone",
				"ParentIndexNumber":12,"IndexNumber":8,
				"ProviderIds":{"Bangumi":"487582"}
			}`)
		case "/Users/u1/Items/series-empty":
			fmt.Fprint(w, `{"Id":"series-empty","Type":"Series","ProviderIds":{}}`)
		case "/Users/u1/Items/ep-empty-series":
			fmt.Fprint(w, `{
				"Id":"ep-empty-series","Type":"Episode","SeriesId":"series-empty","SeasonId":"season-12",
				"ParentIndexNumber":12,"IndexNumber":8
			}`)
		case "/Users/u1/Items/series-503":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/Users/u1/Items/ep-503-series":
			fmt.Fprint(w, `{
				"Id":"ep-503-series","Type":"Episode","SeriesId":"series-503","SeasonId":"season-12",
				"ParentIndexNumber":12,"IndexNumber":5
			}`)
		case "/Shows/series-fg/Episodes":
			fmt.Fprint(w, `{"Items":[
				{"Id":"ep-1208","Name":"Christmas Guy","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-12","ParentIndexNumber":12,"IndexNumber":8,"ProviderIds":{"Bangumi":"487582"}},
				{"Id":"ep-1205","Name":"Boopa-dee Bappa-dee","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-12","ParentIndexNumber":12,"IndexNumber":5,"ProviderIds":{"Bangumi":"487579"}}
			],"TotalRecordCount":2}`)
		default:
			http.NotFound(w, r)
		}
	})

	// MediaServerOutside must NOT fetch the Season object (avoid extra requests for Trakt-only users).
	o, err := MediaServerOutside(srv, "ep-1208")
	if err != nil {
		t.Fatalf("MediaServerOutside: %v", err)
	}
	if seasonReqs.Load() != 0 {
		t.Fatalf("MediaServerOutside fetched season %d times, want 0", seasonReqs.Load())
	}
	if o.Type != "Episode" || o.Season != 12 || o.Episode != 8 || o.SeasonID != "season-12" || o.ShowID != "series-fg" {
		t.Fatalf("unexpected outside item: %+v", o)
	}
	if o.IDs["bangumi"] != "487582" || o.Show["tmdb"] != "1434" || o.Show["bangumi"] != "123735" {
		t.Fatalf("unexpected IDs: ep=%v show=%v", o.IDs, o.Show)
	}

	// On-demand season lookup verifies series ownership and season number.
	sids, err := MediaServerSeasonIDs(srv, "season-12", "series-fg", 12)
	if err != nil || sids["bangumi"] != "126512" {
		t.Fatalf("MediaServerSeasonIDs valid: %v, %v", sids, err)
	}
	if bad, err := MediaServerSeasonIDs(srv, "season-wrong-series", "series-fg", 12); err == nil && len(bad) > 0 {
		t.Fatalf("wrong series season should be rejected: %v", bad)
	}
	if bad, err := MediaServerSeasonIDs(srv, "season-wrong-num", "series-fg", 12); err == nil && len(bad) > 0 {
		t.Fatalf("wrong season index should be rejected: %v", bad)
	}

	// Reading a Season item directly preserves SeasonID and SeasonIDs.
	so, err := MediaServerOutside(srv, "season-12")
	if err != nil {
		t.Fatalf("MediaServerOutside season: %v", err)
	}
	if so.Type != "Season" || so.Season != 12 || so.SeasonID != "season-12" || so.SeasonIDs["bangumi"] != "126512" || so.Show["bangumi"] != "123735" {
		t.Fatalf("unexpected season outside item: %+v", so)
	}

	// Missing series object still preserves episode-level evidence and marks ShowFetchFailed.
	orphan, err := MediaServerOutside(srv, "ep-missing-series")
	if err != nil {
		t.Fatalf("MediaServerOutside with missing series should preserve episode evidence: %v", err)
	}
	if !orphan.ShowFetchFailed || orphan.IDs["bangumi"] != "487582" || orphan.Season != 12 || orphan.Episode != 8 {
		t.Fatalf("orphan episode lost evidence or ShowFetchFailed: %+v", orphan)
	}
	// Distinguish 503 series failure from 200 series with empty ProviderIds.
	if o.ShowFetchFailed {
		t.Fatalf("valid series should not set ShowFetchFailed")
	}
	emptyShowEp, err := MediaServerOutside(srv, "ep-empty-series")
	if err != nil || emptyShowEp.ShowFetchFailed || emptyShowEp.Show == nil {
		t.Fatalf("empty series ProviderIds should succeed with ShowFetchFailed=false: %+v, %v", emptyShowEp, err)
	}
	errShowEp, err := MediaServerOutside(srv, "ep-503-series")
	if err != nil || !errShowEp.ShowFetchFailed {
		t.Fatalf("503 series lookup should set ShowFetchFailed=true: %+v, %v", errShowEp, err)
	}

	// MediaServerEpisodes preserves per-episode ProviderIDs and SeasonID.
	eps, err := MediaServerEpisodes(srv, "http://gw", "series-fg", "")
	if err != nil || len(eps) != 2 {
		t.Fatalf("MediaServerEpisodes: %d, %v", len(eps), err)
	}
	if eps[0].SeasonID != "season-12" || eps[0].ProviderIDs["bangumi"] != "487582" || eps[1].ProviderIDs["bangumi"] != "487579" {
		t.Fatalf("episode provider IDs not preserved: %+v", eps)
	}
}
