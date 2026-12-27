// Package trakt talks to Trakt (trakt.tv), where people keep what they
// watched: signing in with a code, telling it what plays, and reading and
// changing the history. Only films and episodes with an ID of TMDB, IMDb or
// TheTVDB are ever named to it, never a file's name.
package trakt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/buildinfo"
)

// ClientID is MyPlayerGO's at Trakt. It isn't a secret: signing in with a
// code needs no client secret, and a program that people install must not
// hold one.
const ClientID = "AkjK31nTufBE2DzMuLV9Qqgg4aOiREofFo51z5J5j7I"

const (
	apiBase  = "https://api.trakt.tv"
	authBase = "https://auth.trakt.tv"
	pageSize = 250
	maxPages = 400
)

// Client is Trakt for one user (Token "" while nobody is signed in).
type Client struct {
	HTTP      *http.Client
	API, Auth string // addresses; "" are Trakt's

	mu    sync.Mutex
	shows map[string]int // a show's outside ID → Trakt's
}

var defaultHTTP = &http.Client{Timeout: 25 * time.Second}

// StatusError is an answer other than a success.
type StatusError struct {
	Code  int
	Retry time.Duration // Retry-After
	Kind  string        // an OAuth error's name
}

func (e *StatusError) Error() string {
	if e.Kind != "" {
		return fmt.Sprintf("trakt: HTTP %d (%s)", e.Code, e.Kind)
	}
	return fmt.Sprintf("trakt: HTTP %d", e.Code)
}

// Status is err's HTTP status, 0 if there was no answer.
func Status(err error) int {
	var s *StatusError
	if errors.As(err, &s) {
		return s.Code
	}
	return 0
}

// Again reports whether the same request may succeed later: no answer, too
// many requests, or trouble at Trakt.
func Again(err error) bool {
	c := Status(err)
	return err != nil && (c == 0 || c == http.StatusTooManyRequests || c >= 500)
}

func (c *Client) do(ctx context.Context, method, base, path, token string, body, out any) (http.Header, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "MyPlayerGO/"+buildinfo.Version)
	req.Header.Set("trakt-api-version", "2")
	req.Header.Set("trakt-api-key", ClientID)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := &StatusError{Code: resp.StatusCode}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			e.Retry = time.Duration(s) * time.Second
		}
		var o struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &o) == nil {
			e.Kind = o.Error
		}
		return resp.Header, e
	}
	if err != nil {
		return resp.Header, err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.Header, fmt.Errorf("trakt: %w", err)
		}
	}
	return resp.Header, nil
}

func (c *Client) api(ctx context.Context, method, path, token string, body, out any) (http.Header, error) {
	base := c.API
	if base == "" {
		base = apiBase
	}
	return c.do(ctx, method, base, path, token, body, out)
}

func (c *Client) auth(ctx context.Context, path string, body, out any) error {
	base := c.Auth
	if base == "" {
		base = authBase
	}
	_, err := c.do(ctx, http.MethodPost, base, path, "", body, out)
	return err
}

/* ---------- Signing in ---------- */

// Code is a sign-in begun: the user enters UserCode at URL.
type Code struct {
	Device   string `json:"device_code"`
	UserCode string `json:"user_code"`
	URL      string `json:"verification_url"`
	Expires  int    `json:"expires_in"`
	Interval int    `json:"interval"`
}

// Token is a sign-in. Refresh works once: each renewal brings another.
type Token struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	Expires time.Time `json:"expires"`
}

type tokenAnswer struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	In      int64  `json:"expires_in"`
}

func (t tokenAnswer) token() (Token, error) {
	if t.Access == "" {
		return Token{}, errors.New("trakt: no token in the answer")
	}
	if t.In <= 0 {
		t.In = 24 * 3600
	}
	return Token{Access: t.Access, Refresh: t.Refresh, Expires: time.Now().Add(time.Duration(t.In) * time.Second)}, nil
}

