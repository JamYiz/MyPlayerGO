package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// fakeBangumi keeps one user's collection. Every subject has n episodes with
// the IDs subject*100+1…, whose sort goes on from the season before.
type fakeBangumi struct {
	mu   sync.Mutex
	down bool
	bad  bool // the token
	n    int
	sort int
	kind map[int]int
	seen map[int]bool // by episode ID
	log  []string
}

func (f *fakeBangumi) count(subject int) (c int) {
	for id := range f.seen {
		if id/100 == subject {
			c++
		}
	}
	return c
}

func (f *fakeBangumi) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.down:
		w.WriteHeader(http.StatusBadGateway)
		return
	case f.bad || r.Header.Get("Authorization") != "Bearer tok":
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var body struct {
		Type int   `json:"type"`
		IDs  []int `json:"episode_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	var subject int
	p := r.URL.Path
	q := r.URL.Query()
	list := func(own bool, s int) {
		var out []string
		for i := 1; i <= f.n; i++ {
			e := fmt.Sprintf(`{"id":%d,"ep":%d,"sort":%d}`, s*100+i, i, f.sort+i)
			if own {
				k := 0
				if f.seen[s*100+i] {
					k = 2
				}
				e = fmt.Sprintf(`{"episode":%s,"type":%d}`, e, k)
			}
			out = append(out, e)
		}
		fmt.Fprintf(w, `{"data":[%s],"total":%d}`, strings.Join(out, ","), f.n)
	}
	switch {
	case p == "/v0/me":
		fmt.Fprint(w, `{"username":"ann","nickname":"Ann"}`)
	case p == "/v0/episodes":
		fmt.Sscan(q.Get("subject_id"), &subject)
		list(false, subject)
	case p == "/v0/users/ann/collections":
		var out []string
		for s, k := range f.kind {
			if fmt.Sprint(k) == q.Get("type") && q.Get("subject_type") == "2" {
				out = append(out, fmt.Sprintf(`{"subject_id":%d,"type":%d,"ep_status":%d}`, s, k, f.count(s)))
			}
		}
		fmt.Fprintf(w, `{"data":[%s],"total":%d}`, strings.Join(out, ","), len(out))
	case strings.HasPrefix(p, "/v0/users/ann/collections/"):
		fmt.Sscan(filepath.Base(p), &subject)
		if f.kind[subject] == 0 {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"subject_id":%d,"type":%d}`, subject, f.kind[subject])
	case strings.HasSuffix(p, "/episodes"):
		fmt.Sscan(filepath.Base(filepath.Dir(p)), &subject)
		if f.kind[subject] == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet {
			list(true, subject)
			return
		}
		f.log = append(f.log, fmt.Sprintf("%d: %v = %d", subject, body.IDs, body.Type))
		for _, id := range body.IDs {
			if body.Type == 2 {
				f.seen[id] = true
			} else {
				delete(f.seen, id)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		fmt.Sscan(filepath.Base(p), &subject)
		f.kind[subject] = body.Type
		f.log = append(f.log, fmt.Sprintf("%d is %d", subject, body.Type))
		w.WriteHeader(http.StatusAccepted)
	}
}

func (f *fakeBangumi) set(g func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g()
}

