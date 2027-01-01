package service

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

func TestWebhookPlayback(t *testing.T) {
	useTrakt(t) // no account signed in
	tick := withPlaybackClock(t)
	received := make(chan string, 12)
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var e watchedEvent
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-secret" || json.Unmarshal(b, &e) != nil || e.ID == "" || r.Header.Get("Idempotency-Key") != e.ID {
			t.Error("invalid webhook request")
		}
		received <- string(b)
		if attempts.Add(1) == 1 {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "private.mkv")
	pc := newTestPC(t, "Webhook", 1)
	pc.run(func(a *AppAPI) {
		req := mpv.PlayRequest{ServerID: "local", Path: "http://user:pass@localhost/stream?key=private", Title: "private.mkv", DisplayPath: path, UserAgent: "never", Referrer: "never"}
		put := func(m scrape.Meta) {
			if err := a.meta().store.Put("local|"+path, m); err != nil {
				t.Fatal(err)
			}
		}
		put(scrape.Meta{Source: "tmdb", ID: 123, Title: "Example", Kind: "tv", Season: 2, Episode: 3, Year: 2025})
		play := func(pos float64) {
			playSpan(a, tick, req, 100, 0, pos, 1)
			a.endPlayback(req, pos, 100)
			// A snapshot left in the event queue after EOF is not a replay.
			if pos >= 80 {
				a.observePlayback(mpv.LiveSnapshot{Running: true, Playing: true, Path: req.Path, Duration: 100, TimePos: pos}, func() mpv.PlayRequest { return req })
			}
			a.endPlayback(req, 0, 0)
			a.observePlayback(mpv.LiveSnapshot{}, nil)
		}
		play(100) // default off
		s := WebhookSettings{Enabled: true, URL: srv.URL, Sources: []string{"local"}}
		if _, err := a.SaveWebhook(s, "test-secret", false); err != nil {
			t.Fatal(err)
		}
		play(79.99)
		if a.webhook.pending.Load() != 0 || len(received) != 0 {
			t.Fatal("reported without consent or before threshold")
		}
		play(80)
		a.flushPlayback(4 * time.Second)
		if len(received) != 2 {
			t.Fatalf("expected one event and one retry, got %d", len(received))
		}
		b := <-received
		if b != <-received || strings.Contains(b, "private") || strings.Contains(b, "never") || strings.Contains(b, "secret") || strings.Contains(b, "http") {
			t.Fatalf("unexpected payload %s", b)
		}
		var event watchedEvent
		if json.Unmarshal([]byte(b), &event) != nil || event.Event != "playback.watched" || event.Kind != "episode" || event.Title != "Example" || event.Season != 2 || event.Episode != 3 || event.TMDB != 123 || event.Progress != 80 || event.At.IsZero() {
			t.Fatalf("wrong event %s", b)
		}
		play(91)
		a.flushPlayback(2 * time.Second)
		if len(received) != 1 || strings.Contains(<-received, event.ID) {
			t.Fatal("rewatch should get a fresh ID")
		}
		put(scrape.Meta{Source: "tmdb", Kind: "movie", Title: "Excluded", Adult: true})
		play(100)
		a.flushPlayback(2 * time.Second)
		if len(received) != 0 {
			t.Fatal("adult title sent")
		}
	})
}