func (c *Client) NewCode(ctx context.Context) (Code, error) {
	var out Code
	err := c.auth(ctx, "/oauth/device/code", map[string]string{"client_id": ClientID}, &out)
	if err == nil && (out.Device == "" || out.UserCode == "") {
		err = errors.New("trakt: no code in the answer")
	}
	return out, err
}

// What became of a code.
var (
	ErrWaiting = errors.New("trakt: not confirmed yet")
	ErrDenied  = errors.New("trakt: denied")
	ErrExpired = errors.New("trakt: the code expired")
)

// Redeem asks for the sign-in of a code: ErrWaiting until it is confirmed.
func (c *Client) Redeem(ctx context.Context, device string) (Token, error) {
	var out tokenAnswer
	err := c.auth(ctx, "/oauth/device/token", map[string]string{"code": device, "client_id": ClientID}, &out)
	switch Status(err) {
	case http.StatusBadRequest, http.StatusTooManyRequests:
		return Token{}, ErrWaiting
	case http.StatusTeapot:
		return Token{}, ErrDenied
	case http.StatusNotFound, http.StatusConflict, http.StatusGone:
		return Token{}, ErrExpired
	}
	if err != nil {
		return Token{}, err
	}
	return out.token()
}

func (c *Client) Renew(ctx context.Context, refresh string) (Token, error) {
	var out tokenAnswer
	err := c.auth(ctx, "/oauth/token", map[string]string{
		"grant_type": "refresh_token", "refresh_token": refresh, "client_id": ClientID, "redirect_uri": "urn:ietf:wg:oauth:2.0:oob",
	}, &out)
	if err != nil {
		return Token{}, err
	}
	return out.token()
}

func (c *Client) Revoke(ctx context.Context, access string) error {
	return c.auth(ctx, "/oauth/revoke", map[string]string{"token": access, "client_id": ClientID}, nil)
}

// User is the name of who is signed in.
func (c *Client) User(ctx context.Context, token string) (string, error) {
	var out struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
	}
	_, err := c.api(ctx, http.MethodGet, "/users/settings", token, nil, &out)
	return out.User.Username, err
}

/* ---------- Films and episodes ---------- */

// IDs name something elsewhere.
type IDs struct {
	Trakt int    `json:"trakt,omitempty"`
	TMDB  int    `json:"tmdb,omitempty"`
	IMDB  string `json:"imdb,omitempty"`
	TVDB  int    `json:"tvdb,omitempty"`
}

func (i IDs) None() bool { return i == IDs{} }

// Item is a film (IDs) or an episode: by its own IDs, or its show's with the
// season and the number.
type Item struct {
	Movie   bool `json:"movie,omitempty"`
	IDs     IDs  `json:"ids"`
	Show    IDs  `json:"show"`
	Season  int  `json:"season,omitempty"`
	Episode int  `json:"episode,omitempty"`
}

// Known reports whether Trakt can be told which film or episode it is.
func (i Item) Known() bool {
	return !i.IDs.None() || !i.Movie && !i.Show.None() && i.Episode > 0
}

// Key is the same for the same film or episode, "" without a TMDB ID.
func (i Item) Key() string {
	switch {
	case i.Movie && i.IDs.TMDB > 0:
		return "m" + strconv.Itoa(i.IDs.TMDB)
	case !i.Movie && i.Show.TMDB > 0 && i.Episode > 0:
		return fmt.Sprintf("e%d/%d/%d", i.Show.TMDB, i.Season, i.Episode)
	}
	return ""
}

// ErrUnknown: Trakt doesn't have the film or episode.
var ErrUnknown = errors.New("trakt: not found there")

