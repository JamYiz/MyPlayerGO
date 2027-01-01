package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/trakt"
)

// fakeTrakt answers as Trakt does, one page of the history holding one play.
type fakeTrakt struct {
	mu       sync.Mutex
	token    string // the one that holds
	renewals int
	down     bool
	denied   bool // refuses renewals
	waits    int  // how often a code isn't confirmed yet
	log      []string
	activity int
	movies   []string // the history, newest first, as JSON
	episodes []string
}

func (f *fakeTrakt) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	grant := func() {
		f.renewals++
		f.token = fmt.Sprint("access", f.renewals)
		fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"refresh%d","expires_in":604800}`, f.token, f.renewals)
	}
	switch p := r.URL.Path; {
	case p == "/oauth/device/code":
		fmt.Fprint(w, `{"device_code":"dev","user_code":"ABCD1234","verification_url":"https://auth.trakt.tv/activate","expires_in":600,"interval":1}`)
		return
	case p == "/oauth/device/token":
		if f.waits > 0 {
			f.waits--
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		grant()
		return
	case p == "/oauth/token":
		if f.denied || body["refresh_token"] != fmt.Sprint("refresh", f.renewals) {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		grant()
		return
	case p == "/oauth/revoke":
		f.log = append(f.log, p+" "+fmt.Sprint(body["token"]))
		return
	case strings.HasPrefix(p, "/search/tmdb/"):
		fmt.Fprint(w, `[{"show":{"ids":{"trakt":77}}}]`)
		return
	case strings.HasPrefix(p, "/shows/77/"):
		if strings.HasSuffix(p, "/episodes/99") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"ids":{"trakt":555,"tmdb":9}}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.token || r.Header.Get("trakt-api-key") != trakt.ClientID {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	page := func(all []string) {
		n := 1
		fmt.Sscan(r.URL.Query().Get("page"), &n)
		w.Header().Set("X-Pagination-Page-Count", fmt.Sprint(len(all)))
		if n > len(all) {
			fmt.Fprint(w, "[]")
			return
		}
		fmt.Fprint(w, "["+all[n-1]+"]")
	}
	switch r.URL.Path {
	case "/users/settings":
		fmt.Fprint(w, `{"user":{"username":"ann"}}`)
	case "/sync/last_activities":
		fmt.Fprintf(w, `{"movies":{"watched_at":"%d"},"episodes":{"watched_at":"x"}}`, f.activity)
	case "/sync/history/movies":
		f.log = append(f.log, "read "+r.URL.Query().Get("start_at"))
		page(f.movies)
	case "/sync/history/episodes":
		page(f.episodes)
	default:
		delete(body, "client_id")
		b, _ := json.Marshal(body)
		f.log = append(f.log, r.URL.Path+" "+string(b))
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, "{}")
	}
}

// told are the requests since the last call.
func (f *fakeTrakt) told() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.log
	f.log = nil
	return l
}

func (f *fakeTrakt) set(g func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g()
}

func useTrakt(t *testing.T) *fakeTrakt {
	f := &fakeTrakt{}
	s := httptest.NewServer(f)
	settle, pace := traktSettle, traktPace
	traktSettle, traktPace = 20*time.Millisecond, time.Millisecond
	traktOnce = sync.Once{}
	traktOnce.Do(func() { traktSvc = &traktService{cl: &trakt.Client{API: s.URL, Auth: s.URL}} })
	t.Cleanup(func() {
		s.Close()
		traktSettle, traktPace = settle, pace
		traktOnce, traktSvc = sync.Once{}, nil
	})
	return f
}

func soon(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("not in time: " + what)
}

func signedIn(t *testing.T, a *AppAPI, f *fakeTrakt) {
	t.Helper()
	f.set(func() { f.renewals, f.token = 1, "access1" })
	if err := saveTrakt(a.traktDir(), traktAccount{User: "ann", Token: trakt.Token{Access: "access1", Refresh: "refresh1", Expires: time.Now().Add(48 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}
}

const (
	play1 = `{"watched_at":"2026-12-01T10:00:00.000Z","type":"movie","movie":{"ids":{"trakt":1,"tmdb":100,"imdb":null}}}`
	play2 = `{"watched_at":"2026-11-01T10:00:00.000Z","type":"movie","movie":{"ids":{"trakt":2,"tmdb":200}}}`
	play3 = `{"watched_at":"2026-12-02T10:00:00.000Z","type":"episode","episode":{"season":1,"number":2,"ids":{"trakt":3}},"show":{"ids":{"trakt":4,"tmdb":300}}}`
)

func TestTraktSignInAndLay(t *testing.T) {
	f := useTrakt(t)
	f.waits, f.movies, f.episodes = 1, []string{play1, play2}, []string{play3}
	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		put := func(name string, m scrape.Meta) string {
			p := filepath.Join(t.TempDir(), name)
			if err := a.meta().store.Put("local|"+p, m); err != nil {
				t.Fatal(err)
			}
			return p
		}
		film := put("film.mkv", scrape.Meta{Source: "tmdb", ID: 100, Kind: "movie", Title: "A"})
		half := put("half.mkv", scrape.Meta{Source: "nfo", ID: 200, Kind: "movie", Title: "B"})
		ep := put("s01e02.mkv", scrape.Meta{Source: "tmdb", ID: 300, Kind: "tv", Season: 1, Episode: 2, Title: "C"})
		put("s01e03.mkv", scrape.Meta{Source: "tmdb", ID: 300, Kind: "tv", Season: 1, Episode: 3, Title: "C"})
		put("other.mkv", scrape.Meta{Source: "bangumi", ID: 100, Kind: "movie", Title: "D"})
		if err := a.meta().store.Put("gone|/x.mkv", scrape.Meta{Source: "tmdb", ID: 100, Kind: "movie", Title: "A"}); err != nil {
			t.Fatal(err)
		}
		// Left half-way after it was watched at Trakt: its place stays.
		a.store.UpsertHistory(store.HistoryEntry{Path: half, DurationSec: 1000, PositionSec: 400, PlayedAt: time.Now().UnixMilli()})

		st, err := a.TraktSignIn()
		if err != nil || st.Code != "ABCD1234" || st.URL != "https://auth.trakt.tv/activate/ABCD1234" {
			t.Fatalf("sign-in: %+v %v", st, err)
		}
		soon(t, "the first sync", func() bool { s := a.TraktState(); return s.User == "ann" && s.Synced > 0 && !s.Syncing })
		want := []string{store.MediaID(film), store.MediaID(ep)}
		got := slices.Clone(a.store.Snapshot().Watched)
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("marked %v, want %v", got, want)
		}
		if l := f.told(); len(l) != 2 || l[0] != "read " {
			t.Fatalf("read: %q", l)
		}
		// Nothing new: nothing is read. Something new: only that.
		a.traktSync(false)
		if l := f.told(); len(l) != 0 {
			t.Fatalf("read again: %q", l)
		}
		f.set(func() { f.activity++; f.movies = f.movies[:1] })
		a.traktSync(false)
		if l := f.told(); len(l) != 1 || l[0] != "read 2026-12-01T10:00:00.000Z" {
			t.Fatalf("news: %q", l)
		}
		// A file that is matched later is marked then.
		late := put("late.mkv", scrape.Meta{Source: "tmdb", ID: 100, Kind: "movie"})
		a.traktMatched("local|"+late, scrape.Meta{Source: "tmdb", ID: 100, Kind: "movie"})
		if !slices.Contains(a.store.Snapshot().Watched, store.MediaID(late)) {
			t.Fatal("a late match isn't marked")
		}

		// Marks by hand. One that Trakt has isn't sent again.
		a.traktMarkFiles([]store.WatchedItem{{Path: film}}, true)
		a.traktMarkFiles([]store.WatchedItem{{Path: "/unknown.mkv"}}, false)
		if l := f.told(); len(l) != 0 {
			t.Fatalf("sent %q", l)
		}
		a.traktMarkFiles([]store.WatchedItem{{Path: film}, {Path: ep}}, false)
		if l := f.told(); len(l) != 1 || !strings.HasPrefix(l[0], "/sync/history/remove ") || !strings.Contains(l[0], `"movies":[{"ids":{"tmdb":100}}]`) || !strings.Contains(l[0], `"shows":[{"ids":{"tmdb":300},"seasons":[{"episodes":[{"number":2}],"number":1}]}]`) {
			t.Fatalf("removed: %q", l)
		}
		a.traktMarkFiles([]store.WatchedItem{{Path: film}}, true)
		if l := f.told(); len(l) != 1 || !strings.HasPrefix(l[0], `/sync/history {"movies":[{"ids":{"tmdb":100},"watched_at":"`) {
			t.Fatalf("added: %q", l)
		}

		if err := a.TraktSignOut(); err != nil {
			t.Fatal(err)
		}
		soon(t, "the sign-out", func() bool { l := f.told(); return len(l) == 1 && strings.HasPrefix(l[0], "/oauth/revoke") })
		if _, err := os.Stat(a.traktDir()); err == nil || a.TraktState().User != "" {
			t.Fatal("something is left of the sign-in")
		}
	})
}