func TestBangumi(t *testing.T) {
	useTrakt(t)
	f := &fakeBangumi{n: 3, sort: 28, kind: map[int]int{400602: bangumi.Done, 7: bangumi.Doing, 999: bangumi.Doing}, seen: map[int]bool{701: true}}
	s := httptest.NewServer(f)
	defer s.Close()
	pace := bangumi.Pace
	bangumi.Pace = time.Millisecond
	bgmOnce = sync.Once{}
	defer func() { bangumi.Pace = pace; bgmOnce, bgmSvc = sync.Once{}, nil }()

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		// No newer table is asked for: this one is fresh.
		dir := t.TempDir()
		raw, err := os.ReadFile("../bangumi/table.json.gz")
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, "table.json.gz"), raw, 0o644)
		bgmOnce.Do(func() {
			bgmSvc = &bgmService{cl: &bangumi.Client{HTTP: http.DefaultClient, API: s.URL}, tables: &bangumi.Tables{Dir: dir, HTTP: http.DefaultClient}}
		})
		put := func(p string, m scrape.Meta) string {
			if err := a.meta().store.Put("local|"+p, m); err != nil {
				t.Fatal(err)
			}
			return p
		}
		tv := func(source string, id, season, ep int) scrape.Meta {
			return scrape.Meta{Source: source, ID: id, Kind: "tv", Season: season, Episode: ep}
		}
		first := put("/f/01.mkv", tv("tmdb", 209867, 1, 1))  // 400602, finished there
		later := put("/f/30.mkv", tv("tmdb", 209867, 1, 30)) // 515759, its 2nd
		last := put("/f/31.mkv", tv("tmdb", 209867, 1, 31))
		beyond := put("/f/99.mkv", tv("tmdb", 209867, 1, 99)) // more than it has
		own1 := put("/g/01.mkv", tv("bangumi", 7, 1, 1))
		own2 := put("/g/30.mkv", tv("bangumi", 7, 2, 30)) // counted on: its 2nd
		other := put("/h/01.mkv", tv("tmdb", 1396, 1, 1)) // no animation
		film := put("/film.mkv", scrape.Meta{Source: "bangumi", ID: 8, Kind: "movie"})

		told := func(step string, want ...string) {
			t.Helper()
			soon(t, step, func() bool { return a.bgm().idle() })
			f.mu.Lock()
			got := f.log
			f.log = nil
			f.mu.Unlock()
			if !slices.Equal(got, want) {
				t.Fatalf("%s: %q, want %q", step, got, want)
			}
		}
		marked := func(p string) bool {
			return slices.Contains(a.store.Snapshot().Watched, store.MediaID(p))
		}

		if _, err := a.BangumiSignIn("wrong"); err == nil || a.BangumiState().User != "" {
			t.Fatal("a wrong token was taken")
		}
		if st, err := a.BangumiSignIn(" tok\n"); err != nil || st.User != "Ann" || !st.Servers {
			t.Fatalf("sign-in: %+v %v", st, err)
		}
		soon(t, "the first sync", func() bool { st := a.BangumiState(); return st.Synced > 0 && !st.Syncing })
		for p, want := range map[string]bool{first: true, own1: true, own2: false, later: false, beyond: false, other: false, film: false} {
			if marked(p) != want {
				t.Errorf("%s: marked %v", p, !want)
			}
		}
		told("reading changes nothing")

		// Watched to the end: into the collection, the episode, and with the
		// last one the subject is finished.
		see := func(p string, pos float64) {
			req := func() mpv.PlayRequest { return mpv.PlayRequest{Path: p, ServerID: "local"} }
			a.observePlayback(mpv.LiveSnapshot{Running: true, Path: p, TimePos: pos, Duration: 1000, Playing: true}, req)
			a.observePlayback(mpv.LiveSnapshot{}, req)
		}
		see(later, 500)
		told("half of it")
		see(later, 950)
		told("the 2nd", "515759 is 3", "515759: [51575902] = 2")
		see(beyond, 950)
		see(other, 950)
		told("not known there")
		item := func(p string) []store.WatchedItem { return []store.WatchedItem{{ID: store.MediaID(p), Path: p}} }
		a.bgmMarkFiles(append(item(last), item(later)...), true)
		told("the 3rd", "515759: [51575903] = 2")
		f.set(func() { f.seen[51575901] = true; delete(f.seen, 51575903) })
		a.bgmMarkFiles(item(last), true)
		told("the last one missing", "515759: [51575903] = 2", "515759 is 2")
		a.bgmMarkFiles(item(film), true)
		told("a film", "8 is 2")

		// Unwatched again: told, but a finished subject stays finished, and the
		// next sync doesn't mark the file again.
		_ = a.store.Update(func(st *store.State) { st.SetWatched(append(item(first), item(own1)...), false) })
		a.bgmMarkFiles(append(item(first), item(own1)...), false)
		told("unwatched", "7: [701] = 0")
		a.bgmSync(true)
		if marked(first) || marked(own1) {
			t.Fatal("marked again")
		}
		a.bgmMarkFiles(item(first), true)
		a.bgmSync(false)
		if !marked(first) {
			t.Fatal("watched again, but not marked")
		}
		told("seen again", "400602: [40060201] = 2") // finished without its episodes marked

		// Media servers: by the show's TMDB ID; not with the switch off.
		ep := vfs.OutsideItem{Type: "Episode", Show: map[string]string{"tmdb": "209867"}, Season: 1, Episode: 29}
		f.set(func() { f.seen, f.kind = map[int]bool{}, map[int]int{} })
		a.bgmMarkServer(store.MountServer{}, ep, nil, true)
		told("a server's", "515759 is 3", "515759: [51575901] = 2")
		a.BangumiServers(false)
		a.bgmMarkServer(store.MountServer{}, ep, nil, false)
		told("switched off")

		// Out of reach: later. The token ends: asked for again, nothing lost.
		f.set(func() { f.down = true })
		see(own2, 950)
		told("down")
		a.bgmSync(false)
		if a.BangumiState().Error == "" {
			t.Fatal("no error")
		}
		f.set(func() { f.down, f.bad = false, true })
		a.bgmSync(false)
		if st := a.BangumiState(); !st.Lost || st.User != "Ann" {
			t.Fatalf("%+v", st)
		}
		f.set(func() { f.bad = false })
		if st, err := a.BangumiSignIn("tok"); err != nil || st.Lost || st.Servers {
			t.Fatalf("again: %+v %v", st, err)
		}
		soon(t, "the kept one", func() bool { st := a.BangumiState(); return st.Synced > 0 && !st.Syncing })
		told("the kept one", "7 is 3", "7: [702] = 2")
		_ = a.BangumiSignOut()
		see(own2, 950)
		told("signed out")
		if _, err := os.Stat(a.bgmDir()); err == nil {
			t.Fatal("something is left")
		}
	})
}

/* ---------- Season Mapping & Conflict Regression Suite ---------- */

type mockBgmReq struct {
	Method  string
	Path    string
	Query   string
	Auth    string
	Subject int
	Type    int
	IDs     []int
}

type mockBgmEp struct {
	ID      int
	Subject int
	Type    int // 0: proper, 1: SP
	Ep      float64
	Sort    float64
}