func TestWebhookIgnoresSeekToEnd(t *testing.T) {
	useTrakt(t)
	tick := withPlaybackClock(t)
	received := make(chan watchedEvent, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e watchedEvent
		if json.NewDecoder(r.Body).Decode(&e) == nil {
			received <- e
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "movie.mkv")
	pc := newTestPC(t, "WatchTime", 1)
	pc.run(func(a *AppAPI) {
		req := mpv.PlayRequest{ServerID: "local", Path: path, Title: "movie.mkv"}
		getReq := func() mpv.PlayRequest { return req }
		if err := a.meta().store.Put("local|"+path, scrape.Meta{Source: "tmdb", ID: 99, Title: "Long Film", Kind: "movie", Year: 2025}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.SaveWebhook(WebhookSettings{Enabled: true, URL: srv.URL, Sources: []string{"local"}}, "", false); err != nil {
			t.Fatal(err)
		}
		finish := func(pos, dur float64) {
			a.endPlayback(req, pos, dur)
			a.endPlayback(req, 0, 0)
			a.observePlayback(mpv.LiveSnapshot{}, nil)
			a.flushPlayback(2 * time.Second)
		}

		// 1) Watch 6s from start, scrub straight to 95%, watch 4s: must NOT fire.
		playSpan(a, tick, req, 2000, 0, 6, 1)
		tick(200 * time.Millisecond)
		a.observePlayback(mpv.LiveSnapshot{Running: true, Playing: true, Path: req.Path, Duration: 2000, TimePos: 1900, Seeking: true}, getReq)
		tick(4 * time.Second)
		a.observePlayback(mpv.LiveSnapshot{Running: true, Playing: true, Path: req.Path, Duration: 2000, TimePos: 1904}, getReq)
		finish(1904, 2000)
		if len(received) != 0 {
			t.Fatalf("scrub to end triggered watched: %d", len(received))
		}

		// 2) Resume at 75% (1500s), immediately scrub to 95%: must NOT fire.
		playSpan(a, tick, req, 2000, 1500, 1502, 1)
		tick(200 * time.Millisecond)
		a.observePlayback(mpv.LiveSnapshot{Running: true, Playing: true, Path: req.Path, Duration: 2000, TimePos: 1900}, getReq)
		finish(1900, 2000)
		if len(received) != 0 {
			t.Fatalf("resumed scrub to end triggered watched: %d", len(received))
		}

		// 3) Resume at 75% (1500s) and genuinely watch to 86% (1720s): MUST fire.
		playSpan(a, tick, req, 2000, 1500, 1720, 1)
		finish(1720, 2000)
		if len(received) != 1 {
			t.Fatalf("resumed continuous playback did not fire: got %d", len(received))
		}
		<-received

		// 4) Watch at 2x speed from 0 to 82.5% on a 200s clip: MUST fire.
		playSpan(a, tick, req, 200, 0, 165, 2.0)
		finish(165, 200)
		if len(received) != 1 {
			t.Fatalf("2x playback did not fire: got %d", len(received))
		}
		<-received
	})
}

func TestWebhookPersistentQueueSurvivesRestart(t *testing.T) {
	useTrakt(t)
	tick := withPlaybackClock(t)
	prevBackoffs := webhookBackoffs
	webhookBackoffs = []time.Duration{50 * time.Millisecond, 10 * time.Minute}
	t.Cleanup(func() { webhookBackoffs = prevBackoffs })

	var online atomic.Bool
	var deliveredIDs []string
	var deliveredAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e watchedEvent
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
			return
		}
		if !online.Load() {
			w.WriteHeader(503)
			return
		}
		deliveredIDs = append(deliveredIDs, e.ID)
		deliveredAuth = append(deliveredAuth, r.Header.Get("Authorization"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "persist.mkv")
	st1 := store.NewManagerAt(dir, dir)
	a1 := &AppAPI{store: st1}
	if err := a1.meta().store.Put("local|"+path, scrape.Meta{Source: "tmdb", ID: 7, Title: "Persist", Kind: "movie", Year: 2026}); err != nil {
		t.Fatal(err)
	}
	if _, err := a1.SaveWebhook(WebhookSettings{Enabled: true, URL: srv.URL, Sources: []string{"local"}}, "restart-secret", false); err != nil {
		t.Fatal(err)
	}
	req := mpv.PlayRequest{ServerID: "local", Path: path, Title: "persist.mkv"}
	playSpan(a1, tick, req, 100, 0, 90, 1)
	a1.endPlayback(req, 90, 100)
	a1.flushPlayback(2 * time.Second)
	a1.cancelWebhookWait() // simulate app exit before endpoint recovers

	qdir := webhookQueueDir(st1.AccountDir())
	es, err := os.ReadDir(qdir)
	if err != nil || len(es) != 1 {
		t.Fatalf("expected 1 persisted queue item, got %v (%v)", len(es), err)
	}
	raw, _ := os.ReadFile(filepath.Join(qdir, es[0].Name()))
	if strings.Contains(string(raw), "restart-secret") {
		t.Fatalf("queue file leaked bearer token: %s", raw)
	}
	var q queuedWebhook
	if err := json.Unmarshal(raw, &q); err != nil || q.Event.ID == "" {
		t.Fatalf("invalid queue file: %v", err)
	}
	// Make the queued item immediately eligible for replay after restart.
	q.NextAttempt = time.Now().Add(-time.Second)
	if err := writeJSONFile(filepath.Join(qdir, es[0].Name()), q); err != nil {
		t.Fatal(err)
	}

	// Simulate fresh process restart after the receiver comes back online.
	online.Store(true)
	st2 := store.NewManagerAt(dir, dir)
	a2 := &AppAPI{store: st2}
	a2.drainWebhook(st2.AccountDir(), false)
	if len(deliveredIDs) != 1 || deliveredIDs[0] != q.Event.ID || deliveredAuth[0] != "Bearer restart-secret" {
		t.Fatalf("replayed delivery mismatch: ids=%v auth=%v want=%s", deliveredIDs, deliveredAuth, q.Event.ID)
	}
	if hasQueuedWebhooks(st2.AccountDir()) {
		t.Fatal("queue file not removed after successful replay")
	}
}

func TestWebhookQueueDropsOnConfigChange(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer srv.Close()

	dir := t.TempDir()
	st := store.NewManagerAt(dir, dir)
	a := &AppAPI{store: st}
	s := WebhookSettings{Enabled: true, URL: srv.URL, Sources: []string{"local"}}
	if _, err := a.SaveWebhook(s, "tok-1", false); err != nil {
		t.Fatal(err)
	}
	cfg := readWebhook(st.AccountDir())
	if err := a.enqueueWebhook(st.AccountDir(), cfg, watchedEvent{Event: "playback.watched", ID: "ev1", At: time.Now(), Kind: "movie", Title: "Old", Progress: 90}); err != nil {
		t.Fatal(err)
	}
	// Changing token must drop queued events created under the previous config.
	if _, err := a.SaveWebhook(s, "tok-2", false); err != nil {
		t.Fatal(err)
	}
	a.flushPlayback(2 * time.Second)
	if calls.Load() != 0 || hasQueuedWebhooks(st.AccountDir()) {
		t.Fatalf("stale event sent or left behind: calls=%d queued=%v", calls.Load(), hasQueuedWebhooks(st.AccountDir()))
	}
}

func TestWebhookSettings(t *testing.T) {
	for _, raw := range []string{"http://example.com", "https://user:pass@example.com", "file:///tmp/a", "https://example.com/a#fragment", "https://:443"} {
		if validWebhookURL(raw) {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{"http://127.0.0.1:9527/webhook", "http://[::1]", "https://example.com/webhook"} {
		if !validWebhookURL(raw) {
			t.Errorf("rejected %s", raw)
		}
	}
	dir := t.TempDir()
	a := &AppAPI{store: store.NewManagerAt(dir, dir)}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var e watchedEvent
		if json.NewDecoder(r.Body).Decode(&e) != nil || e.Event != "webhook.test" {
			t.Error("expected synthetic event")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/target", 307)
		}
	}))
	defer srv.Close()
	s := WebhookSettings{Enabled: true, URL: srv.URL}
	if _, err := a.SaveWebhook(s, "", false); err == nil {
		t.Fatal("missing source")
	}
	s.Sources = []string{"local"}
	if _, err := a.SaveWebhook(s, "test-secret", false); err != nil {
		t.Fatal(err)
	}
	saved := a.WebhookSettings()
	b, _ := json.Marshal(saved)
	if strings.Contains(string(b), "test-secret") || !saved.HasToken {
		t.Fatal("secret handling")
	}
	if err := a.TestWebhook(saved, "", false); err != nil {
		t.Fatal(err)
	}
	s.URL += "/redirect"
	if err := a.TestWebhook(s, "", false); err == nil {
		t.Fatal("replayed token to new URL")
	}
	if err := a.TestWebhook(s, "", true); err == nil || calls.Load() != 2 {
		t.Fatal("followed redirect or retried permanent error")
	}
	if a.WebhookSettings().URL != saved.URL {
		t.Fatal("test changed saved endpoint")
	}
	if got, err := a.SaveWebhook(s, "", true); err != nil || got.HasToken {
		t.Fatal("failed to clear token")
	}
}

func TestWebhookSources(t *testing.T) {
	root := t.TempDir()
	st := store.State{
		Shortcuts: []store.FolderShortcut{{ID: "movies", Path: filepath.Join(root, "movies")}},
		Libraries: []store.LocalLibrary{{ID: "lib-strm", Name: "STRM", Folders: []string{filepath.Join(root, "strm-a"), filepath.Join(root, "strm-b")}}},
		Servers:   []store.MountServer{{ID: "a"}, {ID: "b"}},
	}
	for _, tc := range []struct {
		id, path string
		want     bool
	}{
		{"local", "movies/film.mkv", true}, {"local", "movies-private/film.mkv", false},
		{"local", "movies/../other.mkv", false}, {"local", "other.mkv", false},
		{"local", "strm-a/Dune.strm", true}, {"local", "strm-b/sub/E01.strm", true},
		{"local", "strm-a-other/Dune.strm", false},
		{"a", "movie", true}, {"b", "movie", false},
	} {
		if _, ok := webhookSource([]string{"folder:movies", "library:lib-strm", "server:a"}, st, tc.id, filepath.Join(root, tc.path)); ok != tc.want {
			t.Errorf("wrong scope: %+v", tc)
		}
	}
}

func TestWebhookSwitchAndDisable(t *testing.T) {
	useTrakt(t)
	tick := withPlaybackClock(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(503)
	}))
	defer srv.Close()
	pc := newTestPC(t, "Change", 1)
	pc.run(func(a *AppAPI) {
		s := WebhookSettings{Enabled: true, URL: srv.URL, Sources: []string{"local"}}
		if _, err := a.SaveWebhook(s, "", false); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		play := func(name string, pos float64) mpv.PlayRequest {
			req := mpv.PlayRequest{Path: filepath.Join(root, name), ServerID: "local"}
			if err := a.meta().store.Put("local|"+req.Path, scrape.Meta{Source: "tmdb", Kind: "movie", Title: "Film"}); err != nil {
				t.Fatal(err)
			}
			playSpan(a, tick, req, 100, 0, pos, 1)
			return req
		}
		first := play("a.mkv", 93)
		play("b.mkv", 1)
		a.endPlayback(first, 100, 100)
		soon(t, "first delivery", func() bool { return calls.Load() == 1 })
		s.Enabled = false
		if _, err := a.SaveWebhook(s, "", false); err != nil {
			t.Fatal(err)
		}
		a.observePlayback(mpv.LiveSnapshot{}, nil)
		a.flushPlayback(3 * time.Second)
		if calls.Load() != 1 || a.webhook.pending.Load() != 0 || hasQueuedWebhooks(a.store.AccountDir()) {
			t.Fatal("retried or kept queue after disabling")
		}
	})
}

