package service

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// This file stays out of exported settings and account sync, like Trakt's token.
type WebhookSettings struct {
	Enabled  bool     `json:"enabled"`
	URL      string   `json:"url"`
	Sources  []string `json:"sources"`
	HasToken bool     `json:"hasToken,omitempty"`
}

type webhookConfig struct {
	WebhookSettings
	Token string `json:"token,omitempty"`
}

// queuedWebhook is persisted under accounts/<id>/webhook/queue/ until delivered
// or expired. It stores only a SHA-256 fingerprint of the destination config
// (never the raw bearer token) so disabling or changing the destination cancels
// stale retries cleanly across restarts.
type queuedWebhook struct {
	Event       watchedEvent `json:"event"`
	Fingerprint string       `json:"fingerprint"`
	Attempts    int          `json:"attempts"`
	NextAttempt time.Time    `json:"nextAttempt"`
}

const (
	webhookKeep        = 7 * 24 * time.Hour
	webhookQueueMax    = 100
	webhookMaxAttempts = 20
)

var webhookBackoffs = []time.Duration{
	time.Second,
	3 * time.Second,
	15 * time.Second,
	time.Minute,
	5 * time.Minute,
	15 * time.Minute,
}

type webhookService struct {
	mu      sync.Mutex
	timer   *time.Timer
	cancel  chan struct{}
	pending atomic.Int32
	round   sync.Mutex // serializes queue file drains
}

func webhookPath(account string) string     { return filepath.Join(account, "webhook", "config.json") }
func webhookQueueDir(account string) string { return filepath.Join(account, "webhook", "queue") }

func webhookBackoff(attempts int) time.Duration {
	if attempts <= 1 {
		return webhookBackoffs[0]
	}
	idx := attempts - 1
	if idx >= len(webhookBackoffs) {
		idx = len(webhookBackoffs) - 1
	}
	return webhookBackoffs[idx]
}

func webhookFingerprint(c webhookConfig) string {
	sources := slices.Clone(c.Sources)
	slices.Sort(sources)
	h := sha256.New()
	h.Write([]byte(c.URL))
	h.Write([]byte{0})
	h.Write([]byte(c.Token))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(sources, ",")))
	return hex.EncodeToString(h.Sum(nil))
}

func readWebhook(account string) webhookConfig {
	var c webhookConfig
	if !readJSONFile(webhookPath(account), &c) {
		return webhookConfig{}
	}
	c.HasToken = c.Token != ""
	return c
}

func (a *AppAPI) WebhookSettings() WebhookSettings {
	return readWebhook(a.store.AccountDir()).WebhookSettings
}

func validWebhookURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (net.ParseIP(u.Hostname()).IsLoopback() || strings.EqualFold(u.Hostname(), "localhost"))
}

// Never replay a stored token to a different destination, including on test.
func (a *AppAPI) webhookConfig(s WebhookSettings, token string, clear bool) (webhookConfig, error) {
	s.URL = strings.TrimSpace(s.URL)
	if (s.Enabled || s.URL != "") && !validWebhookURL(s.URL) {
		return webhookConfig{}, i18n.Error("svc.err.webhookURL")
	}
	token = strings.TrimSpace(token)
	if token == "" && !clear && s.URL != "" {
		old := readWebhook(a.store.AccountDir())
		if old.URL != s.URL && old.Token != "" {
			return webhookConfig{}, i18n.Error("svc.err.webhookToken")
		}
		token = old.Token
	}
	s.HasToken = token != ""
	return webhookConfig{s, token}, nil
}

func (a *AppAPI) SaveWebhook(s WebhookSettings, token string, clear bool) (WebhookSettings, error) {
	acctSwitchMu.Lock()
	account := a.store.AccountDir()
	if s.Enabled && len(s.Sources) == 0 {
		acctSwitchMu.Unlock()
		return WebhookSettings{}, i18n.Error("svc.err.webhookSource")
	}
	c, err := a.webhookConfig(s, token, clear)
	if err != nil {
		acctSwitchMu.Unlock()
		return WebhookSettings{}, err
	}
	if err = writeJSONFile(webhookPath(account), c); err != nil {
		acctSwitchMu.Unlock()
		return WebhookSettings{}, i18n.Error("svc.err.webhookSave")
	}
	acctSwitchMu.Unlock()
	a.cancelWebhookWait()
	if hasQueuedWebhooks(account) {
		a.webhook.pending.Add(1)
		if !c.Enabled {
			go func() {
				defer a.webhook.pending.Add(-1)
				a.clearWebhookQueue(account)
			}()
		} else {
			go func() {
				defer a.webhook.pending.Add(-1)
				a.drainWebhook(account, false)
			}()
		}
	}
	return c.WebhookSettings, nil
}