type mockBangumiServer struct {
	mu          sync.Mutex
	token       string
	user        string
	statusAll   int // if != 0, return this HTTP status for all requests
	statusEpGet int // if != 0, return this HTTP status for GET /v0/episodes/{id}
	subjects    map[int][]mockBgmEp
	episodes    map[int]mockBgmEp
	kind        map[int]int
	seen        map[int]bool
	reqs        []mockBgmReq
	writes      []mockBgmReq
}

func newMockBangumiServer() *mockBangumiServer {
	return &mockBangumiServer{
		token:    "tok",
		user:     "ann",
		subjects: map[int][]mockBgmEp{},
		episodes: map[int]mockBgmEp{},
		kind:     map[int]int{},
		seen:     map[int]bool{},
	}
}

func (m *mockBangumiServer) addSubject(subject int, eps ...mockBgmEp) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subjects[subject] = append([]mockBgmEp(nil), eps...)
	for _, e := range eps {
		if e.Subject == 0 {
			e.Subject = subject
		}
		m.episodes[e.ID] = e
	}
}

func (m *mockBangumiServer) addRange(subject, count, baseID, sortOffset int) {
	eps := make([]mockBgmEp, 0, count)
	for i := 1; i <= count; i++ {
		eps = append(eps, mockBgmEp{
			ID:      baseID + i,
			Subject: subject,
			Type:    0,
			Ep:      float64(i),
			Sort:    float64(sortOffset + i),
		})
	}
	m.addSubject(subject, eps...)
}

func (m *mockBangumiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := r.URL.Path
	q := r.URL.Query()
	var body struct {
		Type int   `json:"type"`
		IDs  []int `json:"episode_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	rec := mockBgmReq{
		Method: r.Method,
		Path:   p,
		Query:  r.URL.RawQuery,
		Auth:   r.Header.Get("Authorization"),
		Type:   body.Type,
		IDs:    append([]int(nil), body.IDs...),
	}
	m.reqs = append(m.reqs, rec)

	if m.statusAll != 0 {
		w.WriteHeader(m.statusAll)
		return
	}

	// Public single-episode endpoint: /v0/episodes/{id}
	if r.Method == http.MethodGet && strings.HasPrefix(p, "/v0/episodes/") {
		if m.statusEpGet != 0 {
			w.WriteHeader(m.statusEpGet)
			return
		}
		id, err := strconv.Atoi(strings.TrimPrefix(p, "/v0/episodes/"))
		if err != nil || id <= 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ep, ok := m.episodes[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":         ep.ID,
			"subject_id": ep.Subject,
			"type":       ep.Type,
			"ep":         ep.Ep,
			"sort":       ep.Sort,
			"airdate":    "2013-12-15",
		})
		return
	}

	// Public subject episodes list: /v0/episodes?subject_id=...&type=0
	if r.Method == http.MethodGet && p == "/v0/episodes" {
		subject, _ := strconv.Atoi(q.Get("subject_id"))
		var out []map[string]any
		for _, ep := range m.subjects[subject] {
			if q.Get("type") == "0" && ep.Type != 0 {
				continue
			}
			out = append(out, map[string]any{
				"id": ep.ID, "type": ep.Type, "ep": ep.Ep, "sort": ep.Sort,
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out, "total": len(out)})
		return
	}

	if r.Header.Get("Authorization") != "Bearer "+m.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	switch {
	case p == "/v0/me":
		fmt.Fprintf(w, `{"username":%q,"nickname":"Ann"}`, m.user)
	case p == "/v0/users/"+m.user+"/collections":
		var out []map[string]any
		for s, k := range m.kind {
			if fmt.Sprint(k) == q.Get("type") && q.Get("subject_type") == "2" {
				cnt := 0
				for _, ep := range m.subjects[s] {
					if m.seen[ep.ID] {
						cnt++
					}
				}
				out = append(out, map[string]any{"subject_id": s, "type": k, "ep_status": cnt, "subject": map[string]any{"eps": len(m.subjects[s])}})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out, "total": len(out)})
	case strings.HasPrefix(p, "/v0/users/"+m.user+"/collections/"):
		subject, _ := strconv.Atoi(filepath.Base(p))
		k := m.kind[subject]
		if k == 0 {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"subject_id":%d,"type":%d}`, subject, k)
	case strings.HasPrefix(p, "/v0/users/-/collections/") && strings.HasSuffix(p, "/episodes"):
		subject, _ := strconv.Atoi(filepath.Base(filepath.Dir(p)))
		if m.kind[subject] == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet {
			var out []map[string]any
			for _, ep := range m.subjects[subject] {
				if q.Get("episode_type") == "0" && ep.Type != 0 {
					continue
				}
				k := 0
				if m.seen[ep.ID] {
					k = bangumi.Done
				}
				out = append(out, map[string]any{
					"episode": map[string]any{"id": ep.ID, "type": ep.Type, "ep": ep.Ep, "sort": ep.Sort},
					"type":    k,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": out, "total": len(out)})
			return
		}
		rec.Subject = subject
		m.writes = append(m.writes, rec)
		for _, id := range body.IDs {
			if body.Type == bangumi.Done {
				m.seen[id] = true
			} else {
				delete(m.seen, id)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(p, "/v0/users/-/collections/"):
		subject, _ := strconv.Atoi(filepath.Base(p))
		rec.Subject = subject
		m.writes = append(m.writes, rec)
		m.kind[subject] = body.Type
		w.WriteHeader(http.StatusAccepted)
	default:
		http.NotFound(w, r)
	}
}

func (m *mockBangumiServer) popWrites() []mockBgmReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.writes
	m.writes = nil
	return out
}

func (m *mockBangumiServer) popReqs() []mockBgmReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.reqs
	m.reqs = nil
	return out
}

func setupMockBangumi(t *testing.T, a *AppAPI, m *mockBangumiServer) {
	t.Helper()
	ts := httptest.NewServer(m)
	t.Cleanup(ts.Close)
	pace := bangumi.Pace
	bangumi.Pace = time.Millisecond
	bgmOnce = sync.Once{}
	t.Cleanup(func() {
		bangumi.Pace = pace
		bgmOnce, bgmSvc = sync.Once{}, nil
	})
	dir := t.TempDir()
	raw, err := os.ReadFile("../bangumi/table.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "table.json.gz"), raw, 0o644)
	bgmOnce.Do(func() {
		bgmSvc = &bgmService{
			cl:     &bangumi.Client{HTTP: ts.Client(), API: ts.URL},
			tables: &bangumi.Tables{Dir: dir, HTTP: ts.Client()},
		}
	})
	if st, err := a.BangumiSignIn(m.token); err != nil || st.User == "" || !st.Servers {
		t.Fatalf("BangumiSignIn: %+v %v", st, err)
	}
	soon(t, "initial bangumi sync", func() bool { st := a.BangumiState(); return st.Synced > 0 && !st.Syncing })
	m.popWrites()
	m.popReqs()
}

func addFakeEmbyServer(t *testing.T, a *AppAPI, id string, h http.HandlerFunc) store.MountServer {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Users/AuthenticateByName" {
			fmt.Fprint(w, `{"AccessToken":"emby-tok","User":{"Id":"u1"}}`)
			return
		}
		h(w, r)
	}))
	t.Cleanup(ts.Close)
	addr := ts.Listener.Addr().(*net.TCPAddr)
	srv := store.MountServer{
		ID:       id,
		Name:     "MockEmby",
		Protocol: "Emby",
		Scheme:   "http",
		Host:     "127.0.0.1",
		Port:     addr.Port,
		Username: "tester",
		Password: "pw",
	}
	if err := a.store.Update(func(st *store.State) { st.Servers = append(st.Servers, srv) }); err != nil {
		t.Fatal(err)
	}
	return srv
}

