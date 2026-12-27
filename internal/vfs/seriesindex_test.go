package vfs

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

func TestSeriesIndexPlex(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out := ""
		switch r.URL.Path {
		case "/library/sections":
			out = `"Directory":[{"key":"1","type":"movie"},{"key":"2","type":"show"}]`
		case "/library/sections/2/all":
			switch q := r.URL.Query(); {
			case q.Get("type") == "2" && q.Get("includeGuids") == "1":
				out = `"Metadata":[{"ratingKey":"10","type":"show","title":"A","originalTitle":"B","year":2023,"guid":"plex://show/x","Guid":[{"id":"imdb://tt1"},{"id":"tmdb://209867"}]},
					{"ratingKey":"11","type":"show","title":"Old","year":2008,"guid":"com.plexapp.agents.themoviedb://1396?lang=zh"}]`
			case q.Get("type") == "3":
				out = `"Metadata":[{"ratingKey":"20","type":"season","parentRatingKey":"10","index":1},{"ratingKey":"21","type":"season","parentRatingKey":"10","index":2}]`
			}
		}
		fmt.Fprintf(w, `{"MediaContainer":{%s}}`, out)
	}))
	defer s.Close()
	got, err := MediaServerSeriesIndex(NormalizeServer(store.MountServer{ID: "px-index", Protocol: "Plex", Address: s.URL, Password: "tok"}))
	want := []SeriesRef{
		{ID: "10", Name: "A", Original: "B", Year: 2023, TMDB: 209867, Seasons: []SeasonRef{{ID: "20", N: 1}, {ID: "21", N: 2}}},
		{ID: "11", Name: "Old", Year: 2008, TMDB: 1396, Seasons: []SeasonRef{}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v: %+v", err, got)
	}
}

// Jellyfin's Bangumi plugin gives a season an ID of its own.
func TestSeriesIndexJellyfin(t *testing.T) {
	asked := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Users/AuthenticateByName" {
			fmt.Fprint(w, `{"AccessToken":"tok","User":{"Id":"u"}}`)
			return
		}
		asked++
		fmt.Fprint(w, `{"Items":[{"Id":"n","Type":"Season","SeriesId":"s","IndexNumber":2,"ProviderIds":{"Bangumi":"515759"}},{"Id":"v","Type":"Season","SeriesId":"s","IndexNumber":3,"LocationType":"Virtual"},
			{"Id":"s","Type":"Series","Name":"A","OriginalTitle":"B","ProductionYear":2023,"ProviderIds":{"Tmdb":"209867","Bangumi":"400602","Imdb":"tt1"}}]}`)
	}))
	defer s.Close()
	got, err := MediaServerSeriesIndex(NormalizeServer(store.MountServer{ID: "jf-index", Protocol: "Jellyfin", Address: s.URL, Username: "u", Password: "p"}))
	want := []SeriesRef{{ID: "s", Name: "A", Original: "B", Year: 2023, TMDB: 209867, Bangumi: 400602, Seasons: []SeasonRef{{ID: "n", N: 2, Bangumi: 515759}}}}
	if err != nil || asked != 1 || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v: %+v, %d requests", err, got, asked)
	}
}