// No request object, file name, URL, server ID or credential crosses this boundary.
type watchedEvent struct {
	Event    string    `json:"event"`
	ID       string    `json:"event_id"`
	At       time.Time `json:"watched_at"`
	Progress float64   `json:"progress"`
	Kind     string    `json:"kind"`
	Title    string    `json:"title"`
	Year     int       `json:"year,omitempty"`
	TMDB     int       `json:"tmdb_id,omitempty"`
	Season   int       `json:"season,omitempty"`
	Episode  int       `json:"episode,omitempty"`
}

func (a *AppAPI) TestWebhook(s WebhookSettings, token string, clear bool) error {
	s.Enabled = true
	acctSwitchMu.Lock()
	c, err := a.webhookConfig(s, token, clear)
	acctSwitchMu.Unlock()
	if err != nil {
		return err
	}
	event := watchedEvent{Event: "webhook.test", ID: rand.Text(), At: time.Now(), Kind: "movie", Title: "MyPlayerGO", Progress: 100}
	if ok, _ := postWebhook(c, event); !ok {
		return i18n.Error("svc.err.webhookSend")
	}
	return nil
}

func webhookSource(sources []string, st store.State, id, path string) (store.MountServer, bool) {
	if id == "local" || id == "" {
		if !filepath.IsAbs(path) {
			return store.MountServer{}, false
		}
		if slices.Contains(sources, "local") {
			return store.MountServer{}, true
		}
		for _, sc := range st.Shortcuts {
			if slices.Contains(sources, "folder:"+sc.ID) && filepath.IsAbs(sc.Path) && store.Within(path, sc.Path) {
				return store.MountServer{}, true
			}
		}
		for _, lib := range st.Libraries {
			if !slices.Contains(sources, "library:"+lib.ID) {
				continue
			}
			for _, folder := range lib.Folders {
				if filepath.IsAbs(folder) && store.Within(path, folder) {
					return store.MountServer{}, true
				}
			}
		}
	} else if slices.Contains(sources, "server:"+id) {
		for _, srv := range st.Servers {
			if srv.ID == id {
				return srv, true
			}
		}
	}
	return store.MountServer{}, false
}

func (a *AppAPI) webhookMetadata(e *watchedEvent, srv store.MountServer, req mpv.PlayRequest, path string) bool {
	if vfs.IsMediaServer(srv.Protocol) {
		if req.ReportItemID == "" {
			return false
		}
		base := ""
		if a.gateway != nil {
			base = a.gateway.BaseURL
		}
		it, err := vfs.MediaServerItem(srv, base, req.ReportItemID)
		if err != nil || vfs.AdultRating(it.OfficialRating) {
			return false
		}
		switch it.Type {
		case "Movie":
			e.Kind, e.Title, e.Year = "movie", it.Name, it.Year
		case "Episode":
			e.Kind, e.Title, e.Season, e.Episode = "episode", it.SeriesName, it.ParentIndex, it.Index
		default:
			return false
		}
		if out, err := vfs.MediaServerOutside(srv, req.ReportItemID); err == nil {
			raw := out.IDs["tmdb"]
			if e.Kind == "episode" {
				raw = out.Show["tmdb"]
			}
			if id, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && id > 0 {
				e.TMDB = id
			}
		}
	} else {
		id := req.ServerID
		if id == "" {
			id = "local"
		}
		key := id + "|" + path
		ms := a.meta()
		m, ok := ms.store.Get(key)
		if !ok || ms.isAdult(key, m) {
			return false
		}
		e.Title, e.Year = m.Title, m.Year
		switch m.Kind {
		case "movie":
			e.Kind = "movie"
		case "tv":
			e.Kind, e.Season, e.Episode = "episode", m.Season, m.Episode
		default:
			return false
		}
		if (m.Source == "tmdb" || m.Source == "nfo") && m.ID > 0 {
			e.TMDB = m.ID
		}
	}
	e.Title = strings.TrimSpace(e.Title)
	return e.Title != "" && !strings.ContainsAny(e.Title, "/\\\r\n") && (e.Kind != "episode" || e.Episode > 0)
}

func (a *AppAPI) webhookCancelChan() chan struct{} {
	a.webhook.mu.Lock()
	defer a.webhook.mu.Unlock()
	if a.webhook.cancel == nil {
		a.webhook.cancel = make(chan struct{})
	}
	return a.webhook.cancel
}

func (a *AppAPI) cancelWebhookWait() {
	a.webhook.mu.Lock()
	if a.webhook.timer != nil {
		a.webhook.timer.Stop()
		a.webhook.timer = nil
	}
	if a.webhook.cancel != nil {
		close(a.webhook.cancel)
		a.webhook.cancel = nil
	}
	a.webhook.mu.Unlock()
}