func finishEmbyPlay(a *AppAPI, req mpv.PlayRequest) {
	a.observePlayback(mpv.LiveSnapshot{Running: true, Path: req.Path, TimePos: 950, Duration: 1000, Playing: true}, func() mpv.PlayRequest { return req })
	a.observePlayback(mpv.LiveSnapshot{}, func() mpv.PlayRequest { return req })
}

func queueFiles(qdir string) []string {
	es, _ := os.ReadDir(qdir)
	var out []string
	for _, e := range es {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".json" {
			out = append(out, e.Name())
		}
	}
	return out
}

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
		finishEmbyPlay(a, req)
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
		finishEmbyPlay(a, req)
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
		finishEmbyPlay(a, req)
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
			finishEmbyPlay(a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://" + itemID, ReportItemID: itemID})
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
		a.observePlayback(mpv.LiveSnapshot{Running: true, Path: "/tv/missing-ep.mkv", TimePos: 950, Duration: 1000, Playing: true}, func() mpv.PlayRequest { return mpv.PlayRequest{ServerID: "local", Path: "/tv/missing-ep.mkv"} })
		a.observePlayback(mpv.LiveSnapshot{}, func() mpv.PlayRequest { return mpv.PlayRequest{ServerID: "local", Path: "/tv/missing-ep.mkv"} })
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
		a.markElsewhere(srv, "series-fg", true)
		if s12FetchCount.Load() != 0 || s13FetchCount.Load() != 0 {
			t.Fatalf("Trakt-only markElsewhere fetched Emby seasons: s12=%d s13=%d", s12FetchCount.Load(), s13FetchCount.Load())
		}
		_ = a.TraktSignOut()

		// Now sign in to Bangumi and mark the whole Series watched.
		setupMockBangumi(t, a, m)
		a.markElsewhere(srv, "series-fg", true)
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
		a.markElsewhere(srv, "series-fg", false)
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

func TestBangumiRetryQueueOldFormatAuthAndAccountIsolation(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(126512, 21, 487574, 0) // ep 8 -> 487582
	m.addRange(515759, 3, 51575900, 28)
	m.addRange(7, 3, 700, 0)

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)

		// 1. Online episode-ID resolution fails with 429 then 502 -> preserved in queue (not dropped), succeeds after recovery!
		m.mu.Lock()
		m.statusEpGet = http.StatusTooManyRequests
		m.mu.Unlock()
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 12, Episode: 8,
			IDs: map[string]string{"bangumi": "487582"},
		}, nil, true)
		if fs := queueFiles(filepath.Join(a.bgmDir(), "queue")); len(fs) != 1 {
			t.Fatalf("expected 1 queued pending item after 429, got %d: %v", len(fs), fs)
		}
		m.mu.Lock()
		m.statusEpGet = http.StatusBadGateway
		m.mu.Unlock()
		a.bgmSync(false)
		if fs := queueFiles(filepath.Join(a.bgmDir(), "queue")); len(fs) != 1 {
			t.Fatalf("expected pending item retained after 502, got %d: %v", len(fs), fs)
		}
		// Simulate restart & recovery: drain queue cleanly.
		m.mu.Lock()
		m.statusEpGet = 0
		m.mu.Unlock()
		a.bgmSync(false)
		if fs := queueFiles(filepath.Join(a.bgmDir(), "queue")); len(fs) != 0 {
			t.Fatalf("expected queue drained after recovery, got %d: %v", len(fs), fs)
		}
		writes := m.popWrites()
		if len(writes) != 2 || writes[1].Subject != 126512 || !slices.Equal(writes[1].IDs, []int{487582}) {
			t.Fatalf("recovered pending item writes = %+v", writes)
		}

		// 2. Permanent 404 pending item MUST NOT block a subsequent valid queue item!
		qdir := filepath.Join(a.bgmDir(), "queue")
		_ = writeJSONFile(filepath.Join(qdir, "1000-0001.json"), bgmChange{
			Pending:    []bgmPending{{Season: 12, Episode: 8, EpisodeID: 99999999}},
			On:         true,
			FromServer: true,
		})
		// Legacy old-format queue items:
		// - corrupt old TV ref without ep (must be dropped, NOT mark 7 Done!)
		// - valid old episode ref (515759 ep 2)
		// - valid old movie ref (subject 88)
		_ = os.WriteFile(filepath.Join(qdir, "1000-0002.json"), []byte(`{"refs":[{"subject":7,"loose":true}],"on":true}`), 0o600)
		_ = os.WriteFile(filepath.Join(qdir, "1000-0003.json"), []byte(`{"refs":[{"subject":515759,"ep":2}],"on":true}`), 0o600)
		_ = os.WriteFile(filepath.Join(qdir, "1000-0004.json"), []byte(`{"refs":[{"subject":88}],"on":true}`), 0o600)

		a.bgmSync(false)
		if fs := queueFiles(qdir); len(fs) != 0 {
			t.Fatalf("expected all queue items processed/dropped, left %d: %v", len(fs), fs)
		}
		writes = m.popWrites()
		if m.kind[7] != 0 {
			t.Fatalf("corrupt old TV ref marked subject 7 Done! kind=%d", m.kind[7])
		}
		if !m.seen[51575902] || m.kind[88] != bangumi.Done {
			t.Fatalf("subsequent legacy queue items were blocked or lost: seen=%v kind=%v writes=%+v", m.seen, m.kind, writes)
		}

		// 3. NoServers turned off while a server item is queued -> must NOT send!
		_ = writeJSONFile(filepath.Join(qdir, "2000-0001.json"), bgmChange{
			Refs:       []bgmRef{{Subject: 126512, Ep: 9, EpisodeID: 487583}},
			On:         true,
			FromServer: true,
		})
		a.BangumiServers(false)
		a.bgmSync(false)
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("queued server item sent despite NoServers=true: %+v", w)
		}
		a.BangumiServers(true)

		// 4. 401 marks Lost, keeps queue, replays after re-sign-in.
		m.mu.Lock()
		m.token = "tok2"
		m.mu.Unlock()
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 12, Episode: 11,
			SeasonIDs: map[string]string{"bangumi": "126512"},
		}, nil, true)
		if !a.BangumiState().Lost {
			t.Fatal("expected Lost after 401")
		}
		if fs := queueFiles(qdir); len(fs) != 1 {
			t.Fatalf("expected queue retained on 401, got %d: %v", len(fs), fs)
		}
		if _, err := a.BangumiSignIn("tok2"); err != nil {
			t.Fatalf("re-sign-in: %v", err)
		}
		soon(t, "replay after 401", func() bool { st := a.BangumiState(); return st.Synced > 0 && !st.Syncing && !st.Lost })
		if !m.seen[487585] {
			t.Fatalf("queued item not replayed after re-sign-in: seen=%v", m.seen)
		}
		m.popWrites()

		// 5. Account switch during async Emby lookup: old event MUST NOT write to new account!
		lookupStarted := make(chan struct{})
		releaseLookup := make(chan struct{})
		srv := addFakeEmbyServer(t, a, "emby-switch", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/Users/u1/Items/ep-slow" {
				close(lookupStarted)
				<-releaseLookup
				fmt.Fprint(w, `{"Id":"ep-slow","Type":"Episode","SeriesId":"s1","SeasonId":"sea12","ParentIndexNumber":12,"IndexNumber":12,"ProviderIds":{"Bangumi":"487586"}}`)
				return
			}
			if r.URL.Path == "/Users/u1/Items/sea12" {
				fmt.Fprint(w, `{"Id":"sea12","Type":"Season","SeriesId":"s1","IndexNumber":12,"ProviderIds":{"Bangumi":"126512"}}`)
				return
			}
			fmt.Fprint(w, `{"Id":"s1","Type":"Series"}`)
		})
		finishEmbyPlay(a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://slow", ReportItemID: "ep-slow"})
		<-lookupStarted
		// Switch Bangumi user on this profile before the slow Emby lookup finishes!
		m.mu.Lock()
		m.user = "bob"
		m.token = "bob-tok"
		m.mu.Unlock()
		if _, err := a.BangumiSignIn("bob-tok"); err != nil {
			t.Fatalf("switch bangumi user: %v", err)
		}
		soon(t, "bob sync", func() bool { st := a.BangumiState(); return st.Synced > 0 && !st.Syncing })
		m.popWrites()
		close(releaseLookup)
		soon(t, "slow lookup done", func() bool { return a.bgm().idle() })
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("old user event wrote after switching Bangumi user: %+v", w)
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
		finishEmbyPlay(a, cd1)
		soon(t, "cd1", func() bool { return a.bgm().idle() })
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("CD1 marked movie watched early: %+v", w)
		}
		// CD2 ends (MoreParts=false, MovieID=movie-root, ReportItemID=movie-cd2) -> marks movie 8888 Done!
		cd2 := mpv.PlayRequest{ServerID: srv.ID, Path: "stream://cd2", ReportItemID: "movie-cd2", MovieID: "movie-root", MoreParts: false}
		finishEmbyPlay(a, cd2)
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
		finishEmbyPlay(a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://s12e05-down", ReportItemID: "s12e05-down"})
		soon(t, "s12e05 down", func() bool { return a.bgm().idle() })
		if w := m.popWrites(); len(w) != 0 || m.seen[12373505] || m.kind[123735] != 0 {
			t.Fatalf("S12E05 wrote to 123735 during series 503: writes=%+v seen=%v kind=%d", w, m.seen, m.kind[123735])
		}

		// 2. Transient 503 on series recovers on retry -> marks S12E08 (487582) under 126512.
		finishEmbyPlay(a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://s12e08-flaky", ReportItemID: "s12e08-flaky"})
		soon(t, "s12e08 flaky", func() bool { return a.bgm().idle() })
		if !m.seen[487582] || m.kind[126512] != bangumi.Doing {
			t.Fatalf("transient 503 retry should have marked 487582 under 126512: seen=%v kind=%v", m.seen, m.kind)
		}
		m.popWrites()

		// 3. Upstream series succeeds with empty ProviderIds -> season-only 126512 works normally.
		finishEmbyPlay(a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://s12e07-empty-show", ReportItemID: "s12e07-empty-show"})
		soon(t, "s12e07 empty show", func() bool { return a.bgm().idle() })
		if !m.seen[487581] {
			t.Fatalf("season-only path with valid empty series failed: seen=%v", m.seen)
		}
	})
}