func TestWebhookEmby(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/Users"):
			io.WriteString(w, `[{"Id":"user1"}]`)
		case strings.HasSuffix(r.URL.Path, "/Users/user1/Items/ep"):
			io.WriteString(w, `{"Type":"Episode","SeriesId":"show1","SeriesName":"Example","IndexNumber":4,"ParentIndexNumber":1,"Name":"Part four","Id":"ep"}`)
		case strings.HasSuffix(r.URL.Path, "/Users/user1/Items/show1"):
			io.WriteString(w, `{"Type":"Series","Id":"show1","ProviderIds":{"Tmdb":"1399"}}`)
		case strings.HasSuffix(r.URL.Path, "/Users/user1/Items/film"):
			io.WriteString(w, `{"Type":"Movie","Name":"Movie","ProductionYear":2025,"Id":"film","ProviderIds":{"Tmdb":"550"}}`)
		case strings.HasSuffix(r.URL.Path, "/Users/user1/Items/film-noid"):
			io.WriteString(w, `{"Type":"Movie","Name":"Indie","ProductionYear":2024,"Id":"film-noid"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	srv := store.MountServer{ID: "emby", Protocol: "Emby", Scheme: "http", Host: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port, Password: "test-only"}
	a := &AppAPI{gateway: &vfs.Gateway{}}
	var ep, film, noID watchedEvent
	if !a.webhookMetadata(&ep, srv, mpv.PlayRequest{ReportItemID: "ep"}, "") || ep.Title != "Example" || ep.Kind != "episode" || ep.Season != 1 || ep.Episode != 4 || ep.TMDB != 1399 {
		t.Fatalf("unexpected episode: %+v", ep)
	}
	if !a.webhookMetadata(&film, srv, mpv.PlayRequest{ReportItemID: "film"}, "") || film.Title != "Movie" || film.Kind != "movie" || film.Year != 2025 || film.TMDB != 550 {
		t.Fatalf("unexpected film: %+v", film)
	}
	if !a.webhookMetadata(&noID, srv, mpv.PlayRequest{ReportItemID: "film-noid"}, "") || noID.Title != "Indie" || noID.Kind != "movie" || noID.Year != 2024 || noID.TMDB != 0 {
		t.Fatalf("unexpected film without tmdb: %+v", noID)
	}
}

func TestWebhookAccountSwitchKeepsQueue(t *testing.T) {
	var online atomic.Bool
	var delivered atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !online.Load() {
			w.WriteHeader(503)
			return
		}
		delivered.Add(1)
	}))
	defer srv.Close()

	pc := newLocalPC(t)
	pc.run(func(a *AppAPI) {
		home := a.store.ActiveAccountID()
		homeDir := a.store.AccountDir()
		s := WebhookSettings{Enabled: true, URL: srv.URL, Sources: []string{"local"}}
		if _, err := a.SaveWebhook(s, "home-token", false); err != nil {
			t.Fatal(err)
		}
		cfg := readWebhook(homeDir)
		if err := a.enqueueWebhook(homeDir, cfg, watchedEvent{Event: "playback.watched", ID: "switch-ev1", At: time.Now(), Kind: "movie", Title: "Home Film", Progress: 95}); err != nil {
			t.Fatal(err)
		}

		// Switching to another account keeps Home's persisted queue without delivering while inactive.
		if _, err := a.AccountCreate(store.LocalProfile{Name: "Guest"}, false); err != nil {
			t.Fatal(err)
		}
		online.Store(true)
		a.drainWebhook(homeDir, false)
		if delivered.Load() != 0 || !hasQueuedWebhooks(homeDir) {
			t.Fatalf("inactive account queue should stay paused: delivered=%d queued=%v", delivered.Load(), hasQueuedWebhooks(homeDir))
		}

		// Switching back wakes and drains Home's persisted queue immediately.
		if _, err := a.AccountSwitch(home); err != nil {
			t.Fatal(err)
		}
		a.flushPlayback(3 * time.Second)
		if delivered.Load() != 1 || hasQueuedWebhooks(homeDir) {
			t.Fatalf("expected queued event delivered after switching back: delivered=%d queued=%v", delivered.Load(), hasQueuedWebhooks(homeDir))
		}
	})
}