// webhookAccountSwitched cancels any pending retry wait for the previous account
// while keeping its persisted queue on disk, and wakes delivery for the newly
// active account if it has queued events.
func (a *AppAPI) webhookAccountSwitched() {
	a.cancelWebhookWait()
	if a.isInstance() || a.store == nil {
		return
	}
	account := a.store.AccountDir()
	if hasQueuedWebhooks(account) {
		a.webhook.pending.Add(1)
		go func() {
			defer a.webhook.pending.Add(-1)
			a.drainWebhook(account, false)
		}()
	}
}

func (a *AppAPI) scheduleWebhookDrain(account string, delay time.Duration) {
	if delay < 100*time.Millisecond {
		delay = 100 * time.Millisecond
	}
	a.webhook.mu.Lock()
	if a.webhook.timer != nil {
		a.webhook.timer.Stop()
	}
	a.webhook.timer = time.AfterFunc(delay, func() {
		a.drainWebhook(account, false)
	})
	a.webhook.mu.Unlock()
}

func hasQueuedWebhooks(account string) bool {
	es, err := os.ReadDir(webhookQueueDir(account))
	if err != nil {
		return false
	}
	for _, e := range es {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".json" {
			return true
		}
	}
	return false
}

func (a *AppAPI) clearWebhookQueue(account string) {
	a.webhook.round.Lock()
	defer a.webhook.round.Unlock()
	_ = os.RemoveAll(webhookQueueDir(account))
}

func (a *AppAPI) enqueueWebhook(account string, c webhookConfig, e watchedEvent) error {
	a.webhook.round.Lock()
	defer a.webhook.round.Unlock()
	dir := webhookQueueDir(account)
	name := fmt.Sprintf("%020d-%s.json", time.Now().UnixNano(), e.ID)
	q := queuedWebhook{
		Event:       e,
		Fingerprint: webhookFingerprint(c),
	}
	if err := writeJSONFile(filepath.Join(dir, name), q); err != nil {
		return err
	}
	// Keep the persisted queue bounded; drop oldest items if over the limit.
	es, _ := os.ReadDir(dir)
	var files []string
	for _, entry := range es {
		if !entry.IsDir() && filepath.Ext(entry.Name()) == ".json" {
			files = append(files, entry.Name())
		}
	}
	for len(files) > webhookQueueMax {
		_ = os.Remove(filepath.Join(dir, files[0]))
		files = files[1:]
	}
	return nil
}

// startWebhook drains persisted events from previous runs on launch and periodically thereafter.
func (a *AppAPI) startWebhook() {
	go func() {
		time.Sleep(5 * time.Second)
		for {
			a.drainWebhook(a.store.AccountDir(), false)
			time.Sleep(5 * time.Minute)
		}
	}()
}

// drainWebhook delivers queued events oldest-first. When allowFastRetry is true
// (right after playback ends), one short transient retry runs in-session while
// keeping the event persisted on disk so an exit never drops it.
func (a *AppAPI) drainWebhook(account string, allowFastRetry bool) {
	a.webhook.round.Lock()
	defer a.webhook.round.Unlock()
	dir := webhookQueueDir(account)
	es, err := os.ReadDir(dir)
	if err != nil || len(es) == 0 {
		return
	}
	if a.store != nil && a.store.AccountDir() != account {
		return
	}
	cfg := readWebhook(account)
	if !cfg.Enabled || !validWebhookURL(cfg.URL) {
		_ = os.RemoveAll(dir)
		return
	}
	fp := webhookFingerprint(cfg)
	var nextWake time.Time

	for _, entry := range es {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		p := filepath.Join(dir, entry.Name())
		var q queuedWebhook
		if !readJSONFile(p, &q) || q.Event.ID == "" {
			_ = os.Remove(p)
			continue
		}
		now := time.Now()
		if now.Sub(q.Event.At) > webhookKeep || q.Attempts >= webhookMaxAttempts || q.Fingerprint != fp {
			_ = os.Remove(p)
			continue
		}
		if q.NextAttempt.After(now) {
			if nextWake.IsZero() || q.NextAttempt.Before(nextWake) {
				nextWake = q.NextAttempt
			}
			continue
		}
		for {
			// Re-verify before every attempt so disabling or switching cancels immediately.
			cur := readWebhook(account)
			if a.store.AccountDir() != account || !cur.Enabled || webhookFingerprint(cur) != fp {
				if a.store.AccountDir() == account && (!cur.Enabled || webhookFingerprint(cur) != fp) {
					_ = os.Remove(p)
				}
				return
			}
			ok, retry := postWebhook(cur, q.Event)
			if ok {
				_ = os.Remove(p)
				break
			}
			if !retry {
				_ = os.Remove(p)
				log.Print("webhook: playback.watched permanent delivery failure, dropped")
				break
			}
			q.Attempts++
			if q.Attempts >= webhookMaxAttempts {
				_ = os.Remove(p)
				log.Print("webhook: playback.watched retry limit reached, dropped")
				break
			}
			wait := webhookBackoff(q.Attempts)
			q.NextAttempt = time.Now().Add(wait)
			_ = writeJSONFile(p, q)
			if allowFastRetry && q.Attempts == 1 && wait <= 2*time.Second {
				ch := a.webhookCancelChan()
				t := time.NewTimer(wait)
				select {
				case <-t.C:
					continue
				case <-ch:
					t.Stop()
					cur = readWebhook(account)
					if a.store.AccountDir() == account && (!cur.Enabled || webhookFingerprint(cur) != fp) {
						_ = os.Remove(p)
					}
					return
				}
			}
			if nextWake.IsZero() || q.NextAttempt.Before(nextWake) {
				nextWake = q.NextAttempt
			}
			log.Printf("webhook: playback.watched deferred (attempt %d, retry in %s)", q.Attempts, wait)
			// Stop draining further items until the endpoint recovers.
			if !nextWake.IsZero() {
				a.scheduleWebhookDrain(account, time.Until(nextWake))
			}
			return
		}
	}
	if !nextWake.IsZero() {
		a.scheduleWebhookDrain(account, time.Until(nextWake))
	}
}