func TestBangumiGuardBeforeEveryRemoteWrite(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(126512, 21, 487574, 0)
	// Single-episode subject 700001 to trigger POST Doing -> PATCH -> POST Done.
	m.addRange(700001, 1, 70000100, 0)

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)
		var hook func(r *http.Request)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hook != nil {
				hook(r)
			}
			m.ServeHTTP(w, r)
		}))
		defer proxy.Close()
		a.bgm().cl = &bangumi.Client{API: proxy.URL, HTTP: proxy.Client()}

		ep := vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 8, SeasonIDs: map[string]string{"bangumi": "126512"}, IDs: map[string]string{"bangumi": "487582"}}

		// 1. Disable server sync during GET /v0/episodes -> neither POST Doing nor PATCH runs.
		hook = func(r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/v0/episodes" {
				a.BangumiServers(false)
			}
		}
		a.bgmMarkServer(store.MountServer{}, ep, nil, true)
		if w := m.popWrites(); len(w) != 0 || m.seen[487582] || m.kind[126512] != 0 {
			t.Fatalf("disabled during GET episodes still wrote: %+v", w)
		}

		// 2. Disable server sync AFTER POST Doing returns and BEFORE PATCH -> PATCH must NOT be sent.
		a.BangumiServers(true)
		var postDone atomic.Bool
		hook = nil
		proxy2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			m.ServeHTTP(w, r)
			if r.Method == http.MethodPost && r.URL.Path == "/v0/users/-/collections/126512" && !postDone.Swap(true) {
				a.BangumiServers(false)
			}
		}))
		defer proxy2.Close()
		a.bgm().cl = &bangumi.Client{API: proxy2.URL, HTTP: proxy2.Client()}
		a.bgmMarkServer(store.MountServer{}, ep, nil, true)
		writes := m.popWrites()
		if m.seen[487582] {
			t.Fatalf("PATCH still sent after disabling between POST Doing and PATCH: %+v", writes)
		}
		for _, w := range writes {
			if w.Method == http.MethodPatch {
				t.Fatalf("unexpected PATCH after disable: %+v", w)
			}
		}

		// 3. Disable server sync AFTER PATCH and BEFORE POST Done -> POST Done must NOT be sent.
		a.BangumiServers(true)
		var patchDone atomic.Bool
		proxy3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			m.ServeHTTP(w, r)
			if r.Method == http.MethodPatch && r.URL.Path == "/v0/users/-/collections/700001/episodes" && !patchDone.Swap(true) {
				a.BangumiServers(false)
			}
		}))
		defer proxy3.Close()
		a.bgm().cl = &bangumi.Client{API: proxy3.URL, HTTP: proxy3.Client()}
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Episode", Season: 1, Episode: 1,
			SeasonIDs: map[string]string{"bangumi": "700001"},
		}, nil, true)
		if m.kind[700001] == bangumi.Done {
			t.Fatalf("POST Done still sent after disabling between PATCH and POST Done")
		}
		m.popWrites()

		// 4. Disable server sync during movie GET collection -> movie POST Done must NOT be sent.
		a.BangumiServers(true)
		a.bgm().cl = &bangumi.Client{API: proxy.URL, HTTP: proxy.Client()}
		hook = func(r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/v0/users/ann/collections/8888" {
				a.BangumiServers(false)
			}
		}
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{
			Type: "Movie", IDs: map[string]string{"bangumi": "8888"},
		}, nil, true)
		if w := m.popWrites(); len(w) != 0 || m.kind[8888] != 0 {
			t.Fatalf("movie written after disabling server sync: %+v", w)
		}
	})
}

