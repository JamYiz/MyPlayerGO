package service

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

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

func finishTestPlayback(t *testing.T, a *AppAPI, req mpv.PlayRequest) {
	t.Helper()
	playSpan(a, withPlaybackClock(t), req, 1000, 0, 950, 1)
	a.observePlayback(mpv.LiveSnapshot{}, nil)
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