func TestTraktPlaying(t *testing.T) {
	tick := withPlaybackClock(t)
	f := useTrakt(t)
	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		signedIn(t, a, f)
		_ = a.meta().store.Put("local|/ep.mkv", scrape.Meta{Source: "tmdb", ID: 300, Kind: "tv", Season: 1, Episode: 2})
		_ = a.meta().store.Put("local|/film.mkv", scrape.Meta{Source: "tmdb", ID: 100, Kind: "movie"})
		_ = a.meta().store.Put("local|/none.mkv", scrape.Meta{Source: "tmdb", ID: 300, Kind: "tv", Season: 1, Episode: 99})
		see := func(p string, pos float64, playing bool) {
			a.observePlayback(mpv.LiveSnapshot{Running: p != "", Path: p, TimePos: pos, Duration: 1000, Playing: playing}, func() mpv.PlayRequest { return mpv.PlayRequest{Path: p, ServerID: "local"} })
		}
		idle := func() {
			t.Helper()
			soon(t, "all told", func() bool {
				traktSvc.mu.Lock()
				defer traktSvc.mu.Unlock()
				return !traktSvc.working
			})
		}
		is := func(step string, want ...string) {
			t.Helper()
			idle()
			if got := f.told(); !slices.Equal(got, want) {
				t.Fatalf("%s: told %q, want %q", step, got, want)
			}
		}
		queue := func() int {
			es, _ := os.ReadDir(filepath.Join(a.traktDir(), "queue"))
			return len(es)
		}
		const ep = `{"episode":{"ids":{"trakt":555}},"progress":`
		const film = `{"movie":{"ids":{"tmdb":100}},"progress":`

		see("/ep.mkv", 0, true)
		is("begins", "/scrobble/start "+ep+"0}")
		tick(100 * time.Second)
		see("/ep.mkv", 100, true)
		tick(100 * time.Second)
		see("/ep.mkv", 200, false)
		see("/ep.mkv", 200, true)
		is("a short pause", "/scrobble/start "+ep+"20}")
		tick(100 * time.Second)
		see("/ep.mkv", 300, false)
		is("a pause", "/scrobble/pause "+ep+"30}")
		see("/ep.mkv", 300, true)
		tick(650 * time.Second)
		see("/ep.mkv", 950, true)
		// The next film: the end of the first is told once.
		see("/film.mkv", 0, true)
		a.endPlayback(mpv.PlayRequest{Path: "/ep.mkv"}, 1000, 1000)
		is("another film", "/scrobble/stop "+ep+"95}", "/scrobble/start "+film+"0}")
		if queue() != 0 {
			t.Fatal("a film told of is still kept")
		}
		if w := traktSvc.watched(a.traktDir()); w.Items["e300/1/2"] == 0 {
			t.Fatalf("not noted as watched: %v", w.Items)
		}
		a.endPlayback(mpv.PlayRequest{Path: "/film.mkv"}, 500, 1000)
		see("/film.mkv", 500, false)
		see("", 0, false)
		is("stopped half-way", "/scrobble/stop "+film+"50}")
		// Closing the player: its position falls back to 0 before it is gone.
		see("/film.mkv", 100, true)
		a.endPlayback(mpv.PlayRequest{Path: "/film.mkv"}, 0, 0)
		see("/film.mkv", 0, true)
		see("/film.mkv", 2, true)
		see("", 0, false)
		is("closed", "/scrobble/stop "+film+"10}")

		// A stop at 99% would scrobble on Trakt even without a local retry.
		see("/film.mkv", 0, true)
		see("/film.mkv", 990, true)
		see("", 0, false)
		is("seek to credits", "/scrobble/pause "+film+"99}")
		if queue() != 0 || traktSvc.watched(a.traktDir()).Items["m100"] != 0 {
			t.Fatal("seek marked a movie watched")
		}

		// Trakt can't be reached: a film watched is told later, with its time.
		f.set(func() { f.down = true })
		see("/film.mkv", 10, true)
		tick(980 * time.Second)
		see("/film.mkv", 990, true)
		see("", 0, false)
		idle()
		if queue() != 1 {
			t.Fatal("the film isn't kept")
		}
		a.traktSync(false)
		if queue() != 1 || a.TraktState().Error == "" {
			t.Fatal("dropped while Trakt is down")
		}
		f.set(func() { f.down = false })
		a.traktSync(false)
		if l := f.told(); len(l) == 0 || !strings.HasPrefix(l[0], `/sync/history {"movies":[{"ids":{"tmdb":100},"watched_at":"`) || queue() != 0 || a.TraktState().Error != "" {
			t.Fatalf("told later: %q", l)
		}

		// An episode Trakt doesn't have, a file nobody knows.
		see("/none.mkv", 900, true)
		see("", 0, false)
		is("unknown there")
		if queue() != 0 {
			t.Fatal("an unknown episode is kept")
		}
		see("/what.mkv", 900, true)
		see("", 0, false)
		is("unknown here")

		// The token was turned down: renewed, and told again.
		f.set(func() { f.token = "other" })
		see("/film.mkv", 100, true)
		is("a new token", "/scrobble/start "+film+"10}")
		if acc, _ := readTrakt(a.traktDir()); acc.Token.Access != "access2" || acc.Token.Refresh != "refresh2" {
			t.Fatalf("renewed: %+v", acc.Token)
		}
		// No new one either: the user is asked to sign in, the film is kept.
		f.set(func() { f.token, f.denied = "other", true })
		tick(800 * time.Second)
		see("/film.mkv", 900, true)
		see("", 0, false)
		idle()
		if st := a.TraktState(); !st.Lost || st.User != "ann" || queue() != 1 {
			t.Fatalf("lost: %+v, %d kept", st, queue())
		}
		// Signed out: nothing at all is told.
		f.told()
		_ = a.TraktSignOut()
		see("/film.mkv", 100, true)
		see("", 0, false)
		is("signed out")
	})
}
