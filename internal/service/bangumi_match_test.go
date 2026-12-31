package service

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

func TestBangumiFamilyGuyS12E08Regression(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	// Season 1 (123735): 7 episodes, including real episode 5.
	m.addRange(123735, 7, 12373500, 0)
	// Season 12 (126512): 21 episodes, episode 8 has public ID 487582 (ep 8, sort 8).
	var s12 []mockBgmEp
	for i := 1; i <= 21; i++ {
		epID := 487574 + i // i=8 -> 487582, i=5 -> 487579
		s12 = append(s12, mockBgmEp{ID: epID, Subject: 126512, Type: 0, Ep: float64(i), Sort: float64(i)})
	}
	m.addSubject(126512, s12...)

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)
		// Ensure Webhook is off and Trakt is NOT signed in.
		if a.WebhookSettings().Enabled || a.TraktState().User != "" {
			t.Fatal("expected webhook disabled and trakt signed out")
		}
		srv := addFakeEmbyServer(t, a, "emby-fg", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/u1/Items/emby-fg-series":
				fmt.Fprint(w, `{"Id":"emby-fg-series","Type":"Series","ProviderIds":{"Tmdb":"1434","Bangumi":"123735"}}`)
			case "/Users/u1/Items/emby-fg-season-12":
				fmt.Fprint(w, `{"Id":"emby-fg-season-12","Type":"Season","SeriesId":"emby-fg-series","IndexNumber":12,"ProviderIds":{"Bangumi":"126512"}}`)
			case "/Users/u1/Items/emby-fg-s12e08":
				fmt.Fprint(w, `{"Id":"emby-fg-s12e08","Type":"Episode","SeriesId":"emby-fg-series","SeasonId":"emby-fg-season-12","ParentIndexNumber":12,"IndexNumber":8,"ProviderIds":{"Bangumi":"487582"}}`)
			case "/Users/u1/Items/emby-fg-s12e08-series-only":
				fmt.Fprint(w, `{"Id":"emby-fg-s12e08-series-only","Type":"Episode","SeriesId":"emby-fg-series","ParentIndexNumber":12,"IndexNumber":8}`)
			case "/Users/u1/Items/emby-fg-s12e05-series-only":
				fmt.Fprint(w, `{"Id":"emby-fg-s12e05-series-only","Type":"Episode","SeriesId":"emby-fg-series","ParentIndexNumber":12,"IndexNumber":5}`)
			case "/Users/u1/Items/emby-fg-season-12-reused-s1":
				fmt.Fprint(w, `{"Id":"emby-fg-season-12-reused-s1","Type":"Season","SeriesId":"emby-fg-series","IndexNumber":12,"ProviderIds":{"Bangumi":"123735"}}`)
			case "/Users/u1/Items/emby-fg-s12e05-reused-s1":
				fmt.Fprint(w, `{"Id":"emby-fg-s12e05-reused-s1","Type":"Episode","SeriesId":"emby-fg-series","SeasonId":"emby-fg-season-12-reused-s1","ParentIndexNumber":12,"IndexNumber":5}`)
			default:
				http.NotFound(w, r)
			}
		})

		// 1. S12E08 with full IDs: must ONLY mark 487582 under 126512 (Doing, NOT Done), zero writes to 123735.
		req := mpv.PlayRequest{ServerID: srv.ID, Path: "stream://s12e08", ReportItemID: "emby-fg-s12e08"}
		finishTestPlayback(t, a, req)
		soon(t, "s12e08 playback sync", func() bool { return a.bgm().idle() })
		writes := m.popWrites()
		if len(writes) != 2 {
			t.Fatalf("expected 2 writes (POST collection Doing + PATCH ep 487582), got %+v", writes)
		}
		if writes[0].Method != http.MethodPost || writes[0].Subject != 126512 || writes[0].Type != bangumi.Doing {
			t.Fatalf("write[0] = %+v", writes[0])
		}
		if writes[1].Method != http.MethodPatch || writes[1].Subject != 126512 || !slices.Equal(writes[1].IDs, []int{487582}) || writes[1].Type != bangumi.Done {
			t.Fatalf("write[1] = %+v", writes[1])
		}
		if m.kind[126512] != bangumi.Doing || !m.seen[487582] {
			t.Fatalf("remote state wrong: kind=%v seen=%v", m.kind, m.seen)
		}
		if m.kind[123735] != 0 {
			t.Fatalf("season 1 (123735) was written! kind=%d", m.kind[123735])
		}
		col := a.bgm().collection(a.bgmDir())
		if col[126512].Kind != bangumi.Doing {
			t.Fatalf("local collection for 126512 = %+v, want Doing", col[126512])
		}
		if _, leaked := col[123735]; leaked {
			t.Fatalf("local collection polluted with 123735: %+v", col[123735])
		}

		// 2. Re-watching S12E08 must be idempotent: zero additional writes.
		finishTestPlayback(t, a, req)
		soon(t, "s12e08 repeat", func() bool { return a.bgm().idle() })
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("repeat watch wrote again: %+v", w)
		}

		// 2b. Re-watching an already-seen episode of a Done subject must NOT write or downgrade Done -> Doing.
		m.mu.Lock()
		m.kind[126512] = bangumi.Done
		m.mu.Unlock()
		a.bgm().setCollection(a.bgmDir(), func(c map[int]bgmCollected) map[int]bgmCollected {
			c[126512] = bgmCollected{Kind: bangumi.Done}
			return c
		})
		finishTestPlayback(t, a, req)
		soon(t, "s12e08 repeat on Done", func() bool { return a.bgm().idle() })
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("repeat watch on Done wrote: %+v", w)
		}
		if got := a.bgm().collection(a.bgmDir())[126512].Kind; got != bangumi.Done {
			t.Fatalf("Done subject was downgraded locally to %d", got)
		}

		// 3. S12E08 and S12E05 with ONLY series-level 123735, plus S12E05 with season reusing 123735:
		// zero writes to 123735, zero fake local collection, queue remains empty.
		for _, itemID := range []string{"emby-fg-s12e08-series-only", "emby-fg-s12e05-series-only", "emby-fg-s12e05-reused-s1"} {
			finishTestPlayback(t, a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://" + itemID, ReportItemID: itemID})
			soon(t, itemID, func() bool { return a.bgm().idle() })
		}
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("series-only/reused-s1 S12 wrote unexpectedly: %+v", w)
		}
		if m.kind[123735] != 0 || m.seen[12373505] {
			t.Fatalf("123735 polluted: kind=%d seen=%v", m.kind[123735], m.seen)
		}
		if _, leaked := a.bgm().collection(a.bgmDir())[123735]; leaked {
			t.Fatalf("local collection polluted with 123735")
		}
		if fs := queueFiles(filepath.Join(a.bgmDir(), "queue")); len(fs) != 0 {
			t.Fatalf("queue should not be blocked, found %d files: %v", len(fs), fs)
		}
	})
}