func TestBangumiQueuePreservesOrderOnPendingResolve(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(126512, 21, 487574, 0) // ep 8 -> 487582, ep 9 -> 487583

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)

		// 1. Watch (ep-ID-only, 429) -> later Unwatch (season ID) -> final state must be unwatched.
		ep8 := vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 8, IDs: map[string]string{"bangumi": "487582"}}
		m.mu.Lock()
		m.statusEpGet = http.StatusTooManyRequests
		m.mu.Unlock()
		a.bgmMarkServer(store.MountServer{}, ep8, nil, true)
		ep8WithSeason := ep8
		ep8WithSeason.SeasonIDs = map[string]string{"bangumi": "126512"}
		m.mu.Lock()
		m.statusEpGet = 0
		m.mu.Unlock()
		a.bgmMarkServer(store.MountServer{}, ep8WithSeason, nil, false)
		if m.seen[487582] {
			t.Fatalf("older queued watch overrode newer unwatch")
		}
		m.popWrites()

		// 2. Reverse order: already watched -> Unwatch (ep-ID-only, 429) -> later Watch -> final state must be watched.
		m.mu.Lock()
		m.kind[126512] = bangumi.Doing
		m.seen[487582] = true
		m.statusEpGet = http.StatusTooManyRequests
		m.mu.Unlock()
		a.bgmMarkServer(store.MountServer{}, ep8, nil, false)
		m.mu.Lock()
		m.statusEpGet = 0
		m.mu.Unlock()
		a.bgmMarkServer(store.MountServer{}, ep8WithSeason, nil, true)
		if !m.seen[487582] {
			t.Fatalf("older queued unwatch overrode newer watch")
		}
		m.popWrites()

		// 3. Same subject different episodes + simulated restart:
		// older ep 8 watch (pending, 429) -> newer ep 9 watch -> newer ep 8 unwatch -> restart & drain.
		m.mu.Lock()
		delete(m.seen, 487582)
		delete(m.seen, 487583)
		m.statusEpGet = http.StatusTooManyRequests
		m.mu.Unlock()
		a.bgmMarkServer(store.MountServer{}, ep8, nil, true)
		ep9 := vfs.OutsideItem{Type: "Episode", Season: 12, Episode: 9, SeasonIDs: map[string]string{"bangumi": "126512"}, IDs: map[string]string{"bangumi": "487583"}}
		a.bgmMarkServer(store.MountServer{}, ep9, nil, true)
		a.bgmMarkServer(store.MountServer{}, ep8WithSeason, nil, false)
		// Still blocked at head on 429; none of the 3 should have executed out of order.
		if m.seen[487582] || m.seen[487583] {
			t.Fatalf("later events jumped ahead of blocked pending head: seen=%v", m.seen)
		}
		// Simulate restart & recovery.
		m.mu.Lock()
		m.statusEpGet = 0
		m.mu.Unlock()
		a.bgmSync(false)
		if m.seen[487582] || !m.seen[487583] {
			t.Fatalf("unexpected final state after ordered drain: ep8=%v ep9=%v", m.seen[487582], m.seen[487583])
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

func TestBangumiLongPendingBatchChunksAndResumes(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(126512, 21, 487574, 0) // eps 1..5 -> 487575..487579

	oldChunk, oldBudget := bgmPendingChunkSize, bgmResolveBudget
	bgmPendingChunkSize = 2
	bgmResolveBudget = 5 * time.Second
	defer func() { bgmPendingChunkSize, bgmResolveBudget = oldChunk, oldBudget }()

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)
		var epGetCounts sync.Map
		var failFourth atomic.Bool
		failFourth.Store(true)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/episodes/") {
				id := strings.TrimPrefix(r.URL.Path, "/v0/episodes/")
				if id == "487578" && failFourth.Load() {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				v, _ := epGetCounts.LoadOrStore(id, new(atomic.Int32))
				v.(*atomic.Int32).Add(1)
			}
			m.ServeHTTP(w, r)
		}))
		defer proxy.Close()
		a.bgm().cl = &bangumi.Client{API: proxy.URL, HTTP: proxy.Client()}

		var eps []vfs.OutsideItem
		for i := 1; i <= 5; i++ {
			eps = append(eps, vfs.OutsideItem{
				Type: "Episode", Season: 12, Episode: i,
				IDs: map[string]string{"bangumi": strconv.Itoa(487574 + i)},
			})
		}
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{Type: "Series"}, eps, true)

		// Chunk 1 (eps 1, 2) must already be written; item 3 (487577) was resolved & persisted before item 4 hit 502!
		if !m.seen[487575] || !m.seen[487576] {
			t.Fatalf("first chunk should already be delivered before later 502: seen=%v", m.seen)
		}
		if m.seen[487578] || m.seen[487579] {
			t.Fatalf("items after 502 should not be written yet: seen=%v", m.seen)
		}
		// Recover from 502 and resume.
		failFourth.Store(false)
		a.bgmSync(false)
		for i := 1; i <= 5; i++ {
			id := 487574 + i
			if !m.seen[id] {
				t.Fatalf("ep %d (%d) missing after resume: seen=%v", i, id, m.seen)
			}
			v, ok := epGetCounts.Load(strconv.Itoa(id))
			if !ok || v.(*atomic.Int32).Load() != 1 {
				t.Fatalf("ep %d (%d) fetched %v times, want 1 (progress lost on retry)", i, id, v)
			}
		}
		if fs := queueFiles(filepath.Join(a.bgmDir(), "queue")); len(fs) != 0 {
			t.Fatalf("queue should be empty after resume, left %v", fs)
		}

		// Also verify short time budget splits a large batch across persisted chunks without re-fetching completed items.
		bgmPendingChunkSize = 100
		bgmResolveBudget = 35 * time.Millisecond
		var budgetGets sync.Map
		slowProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/episodes/") {
				time.Sleep(15 * time.Millisecond)
				id := strings.TrimPrefix(r.URL.Path, "/v0/episodes/")
				v, _ := budgetGets.LoadOrStore(id, new(atomic.Int32))
				v.(*atomic.Int32).Add(1)
			}
			m.ServeHTTP(w, r)
		}))
		defer slowProxy.Close()
		a.bgm().cl = &bangumi.Client{API: slowProxy.URL, HTTP: slowProxy.Client()}

		var moreEps []vfs.OutsideItem
		for i := 6; i <= 9; i++ {
			moreEps = append(moreEps, vfs.OutsideItem{
				Type: "Episode", Season: 12, Episode: i,
				IDs: map[string]string{"bangumi": strconv.Itoa(487574 + i)},
			})
		}
		a.bgmMarkServer(store.MountServer{}, vfs.OutsideItem{Type: "Series"}, moreEps, true)
		for i := 6; i <= 9; i++ {
			id := 487574 + i
			if !m.seen[id] {
				t.Fatalf("budget-chunked ep %d (%d) missing: seen=%v", i, id, m.seen)
			}
			v, ok := budgetGets.Load(strconv.Itoa(id))
			if !ok || v.(*atomic.Int32).Load() != 1 {
				t.Fatalf("budget-chunked ep %d (%d) fetched %v times, want 1", i, id, v)
			}
		}
	})
}