// episodeIDs are an episode's own, asked by its show and number.
func (c *Client) episodeIDs(ctx context.Context, i Item) (IDs, error) {
	if !i.IDs.None() {
		return i.IDs, nil
	}
	kind, id := "tmdb", strconv.Itoa(i.Show.TMDB)
	switch {
	case i.Show.TMDB > 0:
	case i.Show.TVDB > 0:
		kind, id = "tvdb", strconv.Itoa(i.Show.TVDB)
	case i.Show.IMDB != "":
		kind, id = "imdb", i.Show.IMDB
	default:
		return IDs{}, ErrUnknown
	}
	c.mu.Lock()
	show := c.shows[kind+id]
	c.mu.Unlock()
	if show == 0 {
		var found []struct {
			Show struct {
				IDs IDs `json:"ids"`
			} `json:"show"`
		}
		if _, err := c.api(ctx, http.MethodGet, "/search/"+kind+"/"+url.PathEscape(id)+"?type=show", "", nil, &found); err != nil {
			return IDs{}, err
		}
		if len(found) == 0 || found[0].Show.IDs.Trakt == 0 {
			return IDs{}, ErrUnknown
		}
		show = found[0].Show.IDs.Trakt
		c.mu.Lock()
		if c.shows == nil {
			c.shows = map[string]int{}
		}
		c.shows[kind+id] = show
		c.mu.Unlock()
	}
	var ep struct {
		IDs IDs `json:"ids"`
	}
	_, err := c.api(ctx, http.MethodGet, fmt.Sprintf("/shows/%d/seasons/%d/episodes/%d", show, i.Season, i.Episode), "", nil, &ep)
	if Status(err) == http.StatusNotFound || err == nil && ep.IDs.Trakt == 0 {
		return IDs{}, ErrUnknown
	}
	return IDs{Trakt: ep.IDs.Trakt}, err
}

/* ---------- What plays ---------- */

// What is told of a film playing. Stopped at 80 % or more, it counts as
// watched at Trakt; before, its position is kept.
const (
	Start = "start"
	Pause = "pause"
	Stop  = "stop"
)

// WatchedFrom is the share of a film (in percent) from which Stop counts.
const WatchedFrom = 80.0

// Scrobble tells that i plays, pauses or ended, at progress percent.
func (c *Client) Scrobble(ctx context.Context, token, what string, i Item, progress float64) error {
	type ref struct {
		IDs IDs `json:"ids"`
	}
	body := struct {
		Movie    *ref    `json:"movie,omitempty"`
		Episode  *ref    `json:"episode,omitempty"`
		Progress float64 `json:"progress"`
	}{Progress: float64(int(min(max(progress, 0), 100)*100)) / 100}
	if i.Movie {
		body.Movie = &ref{i.IDs}
	} else {
		ids, err := c.episodeIDs(ctx, i)
		if err != nil {
			return err
		}
		body.Episode = &ref{ids}
	}
	_, err := c.api(ctx, http.MethodPost, "/scrobble/"+what, token, body, nil)
	if Status(err) == http.StatusConflict {
		return nil // it was told this just now
	}
	return err
}

/* ---------- The history ---------- */

// Watch is a film or episode watched at a time.
type Watch struct {
	Item Item      `json:"item"`
	At   time.Time `json:"at"`
}

type refAt struct {
	IDs IDs    `json:"ids"`
	At  string `json:"watched_at,omitempty"`
}

type episodeAt struct {
	Number int    `json:"number"`
	At     string `json:"watched_at,omitempty"`
}

type seasonAt struct {
	Number   int         `json:"number"`
	Episodes []episodeAt `json:"episodes"`
}

type showAt struct {
	IDs     IDs        `json:"ids"`
	Seasons []seasonAt `json:"seasons"`
}

type historyBody struct {
	Movies   []refAt   `json:"movies,omitempty"`
	Episodes []refAt   `json:"episodes,omitempty"`
	Shows    []*showAt `json:"shows,omitempty"`
}