func TestBangumiEvidencePathsAndConflicts(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(123735, 7, 12373500, 0)
	var s12 []mockBgmEp
	for i := 1; i <= 21; i++ {
		s12 = append(s12, mockBgmEp{ID: 487574 + i, Subject: 126512, Type: 0, Ep: float64(i), Sort: float64(i)})
	}
	m.addSubject(126512, s12...)
	// Subject 126511 (Season 11) for cross-season conflict test.
	m.addRange(126511, 22, 480000, 0)
	// Subject 600001: season-local ep 1..3 with cumulative sort 29..31.
	m.addRange(600001, 3, 60000100, 28)
	// Subject 600002: duplicate ep number (ambiguous).
	m.addSubject(600002,
		mockBgmEp{ID: 60000201, Subject: 600002, Type: 0, Ep: 5, Sort: 5},
		mockBgmEp{ID: 60000202, Subject: 600002, Type: 0, Ep: 5, Sort: 5},
	)
	// Subject 600003: empty episode list.
	m.addSubject(600003)
	// Subject 600004: SP episode (type=1) with ID 777001.
	m.addSubject(600004, mockBgmEp{ID: 777001, Subject: 600004, Type: 1, Ep: 1, Sort: 1})
	// Frieren split-cour subjects: 400602 (eps 1..28), 515759 (ep 1..3, sort 29..31).
	m.addRange(400602, 28, 40060200, 0)
	m.addRange(515759, 3, 51575900, 28)

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)

		// 1. Season ID only -> locates ep 8 (487582) under 126512.
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 12, Episode: 8,
			SeasonIDs: map[string]string{"bangumi": "126512"},
		}, nil, true)
		writes := m.popWrites()
		if len(writes) != 2 || writes[1].Subject != 126512 || !slices.Equal(writes[1].IDs, []int{487582}) {
			t.Fatalf("season-only path failed: %+v", writes)
		}

		// 2. Episode ID only (no season, no series) -> public GET /v0/episodes/487579 without Authorization header!
		m.popReqs()
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 12, Episode: 5,
			IDs: map[string]string{"bangumi": "487579"},
		}, nil, true)
		reqs := m.popReqs()
		writes = m.popWrites()
		sawPublicEp := false
		for _, r := range reqs {
			if r.Method == http.MethodGet && r.Path == "/v0/episodes/487579" {
				sawPublicEp = true
				if r.Auth != "" {
					t.Fatalf("public /v0/episodes/487579 leaked Authorization header: %q", r.Auth)
				}
			}
		}
		if !sawPublicEp {
			t.Fatalf("expected public GET /v0/episodes/487579, got %+v", reqs)
		}
		if len(writes) != 1 || writes[0].Subject != 126512 || !slices.Equal(writes[0].IDs, []int{487579}) {
			t.Fatalf("episode-only path failed: %+v", writes)
		}

		// 3. Episode ID wrong / 404 / SP / number mismatch / cross-season conflict -> MUST NOT fall back to ep number!
		badCases := []struct {
			name string
			item vfs.OutsideItem
		}{
			{"404 ep ID with valid season", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 6, IDs: map[string]string{"bangumi": "99999999"}, SeasonIDs: map[string]string{"bangumi": "126512"}}},
			{"wrong ep number for ep ID", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 7, IDs: map[string]string{"bangumi": "487580"}, SeasonIDs: map[string]string{"bangumi": "126512"}}}, // 487580 is ep 6
			{"cross-season conflict (S11 ep ID on S12)", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 6, IDs: map[string]string{"bangumi": "480006"}, SeasonIDs: map[string]string{"bangumi": "126512"}}},
			{"SP episode ID only", vfs.OutsideItem{Type: "Episode", Season: 1, Episode: 1, IDs: map[string]string{"bangumi": "777001"}}},
			{"ambiguous duplicate ep in season", vfs.OutsideItem{Type: "Episode", Season: 1, Episode: 5, SeasonIDs: map[string]string{"bangumi": "600002"}}},
			{"empty episode list", vfs.OutsideItem{Type: "Episode", Season: 1, Episode: 1, SeasonIDs: map[string]string{"bangumi": "600003"}}},
			{"out-of-bounds episode", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 99, SeasonIDs: map[string]string{"bangumi": "126512"}}},
			{"S00 special with series ID", vfs.OutsideItem{Type: "Episode", Season: 0, Episode: 1, Show: map[string]string{"bangumi": "123735"}}},
			{"S00 special with season ID", vfs.OutsideItem{Type: "Episode", Season: 0, Episode: 1, SeasonIDs: map[string]string{"bangumi": "126512"}}},
			{"ep 0 with series ID", vfs.OutsideItem{Type: "Episode", Season: 1, Episode: 0, Show: map[string]string{"bangumi": "123735"}}},
			{"ep 0 with season ID", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 0, SeasonIDs: map[string]string{"bangumi": "126512"}}},
			{"sort 29 asked via season ID when ep is 1..3", vfs.OutsideItem{Type: "Episode", Season: 2, Episode: 29, SeasonIDs: map[string]string{"bangumi": "600001"}}},
			{"reused S1 ID on S12 with S1 ep ID", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 5, IDs: map[string]string{"bangumi": "12373505"}, SeasonIDs: map[string]string{"bangumi": "123735"}, Show: map[string]string{"bangumi": "123735"}}},
		}
		for _, tc := range badCases {
			a.bgmMarkServer(store.MountServer{}, tc.item, nil, true)
			if w := m.popWrites(); len(w) != 0 {
				t.Fatalf("%s unexpectedly wrote: %+v", tc.name, w)
			}
		}
		for _, badSubj := range []int{600002, 600003, 600004, 123735} {
			if _, ok := a.bgm().collection(a.bgmDir())[badSubj]; ok {
				t.Fatalf("local collection polluted for %d", badSubj)
			}
		}

		// 4. Local TV meta missing episode number must NOT hit movie Done branch.
		if err := a.meta().store.Put("local|/tv/missing-ep.mkv", scrape.Meta{Source: "bangumi", ID: 123735, Kind: "tv", Season: 1, Episode: 0}); err != nil {
			t.Fatal(err)
		}
		finishTestPlayback(t, a, mpv.PlayRequest{ServerID: "local", Path: "/tv/missing-ep.mkv"})
		soon(t, "local missing ep", func() bool { return a.bgm().idle() })
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("local TV missing ep hit movie branch: %+v", w)
		}

		// 5. Season-local ep=1 on 600001 (ep=1, sort=29) succeeds!
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 2, Episode: 1,
			SeasonIDs: map[string]string{"bangumi": "600001"},
		}, nil, true)
		writes = m.popWrites()
		if len(writes) != 2 || writes[1].Subject != 600001 || !slices.Equal(writes[1].IDs, []int{60000101}) {
			t.Fatalf("season-local ep 1 failed: %+v", writes)
		}

		// 6. Split-cour conflict WITH TMDB corroboration (Frieren S01E29: Season ID 400602, Ep ID 51575901, TMDB 209867 -> 515759 ep 1).
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 1, Episode: 29,
			IDs:       map[string]string{"bangumi": "51575901"},
			SeasonIDs: map[string]string{"bangumi": "400602"},
			Show:      map[string]string{"tmdb": "209867", "bangumi": "400602"},
		}, nil, true)
		writes = m.popWrites()
		if len(writes) != 2 || writes[1].Subject != 515759 || !slices.Equal(writes[1].IDs, []int{51575901}) {
			t.Fatalf("split-cour corroborated path failed: %+v", writes)
		}

		// 7. Complete episode + season agreement overrides stale TMDB mapping table!
		// TMDB 209867 S01E29 maps to 515759, but if Season+Episode both agree on 126512 + 487582 (say ep 8 -> use S01E08 where TMDB maps 209867 S01E08 -> 400602).
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 1, Episode: 9,
			IDs:       map[string]string{"bangumi": "487583"}, // ep 9 of 126512
			SeasonIDs: map[string]string{"bangumi": "126512"},
			Show:      map[string]string{"tmdb": "209867"}, // TMDB says 400602 ep 9
		}, nil, true)
		writes = m.popWrites()
		if len(writes) != 1 || writes[0].Subject != 126512 || !slices.Equal(writes[0].IDs, []int{487583}) {
			t.Fatalf("episode+season agreement should beat stale TMDB table: %+v", writes)
		}

		// 8. S01 compatibility with only Series Bangumi ID (123735).
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 1, Episode: 5,
			Show: map[string]string{"bangumi": "123735"},
		}, nil, true)
		writes = m.popWrites()
		if len(writes) != 2 || writes[1].Subject != 123735 || !slices.Equal(writes[1].IDs, []int{12373505}) {
			t.Fatalf("S01 series-only compatibility failed: %+v", writes)
		}

		// 9. Reused S01 ID on S12 WITH independent Episode ID (487584 = ep 10 of 126512) -> succeeds to 126512!
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 12, Episode: 10,
			IDs:       map[string]string{"bangumi": "487584"},
			SeasonIDs: map[string]string{"bangumi": "123735"},
			Show:      map[string]string{"bangumi": "123735"},
		}, nil, true)
		writes = m.popWrites()
		if len(writes) != 1 || writes[0].Subject != 126512 || !slices.Equal(writes[0].IDs, []int{487584}) {
			t.Fatalf("reused S01 with independent episode ID failed: %+v", writes)
		}
	})
}