// Called under playback.mu. Persist only eligible disc completions, scoped to
// the account, destination, library and exact membership. A new viewing
// cycle starts after all distinct discs have finished, in any order.
func (a *AppAPI) movieWebhookReady(account string, c webhookConfig, p string, progress float64) bool {
	name := filepath.Base(p)
	if _, _, _, ok := scrape.ParseDiscPart(strings.TrimSuffix(name, filepath.Ext(name))); !ok {
		return true
	}
	lib, ok := a.libraryForLocalPath(p)
	if !ok {
		return true
	}
	currentID, ids := a.libraries().GetIndex(lib.ID).MovieDiscIDs(p)
	if len(ids) < 2 {
		return true
	}
	if progress < 100*store.WatchedShare || a.store.AccountDir() != account {
		return false
	}
	hash := sha256.Sum256([]byte(webhookFingerprint(c) + "\x00" + lib.ID + "\x00" + strings.Join(ids, ",")))
	file := filepath.Join(account, "webhook", "discs", hex.EncodeToString(hash[:])+".json")
	var done map[string]bool
	if !readJSONFile(file, &done) || done == nil {
		done = map[string]bool{}
	}
	done[currentID] = true
	for _, id := range ids {
		if !done[id] {
			if err := writeJSONFile(file, done); err != nil {
				log.Print("webhook: cannot save disc progress")
			}
			return false
		}
	}
	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		log.Print("webhook: cannot reset disc progress")
		return false
	}
	return true
}

func (a *AppAPI) webhookWatched(account string, req mpv.PlayRequest, progress float64) {
	c := readWebhook(account)
	if !c.Enabled || !validWebhookURL(c.URL) {
		return
	}
	path := req.DisplayPath
	if path == "" {
		path = req.Path
	}
	srv, ok := webhookSource(c.Sources, a.store.Snapshot(), req.ServerID, path)
	if !ok {
		return
	}
	if (req.ServerID == "" || req.ServerID == "local") && !a.movieWebhookReady(account, c, path, progress) {
		return
	}
	e := watchedEvent{Event: "playback.watched", ID: rand.Text(), At: time.Now(), Progress: progress}
	// Bound concurrent metadata lookups if a media server stops responding.
	if a.webhook.pending.Add(1) > 8 {
		a.webhook.pending.Add(-1)
		log.Print("webhook: delivery limit reached")
		return
	}
	go func() {
		defer a.webhook.pending.Add(-1)
		if !a.webhookMetadata(&e, srv, req, path) {
			return
		}
		now := readWebhook(account)
		if a.store.AccountDir() != account || !now.Enabled || webhookFingerprint(now) != webhookFingerprint(c) {
			return
		}
		if err := a.enqueueWebhook(account, c, e); err != nil {
			log.Printf("webhook: queue write failed: %v", err)
			return
		}
		a.drainWebhook(account, true)
	}()
}

var webhookClient = &http.Client{
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Delivery is at-least-once with persistent retry. Retries reuse the exact event, including its ID.
func postWebhook(c webhookConfig, e watchedEvent) (ok, retry bool) {
	body, err := json.Marshal(e)
	if err != nil {
		return false, false
	}
	req, err := http.NewRequest(http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return false, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", e.ID)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	res, err := webhookClient.Do(req)
	if err != nil {
		return false, true
	}
	res.Body.Close()
	code := res.StatusCode
	return code >= 200 && code < 300, code == 408 || code == 429 || code >= 500
}