func TestBangumiPendingExpandWriteFailureKeepsOriginal(t *testing.T) {
	useTrakt(t)
	m := newMockBangumiServer()
	m.addRange(126512, 21, 487574, 0) // ep 8 -> 487582
	m.addRange(126513, 18, 490000, 0) // ep 1 -> 490001

	pc := newTestPC(t, "Alice", 1)
	pc.run(func(a *AppAPI) {
		setupMockBangumi(t, a, m)
		qdir := filepath.Join(a.bgmDir(), "queue")
		origPath := filepath.Join(qdir, "1700000000000000000-000001.json")
		if err := writeJSONFile(origPath, bgmChange{
			Pending: []bgmPending{
				{Season: 12, Episode: 8, EpisodeID: 487582},
				{Season: 13, Episode: 1, EpisodeID: 490001},
			},
			On:         true,
			FromServer: true,
			Source:     "episode_id",
		}); err != nil {
			t.Fatal(err)
		}

		// Fail writing the 2nd child file during expansion.
		var childWrites atomic.Int32
		bgmQueueWriteHook = func(path string) error {
			if strings.Contains(filepath.Base(path), "1700000000000000000-000001-") {
				if childWrites.Add(1) == 2 {
					return errors.New("injected disk full")
				}
			}
			return nil
		}
		defer func() { bgmQueueWriteHook = nil }()

		a.bgmSync(false)
		// Original pending file MUST still exist and no partial orphan child files should remain!
		fs := queueFiles(qdir)
		if !slices.Equal(fs, []string{"1700000000000000000-000001.json"}) {
			t.Fatalf("original pending file lost or orphan children left: %v", fs)
		}
		if w := m.popWrites(); len(w) != 0 {
			t.Fatalf("nothing should be sent when child persist failed: %+v", w)
		}

		// Clear fault and retry -> both subjects succeed cleanly and queue drains.
		bgmQueueWriteHook = nil
		a.bgmSync(false)
		if !m.seen[487582] || !m.seen[490001] {
			t.Fatalf("retry after write failure did not deliver both subjects: seen=%v", m.seen)
		}
		if fs := queueFiles(qdir); len(fs) != 0 {
			t.Fatalf("queue should be empty after recovery: %v", fs)
		}
	})
}