func TestBangumiManualBatchCrossSeasonAndTraktNoExtraSeasonFetch(t *testing.T) {
	traktFake := useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(123735, 7, 12373500, 0)
	m.addRange(126512, 21, 487574, 0) // ep 1 -> 487575, ep 2 -> 487576, ep 8 -> 487582
	m.addRange(126513, 18, 490000, 0) // S13, ep 1 -> 490001
	// Pre-mark ep 1 of S12 as already seen; mark 123735 as Done.
	m.kind[126512] = bangumi.Doing
	m.seen[487575] = true
	m.kind[123735] = bangumi.Done

	var s12FetchCount, s13FetchCount atomic.Int32
	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		srv := addFakeEmbyServer(t, a, "emby-batch", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/u1/Items/series-fg":
				fmt.Fprint(w, `{"Id":"series-fg","Type":"Series","ProviderIds":{"Tmdb":"1434","Bangumi":"123735"}}`)
			case "/Users/u1/Items/season-1":
				fmt.Fprint(w, `{"Id":"season-1","Type":"Season","SeriesId":"series-fg","IndexNumber":1,"ProviderIds":{"Bangumi":"123735"}}`)
			case "/Users/u1/Items/season-12":
				s12FetchCount.Add(1)
				fmt.Fprint(w, `{"Id":"season-12","Type":"Season","SeriesId":"series-fg","IndexNumber":12,"ProviderIds":{"Bangumi":"126512"}}`)
			case "/Users/u1/Items/season-13":
				s13FetchCount.Add(1)
				fmt.Fprint(w, `{"Id":"season-13","Type":"Season","SeriesId":"series-fg","IndexNumber":13}`)
			case "/Shows/series-fg/Episodes":
				fmt.Fprint(w, `{"Items":[
					{"Id":"ep-0001","Name":"SP1","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-0","ParentIndexNumber":0,"IndexNumber":1},
					{"Id":"ep-0102","Name":"S1E2","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-1","ParentIndexNumber":1,"IndexNumber":2},
					{"Id":"ep-1201","Name":"S12E1","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-12","ParentIndexNumber":12,"IndexNumber":1,"ProviderIds":{"Bangumi":"487575"}},
					{"Id":"ep-1202","Name":"S12E2","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-12","ParentIndexNumber":12,"IndexNumber":2,"ProviderIds":{"Bangumi":"487576"}},
					{"Id":"ep-1208","Name":"S12E8","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-12","ParentIndexNumber":12,"IndexNumber":8,"ProviderIds":{"Bangumi":"487582"}},
					{"Id":"ep-1299","Name":"S12E99","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-12","ParentIndexNumber":12,"IndexNumber":99},
					{"Id":"ep-1301","Name":"S13E1","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-13","ParentIndexNumber":13,"IndexNumber":1,"ProviderIds":{"Bangumi":"490001"}},
					{"Id":"ep-1401","Name":"S14E1","Type":"Episode","SeriesId":"series-fg","SeasonId":"season-14","ParentIndexNumber":14,"IndexNumber":1}
				],"TotalRecordCount":8}`)
			default:
				http.NotFound(w, r)
			}
		})

		// First: Trakt-only user (Bangumi signed out) must NOT fetch any Emby season objects!
		signedIn(t, a, traktFake)
		a.markElsewhere(a.outsideDirs(), srv, "series-fg", true)
		if s12FetchCount.Load() != 0 || s13FetchCount.Load() != 0 {
			t.Fatalf("Trakt-only markElsewhere fetched Emby seasons: s12=%d s13=%d", s12FetchCount.Load(), s13FetchCount.Load())
		}
		_ = a.TraktSignOut()

		// Now sign in to Bangumi and mark the whole Series watched.
		setupMockBangumi(t, a, m)
		a.markElsewhere(a.outsideDirs(), srv, "series-fg", true)
		if s12FetchCount.Load() != 1 {
			t.Fatalf("season-12 should be fetched once for 4 episodes, got %d", s12FetchCount.Load())
		}
		writes := m.popWrites()
		// Expected:
		// - 123735 (already Done): PATCH [12373502] = 2 (no SetCollection Doing!)
		// - 126512 (Doing, 487575 already seen, ep 99 invalid): ONE PATCH [487576, 487582] = 2 (not 487575!)
		// - 126513 (uncollected, ep-ID-only): POST 126513 Doing + PATCH [490001] = 2
		var patched126512 []int
		var patched126513 []int
		for _, w := range writes {
			if w.Method == http.MethodPost && w.Subject == 123735 {
				t.Fatalf("Done subject 123735 must not be downgraded: %+v", w)
			}
			if w.Method == http.MethodPatch && w.Subject == 126512 {
				patched126512 = append(patched126512, w.IDs...)
			}
			if w.Method == http.MethodPatch && w.Subject == 126513 {
				patched126513 = append(patched126513, w.IDs...)
			}
		}
		if !slices.Equal(patched126512, []int{487576, 487582}) {
			t.Fatalf("126512 batch patch = %v, want [487576 487582]", patched126512)
		}
		if !slices.Equal(patched126513, []int{490001}) {
			t.Fatalf("126513 ep-ID-only patch = %v, want [490001]", patched126513)
		}

		// Unmarking whole series: Done subject 123735 stays untouched on Bangumi; Doing subjects 126512 & 126513 unmark watched eps.
		a.markElsewhere(a.outsideDirs(), srv, "series-fg", false)
		writes = m.popWrites()
		for _, w := range writes {
			if w.Subject == 123735 {
				t.Fatalf("unmarking must not touch Done subject 123735: %+v", w)
			}
		}
		if m.seen[487582] || m.seen[490001] {
			t.Fatalf("episodes should have been unmarked: seen=%v", m.seen)
		}
	})
}

