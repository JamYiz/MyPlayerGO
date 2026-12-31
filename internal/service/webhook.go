package service

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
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

type webhookService struct {
	pending atomic.Int32
}

func webhookPath(account string) string { return filepath.Join(account, "webhook", "config.json") }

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
	defer acctSwitchMu.Unlock()
	if s.Enabled && len(s.Sources) == 0 {
		return WebhookSettings{}, i18n.Error("svc.err.webhookSource")
	}
	c, err := a.webhookConfig(s, token, clear)
	if err != nil {
		return WebhookSettings{}, err
	}
	if err = writeJSONFile(webhookPath(a.store.AccountDir()), c); err != nil {
		return WebhookSettings{}, i18n.Error("svc.err.webhookSave")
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
		it, err := vfs.MediaServerItem(srv, a.gateway.BaseURL, req.ReportItemID)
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
	e := watchedEvent{Event: "playback.watched", ID: rand.Text(), At: time.Now(), Progress: progress}
	// Bound work if a receiver or media server stops responding.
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
		for _, wait := range []time.Duration{0, time.Second, 3 * time.Second} {
			time.Sleep(wait)
			// Disable, account switch and changes of recipient cancel pending retries.
			now := readWebhook(account)
			if a.store.AccountDir() != account || !now.Enabled || now.URL != c.URL || now.Token != c.Token || !slices.Equal(now.Sources, c.Sources) {
				return
			}
			ok, retry := postWebhook(c, e)
			if ok {
				return
			}
			if !retry {
				break
			}
		}
		log.Print("webhook: playback.watched delivery failed")
	}()
}

var webhookClient = &http.Client{
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Delivery is best effort. Retries reuse the exact event, including its ID.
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