func historyOf(list []Watch) historyBody {
	var b historyBody
	for _, w := range list {
		at := ""
		if !w.At.IsZero() {
			at = w.At.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		switch {
		case !w.Item.Known():
		case w.Item.Movie:
			b.Movies = append(b.Movies, refAt{w.Item.IDs, at})
		case !w.Item.IDs.None():
			b.Episodes = append(b.Episodes, refAt{w.Item.IDs, at})
		default:
			b.add(w.Item, at)
		}
	}
	return b
}

func (b *historyBody) add(i Item, at string) {
	var s *showAt
	for _, x := range b.Shows {
		if x.IDs == i.Show {
			s = x
		}
	}
	if s == nil {
		s = &showAt{IDs: i.Show}
		b.Shows = append(b.Shows, s)
	}
	for n := range s.Seasons {
		if s.Seasons[n].Number == i.Season {
			s.Seasons[n].Episodes = append(s.Seasons[n].Episodes, episodeAt{i.Episode, at})
			return
		}
	}
	s.Seasons = append(s.Seasons, seasonAt{Number: i.Season, Episodes: []episodeAt{{i.Episode, at}}})
}

// Add puts films and episodes into the history. The same twice are two
// plays there.
func (c *Client) Add(ctx context.Context, token string, list []Watch) error {
	b := historyOf(list)
	if len(b.Movies)+len(b.Episodes)+len(b.Shows) == 0 {
		return nil
	}
	_, err := c.api(ctx, http.MethodPost, "/sync/history", token, b, nil)
	return err
}

// Remove takes all plays of the films and episodes out of the history.
func (c *Client) Remove(ctx context.Context, token string, list []Item) error {
	ws := make([]Watch, len(list))
	for n, i := range list {
		ws[n].Item = i
	}
	b := historyOf(ws)
	if len(b.Movies)+len(b.Episodes)+len(b.Shows) == 0 {
		return nil // an empty body must never be sent
	}
	_, err := c.api(ctx, http.MethodPost, "/sync/history/remove", token, b, nil)
	return err
}

// Activity is when the history last changed: the same twice means that
// there is nothing new.
func (c *Client) Activity(ctx context.Context, token string) (string, error) {
	var out struct {
		Movies, Episodes struct {
			At string `json:"watched_at"`
		}
	}
	_, err := c.api(ctx, http.MethodGet, "/sync/last_activities", token, nil, &out)
	return out.Movies.At + "|" + out.Episodes.At, err
}

// History lists what was watched since a time (all of it for the zero one).
func (c *Client) History(ctx context.Context, token string, since time.Time) ([]Watch, error) {
	var all []Watch
	for _, kind := range []string{"movies", "episodes"} {
		for page := 1; page <= maxPages; page++ {
			q := url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(pageSize)}}
			if !since.IsZero() {
				q.Set("start_at", since.UTC().Format("2006-01-02T15:04:05.000Z"))
			}
			var got []struct {
				At    time.Time `json:"watched_at"`
				Movie struct {
					IDs IDs `json:"ids"`
				} `json:"movie"`
				Show struct {
					IDs IDs `json:"ids"`
				} `json:"show"`
				Episode struct {
					IDs    IDs `json:"ids"`
					Season int `json:"season"`
					Number int `json:"number"`
				} `json:"episode"`
			}
			h, err := c.api(ctx, http.MethodGet, "/sync/history/"+kind+"?"+q.Encode(), token, nil, &got)
			if err != nil {
				return nil, err
			}
			for _, g := range got {
				i := Item{Movie: kind == "movies", IDs: g.Movie.IDs}
				if !i.Movie {
					i = Item{IDs: g.Episode.IDs, Show: g.Show.IDs, Season: g.Episode.Season, Episode: g.Episode.Number}
				}
				all = append(all, Watch{Item: i, At: g.At})
			}
			pages, err := strconv.Atoi(h.Get("X-Pagination-Page-Count"))
			if len(got) == 0 || err == nil && page >= pages {
				break
			}
		}
	}
	return all, nil
}
