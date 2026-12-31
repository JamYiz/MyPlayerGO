package service

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// Family Guy S12E08. The series ID belongs to S01, and TMDB 1434
// has no mapping in the bundled table.
func TestBangumiEmbySeason(t *testing.T) {
	const episode = `{"Type":"Episode","SeriesId":"show","SeasonId":"s12","ParentIndexNumber":12,"IndexNumber":8,"ProviderIds":{"Bangumi":"487582"}}`
	mux := http.NewServeMux()
	for path, body := range map[string]string{
		"/Users/u/Items/five":       `{"Type":"Episode","SeriesId":"show","ParentIndexNumber":12,"IndexNumber":5}`,
		"/Users/AuthenticateByName": `{"AccessToken":"test","User":{"Id":"u"}}`,
		"/Users/u/Items/show":       `{"Type":"Series","ProviderIds":{"Tmdb":"1434","Bangumi":"123735"}}`,
		"/Users/u/Items/s12":        `{"Type":"Season","SeriesId":"show","IndexNumber":12,"ProviderIds":{"Bangumi":"126512"}}`,
		"/Users/u/Items/ep":         episode,
		"/Users/u/Items/wrong":      `{"Type":"Episode","SeriesId":"show","SeasonId":"s12","ParentIndexNumber":12,"IndexNumber":8,"ProviderIds":{"Bangumi":"487583"}}`,
		"/Shows/show/Episodes":      `{"Items":[` + episode + `,{"Type":"Episode","SeriesId":"show","SeasonId":"s12","ParentIndexNumber":12,"IndexNumber":9,"ProviderIds":{"Bangumi":"487582"}}],"TotalRecordCount":2}`,
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
	}
	emby := httptest.NewServer(mux)
	defer emby.Close()
	srv := store.MountServer{ID: "emby", Protocol: "Emby", Scheme: "http", Host: "127.0.0.1", Port: emby.Listener.Addr().(*net.TCPAddr).Port, Username: "test", Password: "test"}
	f := &fakeBangumi{n: 7, kind: map[int]int{}, seen: map[int]bool{}}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v0/episodes" && r.URL.Query().Get("subject_id") == "126512" {
			fmt.Fprint(w, `{"total":2,"data":[{"id":487582,"ep":8,"sort":8},{"id":487583,"ep":9,"sort":9}]}`)
			return
		}
		f.ServeHTTP(w, r)
	}))
	defer api.Close()
	old, pace := bgmSvc, bangumi.Pace
	bgmOnce = sync.Once{}
	bangumi.Pace = time.Millisecond
	defer func() { bgmOnce, bgmSvc, bangumi.Pace = sync.Once{}, old, pace }()
	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		if err := a.store.Update(func(s *store.State) { s.Servers = append(s.Servers, srv) }); err != nil {
			t.Fatal(err)
		}
		a.bgm().cl.API = api.URL
		if err := writeJSONFile(a.bgmDir()+"/account.json", bgmAccount{Token: "tok", User: "ann"}); err != nil {
			t.Fatal(err)
		}
		play := func(id string) {
			a.bgmWatched(mpv.PlayRequest{ServerID: srv.ID, ReportItemID: id})
			soon(t, "Bangumi playback", func() bool { return a.bgm().idle() })
		}
		play("five")
		if len(f.log) != 0 {
			t.Errorf("series-only S12E05 wrote to S01: %v", f.log)
		}
		play("wrong")
		if len(f.log) != 0 || len(a.bgm().collection(a.bgmDir())) != 0 {
			t.Errorf("conflicting episode writes: %v, local collection: %v", f.log, a.bgm().collection(a.bgmDir()))
		}
		play("ep")
		want := []string{"126512 is 3", "126512: [487582] = 2"}
		if !slices.Equal(f.log, want) {
			t.Fatalf("S12E08 writes %v, want %v", f.log, want)
		}
		f.set(func() { f.log = nil; delete(f.kind, 126512); delete(f.seen, 487582) })
		a.markElsewhere(a.outsideDirs(), srv, "show", true)
		if !slices.Equal(f.log, want) {
			t.Fatalf("series writes %v, want %v", f.log, want)
		}
	})
}

func TestBangumiLaterSeasonWithoutMapping(t *testing.T) {
	b := &bgmService{tables: &bangumi.Tables{Dir: t.TempDir()}}
	for _, n := range []int{0, 5, 8} {
		item := vfs.OutsideItem{Type: "Episode", Show: map[string]string{"bangumi": "123735"}, Season: 12, Episode: n}
		if r, ok := b.ofServer(item); ok || r.Subject != 0 {
			t.Errorf("S12E%02d returned a first-season reference: %+v, ok=%v", n, r, ok)
		}
	}
}

func TestBangumiSeasonEvidence(t *testing.T) {
	b := &bgmService{tables: &bangumi.Tables{Dir: t.TempDir()}}
	ids := func(id string) map[string]string { return map[string]string{"bangumi": id} }
	show := ids("123735")
	split := map[string]string{"tmdb": "209867", "bangumi": "400602"}
	for _, tc := range []struct {
		name                  string
		show, season, episode map[string]string
		s, e, subject, number int
	}{
		{"first season", show, nil, nil, 1, 5, 123735, 5},
		{"season only", show, ids("126512"), nil, 12, 8, 126512, 8},
		{"copied series ID", show, show, nil, 12, 8, 0, 0},
		{"invalid episode", show, ids("126512"), ids("bad"), 12, 8, 0, 0},
		{"split season", split, ids("400602"), nil, 1, 29, 515759, 1},
		{"conflicting season", split, ids("126512"), nil, 1, 29, 0, 0},
	} {
		r, ok := b.ofServer(vfs.OutsideItem{Type: "Episode", Show: tc.show, SeasonIDs: tc.season, IDs: tc.episode, Season: tc.s, Episode: tc.e})
		if ok != (tc.subject > 0) || r.Subject != tc.subject || r.Ep != tc.number {
			t.Errorf("%s: got %+v, ok=%v", tc.name, r, ok)
		}
	}
}