func TestBangumiEmbyMovieAndMultiCDPreserved(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)
		srv := addFakeEmbyServer(t, a, "emby-movie", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/Users/u1/Items/movie-root" {
				fmt.Fprint(w, `{"Id":"movie-root","Type":"Movie","ProviderIds":{"Bangumi":"8888"}}`)
				return
			}
			http.NotFound(w, r)
		})
		// CD1 ends (MoreParts=true) -> must NOT mark movie Done yet!
		cd1 := mpv.PlayRequest{ServerID: srv.ID, Path: "stream://cd1", ReportItemID: "movie-root", MovieID: "movie-root", MoreParts: true}
		finishTestPlayback(t, a, cd1)
		soon(t, "cd1", func() bool { return a.bgm().idle() })
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("CD1 marked movie watched early: %+v", w)
		}
		// CD2 ends (MoreParts=false, MovieID=movie-root, ReportItemID=movie-cd2) -> marks movie 8888 Done!
		cd2 := mpv.PlayRequest{ServerID: srv.ID, Path: "stream://cd2", ReportItemID: "movie-cd2", MovieID: "movie-root", MoreParts: false}
		finishTestPlayback(t, a, cd2)
		soon(t, "cd2", func() bool { return a.bgm().idle() })
		writes := m.popWrites()
		if len(writes) != 1 || writes[0].Method != http.MethodPost || writes[0].Subject != 8888 || writes[0].Type != bangumi.Done {
			t.Fatalf("CD2 movie finish failed: %+v", writes)
		}
	})
}

