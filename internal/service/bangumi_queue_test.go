package service

import (
	"errors"
	"fmt"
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
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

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
		finishTestPlayback(t, a, mpv.PlayRequest{ServerID: srv.ID, Path: "stream://slow", ReportItemID: "ep-slow"})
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