func TestBangumiShowFetchFailedGuardsS12Reuse(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(123735, 7, 12373500, 0)
	m.addRange(126512, 21, 487574, 0)

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)
		var transientShowCalls atomic.Int32
		srv := addFakeEmbyServer(t, a, "emby-show-status", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/Users/u1/Items/show-down":
				w.WriteHeader(http.StatusServiceUnavailable)
			case "/Users/u1/Items/s12-reused":
				fmt.Fprint(w, `{"Id":"s12-reused","Type":"Season","SeriesId":"show-down","IndexNumber":12,"ProviderIds":{"Bangumi":"123735"}}`)
			case "/Users/u1/Items/s12e05-down":
				fmt.Fprint(w, `{"Id":"s12e05-down","Type":"Episode","SeriesId":"show-down","SeasonId":"s12-reused","ParentIndexNumber":12,"IndexNumber":5}`)
			case "/Users/u1/Items/show-flaky":
				if transientShowCalls.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, `{"Id":"show-flaky","Type":"Series","ProviderIds":{}}`)
			case "/Users/u1/Items/s12-valid":
				fmt.Fprint(w, `{"Id":"s12-valid","Type":"Season","SeriesId":"show-flaky","IndexNumber":12,"ProviderIds":{"Bangumi":"126512"}}`)
			case "/Users/u1/Items/s12e08-flaky":
				fmt.Fprint(w, `{"Id":"s12e08-flaky","Type":"Episode","SeriesId":"show-flaky","SeasonId":"s12-valid","ParentIndexNumber":12,"IndexNumber":8}`)
			case "/Users/u1/Items/show-empty":
				fmt.Fprint(w, `{"Id":"show-empty","Type":"Series","ProviderIds":{}}`)
			case "/Users/u1/Items/s12-empty-show":
				fmt.Fprint(w, `{"Id":"s12-empty-show","Type":"Season","SeriesId":"show-empty","IndexNumber":12,"ProviderIds":{"Bangumi":"126512"}}`)
			case "/Users/u1/Items/s12e07-empty-show":
				fmt.Fprint(w, `{"Id":"s12e07-empty-show","Type":"Episode","SeriesId":"show-empty","SeasonId":"s12-empty-show","ParentIndexNumber":12,"IndexNumber":7}`)
			default:
				http.NotFound(w, r)
			}
		})

		// 1. Series endpoint returns 503 while season reuses S01 ID 123735 -> MUST NOT write S01E05.
		finishTestPlayback(t, a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://s12e05-down", ReportItemID: "s12e05-down"})
		soon(t, "s12e05 down", func() bool { return a.bgm().idle() })
		if w := m.popWrites(); len(w) != 0 || m.seen[12373505] || m.kind[123735] != 0 {
			t.Fatalf("S12E05 wrote to 123735 during series 503: writes=%+v seen=%v kind=%d", w, m.seen, m.kind[123735])
		}

		// 2. Transient 503 on series recovers on retry -> marks S12E08 (487582) under 126512.
		finishTestPlayback(t, a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://s12e08-flaky", ReportItemID: "s12e08-flaky"})
		soon(t, "s12e08 flaky", func() bool { return a.bgm().idle() })
		if !m.seen[487582] || m.kind[126512] != bangumi.Doing {
			t.Fatalf("transient 503 retry should have marked 487582 under 126512: seen=%v kind=%v", m.seen, m.kind)
		}
		m.popWrites()

		// 3. Upstream series succeeds with empty ProviderIds -> season-only 126512 works normally.
		finishTestPlayback(t, a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://s12e07-empty-show", ReportItemID: "s12e07-empty-show"})
		soon(t, "s12e07 empty show", func() bool { return a.bgm().idle() })
		if !m.seen[487581] {
			t.Fatalf("season-only path with valid empty series failed: seen=%v", m.seen)
		}
	})
}

func TestBangumiExplicitInvalidIDStopsFallback(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(126512, 21, 487574, 0)

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)

		badCases := []struct {
			name string
			item vfs.OutsideItem
		}{
			{"non-numeric episode ID", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 8, SeasonIDs: map[string]string{"bangumi": "126512"}, IDs: map[string]string{"bangumi": "broken-id"}}},
			{"negative episode ID", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 8, SeasonIDs: map[string]string{"bangumi": "126512"}, IDs: map[string]string{"Bangumi": "-5"}}},
			{"zero episode ID", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 8, SeasonIDs: map[string]string{"bangumi": "126512"}, IDs: map[string]string{"bangumi": "0"}}},
			{"overflow episode ID", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 8, SeasonIDs: map[string]string{"bangumi": "126512"}, IDs: map[string]string{"BANGUMI": "999999999999999999999999999999"}}},
			{"conflicting duplicate case keys", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 8, SeasonIDs: map[string]string{"bangumi": "126512"}, IDs: map[string]string{"bangumi": "487582", "Bangumi": "487583"}}},
			{"invalid season ID", vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 8, SeasonIDs: map[string]string{"Bangumi": "bad-season"}, Show: map[string]string{"tmdb": "209867"}}},
			{"invalid movie ID", vfs.OutsideItem{Type: "Movie", IDs: map[string]string{"Bangumi": "not-an-id", "tmdb": "12345"}}},
		}
		for _, tc := range badCases {
			a.bgmMarkServer(store.MountServer{}, tc.item, nil, true)
			if w := m.popWrites(); len(w) != 0 {
				t.Fatalf("%s unexpectedly wrote: %+v", tc.name, w)
			}
		}

		// Whitespace-only episode ID is treated as absent (falls through cleanly to Season ID).
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 12, Episode: 7,
			SeasonIDs: map[string]string{"Bangumi": " 126512 "},
			IDs:       map[string]string{"Bangumi": "   "},
		}, nil, true)
		if !m.seen[487581] {
			t.Fatalf("whitespace-only episode ID should be treated as absent: seen=%v", m.seen)
		}
		m.popWrites()

		// Trimmed positive ID with mixed-case key succeeds.
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 12, Episode: 8,
			SeasonIDs: map[string]string{"bangumi": "126512"},
			IDs:       map[string]string{"BaNgUmI": " 487582 "},
		}, nil, true)
		if !m.seen[487582] {
			t.Fatalf("trimmed mixed-case valid ID failed: seen=%v", m.seen)
		}
	})
}

func TestBangumiSeasonWithoutEpisodeID(t *testing.T) {
	b := &bgmService{tables: &bangumi.Tables{Dir: t.TempDir()}}
	for _, tc := range []struct {
		name, seasonID           string
		episode, subject, number int
	}{
		{"season disagrees", "126512", 8, 0, 0},
		{"unrelated season at split", "126512", 29, 0, 0},
		{"split from first subject", "400602", 29, 515759, 1},
		{"second subject", "515759", 29, 515759, 1},
	} {
		m := b.matchServer(vfs.OutsideItem{
			Type: "Episode", Season: 1, Episode: tc.episode,
			Show:      map[string]string{"tmdb": "209867", "bangumi": "400602"},
			SeasonIDs: map[string]string{"bangumi": tc.seasonID},
		})
		if tc.subject == 0 {
			if m.kind != bgmMatchConflict {
				t.Errorf("%s: expected conflict, got %+v", tc.name, m)
			}
		} else if m.kind != bgmMatchRef || m.ref.Subject != tc.subject || m.ref.Ep != tc.number {
			t.Errorf("%s: unexpected mapping %+v", tc.name, m)
		}
	}
}
