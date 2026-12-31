package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/buildinfo"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// Bangumi: episodes watched here are marked in the user's collection, and
// what they have watched there is marked as watched on files here.
//
//	accounts/<id>/bangumi/account.json  the access token; never synced or exported
//	accounts/<id>/bangumi/seen.json     what Bangumi has as watched
//	accounts/<id>/bangumi/collection.json  how far they are with each subject, for 日历
//	accounts/<id>/bangumi/queue/        changes Bangumi hasn't taken yet
//
// Which subject a file is comes from its match with Bangumi, or from its
// TMDB ID through the table of package bangumi. What isn't certain is left
// out. Playback sessions are shared (playback.go).

const bgmEvery = 6 * time.Hour

// BangumiState is what the settings page shows.
type BangumiState struct {
	User    string `json:"user"` // "" while nobody is signed in
	Lost    bool   `json:"lost,omitempty"`
	Syncing bool   `json:"syncing,omitempty"`
	Synced  int64  `json:"synced,omitempty"` // unix ms
	Error   string `json:"error,omitempty"`
	Servers bool   `json:"servers"` // media servers' episodes are marked too
}

// BangumiEvent tells the pages the state.
var BangumiEvent = mygo.NewEvent[BangumiState]("myplayergo:bangumi")

type bgmAccount struct {
	Token     string `json:"token"`
	User      string `json:"user"` // in addresses
	Name      string `json:"name"`
	Lost      bool   `json:"lost,omitempty"`
	NoServers bool   `json:"noServers,omitempty"`
	Synced    int64  `json:"synced,omitempty"`
}

// bgmRef is an episode of a subject, or a film (Ep 0, EpisodeID 0, !Loose).
// Loose: the number may be one counted on from the seasons before.
// EpisodeID: when set, find must match by exact episode ID and never fall back
// to another episode sharing the same number.
type bgmRef struct {
	Subject   int  `json:"subject"`
	Ep        int  `json:"ep,omitempty"`
	EpisodeID int  `json:"episodeId,omitempty"`
	Loose     bool `json:"loose,omitempty"`
}

func (r bgmRef) isFilm() bool {
	return r.Subject > 0 && r.Ep == 0 && r.EpisodeID == 0 && !r.Loose
}

func (r bgmRef) valid() bool {
	if r.Subject <= 0 {
		return false
	}
	if r.isFilm() {
		return true
	}
	return r.Ep > 0 || r.EpisodeID > 0
}

func (r bgmRef) key() string {
	if r.EpisodeID > 0 && r.Ep == 0 {
		return fmt.Sprintf("%d/id:%d", r.Subject, r.EpisodeID)
	}
	return fmt.Sprintf("%d/%d", r.Subject, r.Ep)
}

func (r bgmRef) idKey() string {
	if r.EpisodeID <= 0 {
		return ""
	}
	return fmt.Sprintf("%d/id:%d", r.Subject, r.EpisodeID)
}

func epNumberMatches(ep, sort float64, want int) bool {
	if want <= 0 {
		return false
	}
	return ep == float64(want) || sort == float64(want)
}

func (r bgmRef) findEpisode(eps []bangumi.Episode) (idx int, conflict bool) {
	if !r.valid() || r.isFilm() {
		return -1, false
	}
	if r.EpisodeID > 0 {
		idx = -1
		for i, e := range eps {
			if e.ID != r.EpisodeID {
				continue
			}
			if e.Type != 0 {
				return -1, true
			}
			if idx >= 0 {
				return -1, true
			}
			idx = i
		}
		if idx < 0 {
			return -1, true
		}
		if r.Ep > 0 && !epNumberMatches(eps[idx].Ep, eps[idx].Sort, r.Ep) {
			return -1, true
		}
		return idx, false
	}
	if r.Loose {
		return bangumi.Find(eps, r.Ep), false
	}
	return bangumi.Nth(eps, r.Ep), false
}

func (r bgmRef) find(eps []bangumi.Episode) int {
	idx, _ := r.findEpisode(eps)
	return idx
}

// bgmSeen is what the user has watched of the subjects that files here are of.
type bgmSeen struct {
	Subjects map[int]bgmSubject `json:"subjects"`
	// Not are marked as unwatched here though Bangumi has them as watched.
	Not map[string]bool `json:"not,omitempty"`
}

type bgmSubject struct {
	All   bool              `json:"all,omitempty"` // 看过
	Count int               `json:"count,omitempty"`
	Seen  []bangumi.Episode `json:"seen,omitempty"`
}

// bgmCollected is what the user made of a subject.
type bgmCollected struct {
	Kind int `json:"k"`
	Seen int `json:"s,omitempty"` // episodes
	Eps  int `json:"e,omitempty"` // that it has
}

// bgmPending stores only public identifiers required to resolve an episode
// online via Bangumi's public API so transient failures do not drop events.
type bgmPending struct {
	Season      int `json:"season"`
	Episode     int `json:"ep"`
	EpisodeID   int `json:"episodeId"`
	SeasonBgmID int `json:"seasonSubject,omitempty"`
	ShowBgmID   int `json:"showSubject,omitempty"`
	TMDBSubject int `json:"tmdbSubject,omitempty"`
	TMDBEp      int `json:"tmdbEp,omitempty"`
}

type bgmChange struct {
	Refs       []bgmRef     `json:"refs,omitempty"` // of one subject
	Pending    []bgmPending `json:"pending,omitempty"`
	NextSeq    int          `json:"nextSeq,omitempty"`
	On         bool         `json:"on"`
	FromServer bool         `json:"fromServer,omitempty"`
	Source     string       `json:"source,omitempty"`
}

type bgmService struct {
	cl     *bangumi.Client
	tables *bangumi.Tables

	mu      sync.Mutex
	busy    int
	sending int // changes on their way
	fail    string

	files sync.Mutex
	round sync.Mutex // one row of requests at a time
}

var (
	bgmOnce             sync.Once
	bgmSvc              *bgmService
	bgmQueueSeq         atomic.Uint64
	bgmPendingChunkSize = 25
	bgmResolveBudget    = 90 * time.Second
	bgmQueueWriteHook   func(path string) error
)

func bgmQueueFile(dir string) string {
	return filepath.Join(dir, "queue", fmt.Sprintf("%019d-%06d.json", time.Now().UnixNano(), bgmQueueSeq.Add(1)))
}

func writeQueueFile(p string, v any) error {
	if bgmQueueWriteHook != nil {
		if err := bgmQueueWriteHook(p); err != nil {
			return err
		}
	}
	return writeJSONFile(p, v)
}

func removeQueueFile(p string) error {
	err := os.Remove(p)
	for i := 0; err != nil && !os.IsNotExist(err) && i < 20; i++ {
		time.Sleep(10 * time.Millisecond)
		err = os.Remove(p)
	}
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

var (
	errBgmLost    = errors.New("bangumi: the token no longer holds")
	errBgmAborted = errors.New("bangumi: sync aborted by account or setting change")
)

func (a *AppAPI) bgm() *bgmService {
	bgmOnce.Do(func() {
		bgmSvc = &bgmService{
			cl:     &bangumi.Client{HTTP: onlineClient(25 * time.Second)},
			tables: &bangumi.Tables{Dir: filepath.Join(a.store.DataDir, "bangumi"), HTTP: onlineClient(2 * time.Minute)},
		}
		if b := os.Getenv("MPG_BANGUMI"); b != "" && !buildinfo.IsRelease() {
			bgmSvc.cl.API = b // a stand-in, for tests
		}
	})
	return bgmSvc
}

func (a *AppAPI) bgmDir() string { return filepath.Join(a.store.AccountDir(), "bangumi") }

func readBgm(dir string) (acc bgmAccount, ok bool) {
	ok = readJSONFile(filepath.Join(dir, "account.json"), &acc) && acc.Token != ""
	return acc, ok && !acc.Lost
}

// change rewrites the account's file, if somebody is signed in.
func (b *bgmService) change(dir string, f func(acc *bgmAccount)) {
	b.files.Lock()
	defer b.files.Unlock()
	var acc bgmAccount
	if readJSONFile(filepath.Join(dir, "account.json"), &acc) && acc.Token != "" {
		f(&acc)
		_ = writeJSONFile(filepath.Join(dir, "account.json"), acc)
	}
}

func (b *bgmService) seen(dir string) bgmSeen {
	b.files.Lock()
	defer b.files.Unlock()
	var s bgmSeen
	readJSONFile(filepath.Join(dir, "seen.json"), &s)
	return s
}

func (b *bgmService) note(dir string, f func(s *bgmSeen)) {
	b.files.Lock()
	defer b.files.Unlock()
	var s bgmSeen
	readJSONFile(filepath.Join(dir, "seen.json"), &s)
	if s.Subjects == nil {
		s.Subjects = map[int]bgmSubject{}
	}
	if s.Not == nil {
		s.Not = map[string]bool{}
	}
	f(&s)
	if _, err := os.Stat(dir); err != nil {
		return // signed out meanwhile
	}
	if err := writeJSONFile(filepath.Join(dir, "seen.json"), s); err != nil {
		log.Printf("bangumi: %v", err)
	}
}

func (b *bgmService) collection(dir string) map[int]bgmCollected {
	b.files.Lock()
	defer b.files.Unlock()
	var m map[int]bgmCollected
	readJSONFile(filepath.Join(dir, "collection.json"), &m)
	return m
}

func (b *bgmService) setCollection(dir string, f func(m map[int]bgmCollected) map[int]bgmCollected) {
	b.files.Lock()
	defer b.files.Unlock()
	m := map[int]bgmCollected{}
	readJSONFile(filepath.Join(dir, "collection.json"), &m)
	if _, err := os.Stat(dir); err != nil {
		return // signed out meanwhile
	}
	if err := writeJSONFile(filepath.Join(dir, "collection.json"), f(m)); err != nil {
		log.Printf("bangumi: %v", err)
	}
}

// has reports whether r is watched there.
func (s bgmSeen) has(r bgmRef) bool {
	if !r.valid() {
		return false
	}
	x, ok := s.Subjects[r.Subject]
	if !ok || s.Not[r.key()] {
		return false
	}
	if k := r.idKey(); k != "" && s.Not[k] {
		return false
	}
	if x.All {
		return true
	}
	if r.isFilm() {
		return false
	}
	return r.find(x.Seen) >= 0
}

/* ---------- Signing in ---------- */

// BangumiState is the state for the settings page.
func (a *AppAPI) BangumiState() BangumiState {
	b := a.bgm()
	var acc bgmAccount
	readJSONFile(filepath.Join(a.bgmDir(), "account.json"), &acc)
	b.mu.Lock()
	defer b.mu.Unlock()
	return BangumiState{User: acc.Name, Lost: acc.Lost, Synced: acc.Synced, Servers: !acc.NoServers, Syncing: b.busy > 0, Error: b.fail}
}

func (a *AppAPI) bgmTell() {
	BangumiEvent.Broadcast(a.BangumiState())
	a.calendarChanged()
}

// BangumiSignIn signs in with an access token the user made.
func (a *AppAPI) BangumiSignIn(token string) (BangumiState, error) {
	b := a.bgm()
	dir := a.bgmDir()
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return a.BangumiState(), i18n.Error("svc.err.bangumiToken")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	u, err := b.cl.Me(ctx, token)
	switch c := bangumi.Status(err); {
	case c == http.StatusUnauthorized || c == http.StatusForbidden:
		return a.BangumiState(), i18n.Error("svc.err.bangumiToken")
	case err != nil:
		log.Printf("bangumi: sign-in: %v", err)
		return a.BangumiState(), i18n.Error("svc.err.bangumiReach")
	}
	name := u.Nickname
	if name == "" {
		name = u.Username
	}
	b.files.Lock()
	var old bgmAccount
	readJSONFile(filepath.Join(dir, "account.json"), &old)
	if old.User != u.Username {
		_ = os.RemoveAll(filepath.Join(dir, "queue"))
		_ = os.Remove(filepath.Join(dir, "seen.json"))
		_ = os.Remove(filepath.Join(dir, "collection.json"))
	}
	err = writeJSONFile(filepath.Join(dir, "account.json"), bgmAccount{Token: token, User: u.Username, Name: name, NoServers: old.NoServers})
	b.files.Unlock()
	if err != nil {
		return a.BangumiState(), err
	}
	go a.bgmSync(true)
	return a.BangumiState(), nil
}

// BangumiSignOut forgets the token. What is marked as watched stays.
func (a *AppAPI) BangumiSignOut() error {
	b := a.bgm()
	b.files.Lock()
	err := os.RemoveAll(a.bgmDir())
	b.files.Unlock()
	b.mu.Lock()
	b.fail = ""
	b.mu.Unlock()
	a.bgmTell()
	return err
}

// BangumiServers sets whether media servers' episodes are marked too.
func (a *AppAPI) BangumiServers(on bool) {
	a.bgm().change(a.bgmDir(), func(acc *bgmAccount) { acc.NoServers = !on })
	a.bgmTell()
}

/* ---------- Which episode it is ---------- */

type bgmIDState int

const (
	bgmIDAbsent bgmIDState = iota
	bgmIDValid
	bgmIDInvalid
)

func parsePositiveIntStrict(s string) (int, bgmIDState) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, bgmIDAbsent
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, bgmIDInvalid
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, bgmIDInvalid
	}
	return n, bgmIDValid
}

func parseOutsideID(m map[string]string, key string) (int, bgmIDState) {
	if len(m) == 0 {
		return 0, bgmIDAbsent
	}
	var found int
	state := bgmIDAbsent
	for k, v := range m {
		if !strings.EqualFold(k, key) {
			continue
		}
		n, st := parsePositiveIntStrict(v)
		switch st {
		case bgmIDAbsent:
			continue
		case bgmIDInvalid:
			return 0, bgmIDInvalid
		case bgmIDValid:
			if state == bgmIDValid && found != n {
				return 0, bgmIDInvalid
			}
			found, state = n, bgmIDValid
		}
	}
	return found, state
}

func outsideID(m map[string]string, key string) int {
	n, st := parseOutsideID(m, key)
	if st != bgmIDValid {
		return 0
	}
	return n
}

func (b *bgmService) ofMeta(m scrape.Meta) (bgmRef, bool) {
	if m.ID <= 0 {
		return bgmRef{}, false
	}
	switch m.Source {
	case "bangumi":
		if m.Kind == "tv" {
			if m.Episode <= 0 {
				return bgmRef{}, false
			}
			return bgmRef{Subject: m.ID, Ep: m.Episode, Loose: true}, true
		}
		if m.Kind == "movie" {
			return bgmRef{Subject: m.ID}, true
		}
		return bgmRef{}, false
	case "tmdb", "nfo":
		if m.Kind == "tv" {
			return b.ofTMDB(true, m.ID, m.Season, m.Episode)
		}
		if m.Kind == "movie" {
			return b.ofTMDB(false, m.ID, 0, 0)
		}
		return bgmRef{}, false
	}
	return bgmRef{}, false
}

func (b *bgmService) ofTMDB(tv bool, id, season, episode int) (bgmRef, bool) {
	if id <= 0 {
		return bgmRef{}, false
	}
	if !tv {
		s := b.tables.Get().Film(id)
		if s <= 0 {
			return bgmRef{}, false
		}
		return bgmRef{Subject: s}, true
	}
	if season <= 0 || episode <= 0 {
		return bgmRef{}, false
	}
	s, n := b.tables.Get().Show(id, season, episode)
	if s <= 0 || n <= 0 {
		return bgmRef{}, false
	}
	return bgmRef{Subject: s, Ep: n}, true
}

type bgmMatchKind int

const (
	bgmMatchNone bgmMatchKind = iota
	bgmMatchRef
	bgmMatchPending
	bgmMatchConflict
	bgmMatchRetry
)

type bgmMatch struct {
	kind    bgmMatchKind
	ref     bgmRef
	pending bgmPending
	source  string
	reason  string
}

func (b *bgmService) matchServer(o vfs.OutsideItem) bgmMatch {
	switch o.Type {
	case "Movie":
		movieBgm, movieState := parseOutsideID(o.IDs, "bangumi")
		if movieState == bgmIDInvalid {
			return bgmMatch{kind: bgmMatchConflict, source: "movie_bgm", reason: "invalid_id"}
		}
		if movieState == bgmIDValid {
			return bgmMatch{kind: bgmMatchRef, ref: bgmRef{Subject: movieBgm}, source: "movie_bgm"}
		}
		if tmdbID, tmdbState := parseOutsideID(o.IDs, "tmdb"); tmdbState == bgmIDValid {
			if r, ok := b.ofTMDB(false, tmdbID, 0, 0); ok {
				return bgmMatch{kind: bgmMatchRef, ref: r, source: "movie_tmdb"}
			}
		}
		return bgmMatch{kind: bgmMatchNone, source: "movie", reason: "unmatched"}
	case "Episode":
		if o.Season <= 0 || o.Episode <= 0 {
			return bgmMatch{kind: bgmMatchNone, source: "episode", reason: "invalid_number"}
		}
		epBgmID, epState := parseOutsideID(o.IDs, "bangumi")
		seasonBgmID, seasonState := parseOutsideID(o.SeasonIDs, "bangumi")
		showBgmID, showState := parseOutsideID(o.Show, "bangumi")
		showTMDB, _ := parseOutsideID(o.Show, "tmdb")

		// Explicitly provided malformed IDs must be rejected as conflicts rather than
		// silently falling back to ordinal matching.
		if epState == bgmIDInvalid {
			return bgmMatch{kind: bgmMatchConflict, source: "episode_id", reason: "invalid_episode_id"}
		}
		if seasonState == bgmIDInvalid {
			return bgmMatch{kind: bgmMatchConflict, source: "season_id", reason: "invalid_season_id"}
		}

		tmdbSubject, tmdbEp := 0, 0
		if showTMDB > 0 {
			tmdbSubject, tmdbEp = b.tables.Get().Show(showTMDB, o.Season, o.Episode)
			if tmdbSubject <= 0 || tmdbEp <= 0 {
				tmdbSubject, tmdbEp = 0, 0
			}
		}

		// For S02+, distinguish "show lookup failed" from "show lookup succeeded with no ID":
		// if the show lookup failed, we cannot tell whether seasonBgmID reused S01's ID.
		showUnknownOnLaterSeason := o.Season > 1 && o.ShowFetchFailed
		seasonReusedShow := o.Season > 1 && seasonBgmID > 0 && showBgmID > 0 && seasonBgmID == showBgmID
		reliableSeasonID := seasonBgmID
		if seasonReusedShow || showUnknownOnLaterSeason {
			reliableSeasonID = 0
		}

		// 1. Emby Episode Bangumi ID. Never silently degrade to ep-number matching.
		if epState == bgmIDValid {
			if reliableSeasonID > 0 {
				if tmdbSubject > 0 && tmdbSubject != reliableSeasonID {
					return bgmMatch{
						kind: bgmMatchPending,
						pending: bgmPending{
							Season:      o.Season,
							Episode:     o.Episode,
							EpisodeID:   epBgmID,
							SeasonBgmID: reliableSeasonID,
							ShowBgmID:   showBgmID,
							TMDBSubject: tmdbSubject,
							TMDBEp:      tmdbEp,
						},
						source: "episode_id",
					}
				}
				epNum := o.Episode
				if tmdbSubject == reliableSeasonID && tmdbEp > 0 {
					epNum = tmdbEp
				}
				return bgmMatch{
					kind:   bgmMatchRef,
					ref:    bgmRef{Subject: reliableSeasonID, Ep: epNum, EpisodeID: epBgmID},
					source: "episode_id",
				}
			}
			return bgmMatch{
				kind: bgmMatchPending,
				pending: bgmPending{
					Season:      o.Season,
					Episode:     o.Episode,
					EpisodeID:   epBgmID,
					ShowBgmID:   showBgmID,
					TMDBSubject: tmdbSubject,
					TMDBEp:      tmdbEp,
				},
				source: "episode_id",
			}
		}

		// 2. Emby Season Bangumi ID.
		if reliableSeasonID > 0 {
			if showTMDB > 0 && tmdbSubject > 0 && tmdbSubject != reliableSeasonID && tmdbEp != o.Episode {
				if part1, _ := b.tables.Get().Show(showTMDB, o.Season, 1); part1 == reliableSeasonID {
					return bgmMatch{
						kind:   bgmMatchRef,
						ref:    bgmRef{Subject: tmdbSubject, Ep: tmdbEp},
						source: "tmdb",
					}
				}
			}
			epNum := o.Episode
			if tmdbSubject == reliableSeasonID && tmdbEp > 0 {
				epNum = tmdbEp
			}
			return bgmMatch{
				kind:   bgmMatchRef,
				ref:    bgmRef{Subject: reliableSeasonID, Ep: epNum},
				source: "season_id",
			}
		}

		// On S02+, if the series lookup failed and no independent episode/TMDB evidence
		// exists, stop instead of inferring from an unverified season subject.
		if showUnknownOnLaterSeason && tmdbSubject == 0 {
			return bgmMatch{kind: bgmMatchRetry, source: "season_id", reason: "show_fetch_failed"}
		}

		// 3. TMDB series ID + season + episode.
		if tmdbSubject > 0 && tmdbEp > 0 {
			return bgmMatch{
				kind:   bgmMatchRef,
				ref:    bgmRef{Subject: tmdbSubject, Ep: tmdbEp},
				source: "tmdb",
			}
		}

		// 4. Series Bangumi ID alone: strictly S01 with valid positive episode.
		if o.Season == 1 {
			if showState == bgmIDInvalid {
				return bgmMatch{kind: bgmMatchConflict, source: "series_s1", reason: "invalid_show_id"}
			}
			if showBgmID > 0 {
				return bgmMatch{
					kind:   bgmMatchRef,
					ref:    bgmRef{Subject: showBgmID, Ep: o.Episode},
					source: "series_s1",
				}
			}
		}
		if seasonReusedShow {
			return bgmMatch{kind: bgmMatchConflict, source: "season_id", reason: "season_reused_s1"}
		}
		return bgmMatch{kind: bgmMatchNone, source: "episode", reason: "unmatched"}
	}
	return bgmMatch{kind: bgmMatchNone, source: "other", reason: "unmatched"}
}

func (b *bgmService) ofServer(o vfs.OutsideItem) (bgmRef, bool) {
	m := b.matchServer(o)
	if m.kind != bgmMatchRef || !m.ref.valid() {
		return bgmRef{}, false
	}
	return m.ref, true
}

func bgmSource(s string) string {
	if s == "" {
		return "queue"
	}
	return s
}

func logServerMatchSkip(o vfs.OutsideItem, m bgmMatch) {
	if o.Type != "Episode" && o.Type != "Movie" {
		return
	}
	result := "unmatched"
	switch m.kind {
	case bgmMatchConflict:
		result = "conflict"
	case bgmMatchRetry:
		result = "retry"
	}
	if o.Type == "Episode" {
		log.Printf("bangumi: match source=%s S%02dE%02d ep_id=%d season_subject=%d show_subject=%d result=%s",
			bgmSource(m.source), o.Season, o.Episode,
			outsideID(o.IDs, "bangumi"), outsideID(o.SeasonIDs, "bangumi"), outsideID(o.Show, "bangumi"), result)
	} else {
		log.Printf("bangumi: match source=%s subject=%d result=%s", bgmSource(m.source), outsideID(o.IDs, "bangumi"), result)
	}
}

func fillServerSeasons(srv store.MountServer, items []vfs.OutsideItem) {
	if srv.ID == "" || !vfs.IsMediaServer(srv.Protocol) || srv.Protocol == "Plex" || srv.Protocol == vfs.Feiniu {
		return
	}
	type key struct {
		seasonID string
		showID   string
		season   int
	}
	cache := map[key]map[string]string{}
	for i := range items {
		o := &items[i]
		if o.Type != "Episode" || o.Season <= 0 || o.SeasonID == "" || len(o.SeasonIDs) > 0 {
			continue
		}
		k := key{seasonID: o.SeasonID, showID: o.ShowID, season: o.Season}
		if ids, ok := cache[k]; ok {
			o.SeasonIDs = ids
			continue
		}
		ids, err := vfs.MediaServerSeasonIDs(srv, o.SeasonID, o.ShowID, o.Season)
		if err != nil {
			cache[k] = nil
			continue // preserve already-fetched episode evidence
		}
		cache[k] = ids
		o.SeasonIDs = ids
	}
}

/* ---------- Watched here ---------- */

// bgmWatched marks what req played, once its end was reached. It is counted
// as on its way before this returns (flushPlayback waits for it).
func (a *AppAPI) bgmWatched(req mpv.PlayRequest) {
	dir := a.bgmDir()
	acc, ok := readBgm(dir)
	if !ok {
		return
	}
	b := a.bgm()
	b.mu.Lock()
	b.sending++
	b.mu.Unlock()
	go func() {
		defer func() {
			b.mu.Lock()
			b.sending--
			b.mu.Unlock()
		}()
		srv, isServer := a.serverByID(req.ServerID)
		isServer = isServer && vfs.IsMediaServer(srv.Protocol)
		if isServer {
			if acc.NoServers || req.ReportItemID == "" {
				return
			}
			o, err := vfs.MediaServerOutside(srv, req.ReportItemID)
			if err != nil {
				return
			}
			// If a later-season episode had a transient series lookup failure and has no
			// independent episode Bangumi ID, retry the lookup once before giving up.
			if o.ShowFetchFailed && o.Type == "Episode" && o.Season > 1 {
				if _, epState := parseOutsideID(o.IDs, "bangumi"); epState == bgmIDAbsent {
					time.Sleep(bangumi.Pace)
					if a.bgmDir() != dir {
						return
					}
					if nowAcc, ok := readBgm(dir); !ok || nowAcc.User != acc.User || nowAcc.NoServers {
						return
					}
					if retryItem, rerr := vfs.MediaServerOutside(srv, req.ReportItemID); rerr == nil {
						o = retryItem
					}
				}
			}
			items := []vfs.OutsideItem{o}
			fillServerSeasons(srv, items)
			// Re-verify account dir, identity and switch after async server lookups.
			if a.bgmDir() != dir {
				return
			}
			nowAcc, ok := readBgm(dir)
			if !ok || nowAcc.User != acc.User || nowAcc.NoServers {
				return
			}
			a.bgmMarkMatched(dir, nowAcc.User, items, true, true)
			return
		}
		p := req.Path
		if req.DisplayPath != "" {
			p = req.DisplayPath
		}
		m, ok := a.meta().store.Get(req.ServerID + "|" + p)
		if !ok {
			return
		}
		r, ok := b.ofMeta(m)
		if !ok || !r.valid() {
			return
		}
		if a.bgmDir() != dir {
			return
		}
		nowAcc, ok := readBgm(dir)
		if !ok || nowAcc.User != acc.User {
			return
		}
		a.bgmMark(dir, []bgmRef{r}, true)
	}()
}

func (b *bgmService) idle() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sending == 0
}

// bgmMark passes marks on. A subject the user has finished stays finished:
// marking an episode of it as unwatched, to see it again, is kept here only.
func (a *AppAPI) bgmMark(dir string, refs []bgmRef, on bool) {
	a.bgmQueueAndSend(dir, refs, nil, nil, on, false, "local")
}

func (a *AppAPI) bgmQueueAndSend(dir string, refs []bgmRef, refSources map[int]string, pending []bgmPending, on, fromServer bool, defaultSource string) {
	b := a.bgm()
	bySubject := map[int][]bgmRef{}
	bySource := map[int]string{}
	was := b.seen(dir)
	var validRefs []bgmRef
	for _, r := range refs {
		if r.valid() {
			validRefs = append(validRefs, r)
		}
	}
	if len(validRefs) > 0 {
		b.note(dir, func(s *bgmSeen) {
			for _, r := range validRefs {
				if on {
					delete(s.Not, r.key())
					if k := r.idKey(); k != "" {
						delete(s.Not, k)
					}
				} else if s.has(r) {
					s.Not[r.key()] = true
					if k := r.idKey(); k != "" {
						s.Not[k] = true
					}
				}
			}
		})
	}
	var order []int
	for _, r := range validRefs {
		if !on && (r.isFilm() || was.Subjects[r.Subject].All) || slices.Contains(bySubject[r.Subject], r) {
			continue
		}
		if bySubject[r.Subject] == nil {
			order = append(order, r.Subject)
			src := defaultSource
			if s := refSources[r.Subject]; s != "" {
				src = s
			}
			bySource[r.Subject] = src
		}
		bySubject[r.Subject] = append(bySubject[r.Subject], r)
	}
	var uniqPending []bgmPending
	for _, p := range pending {
		if p.EpisodeID > 0 && p.Season > 0 && p.Episode > 0 && !slices.Contains(uniqPending, p) {
			uniqPending = append(uniqPending, p)
		}
	}
	if len(order) == 0 && len(uniqPending) == 0 {
		return
	}
	for _, s := range order {
		p := bgmQueueFile(dir)
		if err := writeQueueFile(p, bgmChange{Refs: bySubject[s], On: on, FromServer: fromServer, Source: bySource[s]}); err != nil {
			log.Printf("bangumi: queue write failed")
		}
	}
	if len(uniqPending) > 0 {
		p := bgmQueueFile(dir)
		if err := writeQueueFile(p, bgmChange{Pending: uniqPending, On: on, FromServer: fromServer, Source: "episode_id"}); err != nil {
			log.Printf("bangumi: queue write failed")
		}
	}
	b.round.Lock()
	err := a.bgmSendKept(dir)
	b.round.Unlock()
	if err != nil {
		if errors.Is(err, errBgmLost) {
			log.Printf("bangumi: marks result=auth_lost")
			a.bgmTell()
		} else {
			log.Printf("bangumi: marks result=retry status=%d", bangumi.Status(err))
		}
	}
}

func (a *AppAPI) bgmMarkMatched(dir, user string, items []vfs.OutsideItem, on, fromServer bool) {
	if a.bgmDir() != dir {
		return
	}
	acc, ok := readBgm(dir)
	if !ok || (user != "" && acc.User != user) || (fromServer && acc.NoServers) {
		return
	}
	b := a.bgm()
	var refs []bgmRef
	refSources := map[int]string{}
	var pending []bgmPending
	for _, o := range items {
		m := b.matchServer(o)
		switch m.kind {
		case bgmMatchRef:
			if m.ref.valid() {
				refs = append(refs, m.ref)
				if refSources[m.ref.Subject] == "" {
					refSources[m.ref.Subject] = m.source
				}
			}
		case bgmMatchPending:
			pending = append(pending, m.pending)
		default:
			logServerMatchSkip(o, m)
		}
	}
	a.bgmQueueAndSend(dir, refs, refSources, pending, on, fromServer, "server")
}

func (a *AppAPI) bgmMarkFiles(items []store.WatchedItem, on bool) {
	dir := a.bgmDir()
	if _, ok := readBgm(dir); !ok {
		return
	}
	var refs []bgmRef
	for _, m := range a.metasOf(items) {
		if r, ok := a.bgm().ofMeta(m); ok && r.valid() {
			refs = append(refs, r)
		}
	}
	a.bgmMark(dir, refs, on)
}

func (a *AppAPI) bgmMarkServer(srv store.MountServer, o vfs.OutsideItem, eps []vfs.OutsideItem, on bool) {
	a.bgmMarkServerIn(a.bgmDir(), "", srv, o, eps, on)
}

func (a *AppAPI) bgmMarkServerIn(dir, user string, srv store.MountServer, o vfs.OutsideItem, eps []vfs.OutsideItem, on bool) {
	if dir == "" {
		dir = a.bgmDir()
	}
	if a.bgmDir() != dir {
		return
	}
	acc, ok := readBgm(dir)
	if !ok || acc.NoServers || (user != "" && acc.User != user) {
		return
	}
	b := a.bgm()
	b.mu.Lock()
	b.sending++
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.sending--
		b.mu.Unlock()
	}()
	var items []vfs.OutsideItem
	if o.Type == "Season" || o.Type == "Series" {
		items = append(items, eps...)
	} else {
		items = append([]vfs.OutsideItem{o}, eps...)
	}
	fillServerSeasons(srv, items)
	// Re-verify account dir, sign-in identity and NoServers after Emby lookups.
	if a.bgmDir() != dir {
		return
	}
	nowAcc, ok := readBgm(dir)
	if !ok || nowAcc.NoServers || nowAcc.User != acc.User {
		return
	}
	a.bgmMarkMatched(dir, nowAcc.User, items, on, true)
}

type bgmResolveOutcome int

const (
	bgmResolveOK bgmResolveOutcome = iota
	bgmResolveUnmatched
	bgmResolveConflict
)

func (b *bgmService) resolvePending(ctx context.Context, p bgmPending, epsCache map[int][]bangumi.Episode) (bgmRef, bgmResolveOutcome, error) {
	if p.EpisodeID <= 0 || p.Season <= 0 || p.Episode <= 0 {
		return bgmRef{}, bgmResolveUnmatched, nil
	}
	fetchPublic := func(subject int) ([]bangumi.Episode, error) {
		if eps, ok := epsCache[subject]; ok {
			return eps, nil
		}
		eps, err := b.cl.Episodes(ctx, "", subject, false)
		if err != nil {
			return nil, err
		}
		epsCache[subject] = eps
		return eps, nil
	}

	// Case 1: Both reliable season subject and episode ID exist, but TMDB maps elsewhere.
	// Agreement between episode and season beats an outdated TMDB table; otherwise
	// split-cour requires mutual confirmation from TMDB and public /v0/episodes/{id}.
	if p.SeasonBgmID > 0 {
		eps, err := fetchPublic(p.SeasonBgmID)
		if err != nil && bangumi.Again(err) {
			return bgmRef{}, bgmResolveUnmatched, err
		}
		if err == nil {
			candidate := bgmRef{Subject: p.SeasonBgmID, Ep: p.Episode, EpisodeID: p.EpisodeID}
			if idx, _ := candidate.findEpisode(eps); idx >= 0 {
				return candidate, bgmResolveOK, nil
			}
		}
		if p.TMDBSubject <= 0 || p.TMDBEp <= 0 || p.TMDBSubject == p.SeasonBgmID {
			return bgmRef{}, bgmResolveConflict, nil
		}
		info, err := b.cl.EpisodeInfo(ctx, p.EpisodeID)
		if err != nil {
			if bangumi.Again(err) {
				return bgmRef{}, bgmResolveUnmatched, err
			}
			return bgmRef{}, bgmResolveUnmatched, nil
		}
		if info.ID != p.EpisodeID || info.Subject != p.TMDBSubject || info.Type != 0 {
			return bgmRef{}, bgmResolveConflict, nil
		}
		if !epNumberMatches(info.Ep, info.Sort, p.TMDBEp) && !epNumberMatches(info.Ep, info.Sort, p.Episode) {
			return bgmRef{}, bgmResolveConflict, nil
		}
		return bgmRef{Subject: p.TMDBSubject, Ep: p.TMDBEp, EpisodeID: p.EpisodeID}, bgmResolveOK, nil
	}

	// Case 2: Episode ID without reliable season subject.
	info, err := b.cl.EpisodeInfo(ctx, p.EpisodeID)
	if err != nil {
		if bangumi.Again(err) {
			return bgmRef{}, bgmResolveUnmatched, err
		}
		return bgmRef{}, bgmResolveUnmatched, nil
	}
	if info.ID != p.EpisodeID || info.Subject <= 0 || info.Type != 0 {
		return bgmRef{}, bgmResolveConflict, nil
	}
	if p.Season > 1 && p.ShowBgmID > 0 && info.Subject == p.ShowBgmID && p.TMDBSubject != info.Subject {
		return bgmRef{}, bgmResolveConflict, nil
	}
	if p.TMDBSubject > 0 && p.TMDBSubject != info.Subject {
		return bgmRef{}, bgmResolveConflict, nil
	}
	epNum := p.Episode
	if p.TMDBSubject == info.Subject && p.TMDBEp > 0 {
		if epNumberMatches(info.Ep, info.Sort, p.TMDBEp) {
			epNum = p.TMDBEp
		} else if !epNumberMatches(info.Ep, info.Sort, p.Episode) {
			return bgmRef{}, bgmResolveConflict, nil
		}
	} else if !epNumberMatches(info.Ep, info.Sort, p.Episode) {
		return bgmRef{}, bgmResolveConflict, nil
	}
	return bgmRef{Subject: info.Subject, Ep: epNum, EpisodeID: p.EpisodeID}, bgmResolveOK, nil
}

type bgmWriteGuard func() (string, error)

func (a *AppAPI) bgmGuard(dir string, acc bgmAccount, fromServer bool) bgmWriteGuard {
	return func() (string, error) {
		if a.bgmDir() != dir {
			return "", errBgmAborted
		}
		nowAcc, ok := readBgm(dir)
		if !ok {
			return "", errBgmLost
		}
		if nowAcc.User != acc.User || nowAcc.Token != acc.Token {
			return "", errBgmAborted
		}
		if fromServer && nowAcc.NoServers {
			return "", errBgmAborted
		}
		return nowAcc.Token, nil
	}
}

func sortedQueueFiles(qdir string) []os.DirEntry {
	es, _ := os.ReadDir(qdir)
	var out []os.DirEntry
	for _, e := range es {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".json" {
			out = append(out, e)
		}
	}
	return out
}

// bgmSendKept sends what waits in the queue strictly in FIFO order. Callers hold b.round.
func (a *AppAPI) bgmSendKept(dir string) error {
	b := a.bgm()
	qdir := filepath.Join(dir, "queue")
	for {
		es := sortedQueueFiles(qdir)
		if len(es) == 0 {
			return nil
		}
		e := es[0]
		p := filepath.Join(qdir, e.Name())
		fi, err := e.Info()
		if err != nil {
			return err
		}
		var c bgmChange
		if !readJSONFile(p, &c) || (len(c.Refs) == 0 && len(c.Pending) == 0) || time.Since(fi.ModTime()) > traktKeep {
			if rerr := removeQueueFile(p); rerr != nil {
				return rerr
			}
			continue
		}
		if a.bgmDir() != dir {
			return nil
		}
		acc, ok := readBgm(dir)
		if !ok {
			return errBgmLost
		}
		if c.FromServer && acc.NoServers {
			log.Printf("bangumi: queue source=%s result=skipped_servers_disabled", bgmSource(c.Source))
			if rerr := removeQueueFile(p); rerr != nil {
				return rerr
			}
			continue
		}
		allowWrite := a.bgmGuard(dir, acc, c.FromServer)

		if len(c.Pending) > 0 {
			chunkMax := bgmPendingChunkSize
			if chunkMax <= 0 {
				chunkMax = 25
			}
			budget := bgmResolveBudget
			if budget <= 0 {
				budget = 90 * time.Second
			}
			deadline := time.Now().Add(budget)
			epsCache := map[int][]bangumi.Episode{}
			var resolved []bgmRef
			var retryErr error
			processed := 0
			for i := 0; i < len(c.Pending) && i < chunkMax; i++ {
				if _, gerr := allowWrite(); gerr != nil {
					retryErr = gerr
					break
				}
				if i > 0 {
					rem := time.Until(deadline)
					if rem <= 0 {
						break
					}
					wait := min(bangumi.Pace, rem)
					time.Sleep(wait)
					if !time.Now().Before(deadline) {
						break
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				ref, outcome, rerr := b.resolvePending(ctx, c.Pending[i], epsCache)
				cancel()
				if rerr != nil {
					retryErr = rerr
					break
				}
				processed = i + 1
				switch outcome {
				case bgmResolveOK:
					resolved = append(resolved, ref)
				case bgmResolveConflict:
					log.Printf("bangumi: resolve source=episode_id S%02dE%02d ep_id=%d season_subject=%d result=conflict",
						c.Pending[i].Season, c.Pending[i].Episode, c.Pending[i].EpisodeID, c.Pending[i].SeasonBgmID)
				default:
					log.Printf("bangumi: resolve source=episode_id S%02dE%02d ep_id=%d season_subject=%d result=unmatched",
						c.Pending[i].Season, c.Pending[i].Episode, c.Pending[i].EpisodeID, c.Pending[i].SeasonBgmID)
				}
			}

			if errors.Is(retryErr, errBgmLost) {
				return errBgmLost
			}
			if errors.Is(retryErr, errBgmAborted) {
				if nowAcc, ok := readBgm(dir); ok && a.bgmDir() == dir && nowAcc.User == acc.User && c.FromServer && nowAcc.NoServers {
					_ = removeQueueFile(p)
					continue
				}
				return nil
			}
			if processed == 0 {
				if retryErr != nil {
					log.Printf("bangumi: resolve source=episode_id result=retry status=%d", bangumi.Status(retryErr))
					return retryErr
				}
				return nil
			}
			if _, gerr := allowWrite(); gerr != nil {
				if errors.Is(gerr, errBgmLost) {
					return errBgmLost
				}
				if nowAcc, ok := readBgm(dir); ok && a.bgmDir() == dir && nowAcc.User == acc.User && c.FromServer && nowAcc.NoServers {
					_ = removeQueueFile(p)
					continue
				}
				return nil
			}

			was := b.seen(dir)
			bySubject := map[int][]bgmRef{}
			var order []int
			for _, r := range resolved {
				if !c.On && (r.isFilm() || was.Subjects[r.Subject].All) || slices.Contains(bySubject[r.Subject], r) {
					continue
				}
				if bySubject[r.Subject] == nil {
					order = append(order, r.Subject)
				}
				bySubject[r.Subject] = append(bySubject[r.Subject], r)
			}

			// Expand in-place with "<origBase>-<subSeq>.json" so children sort
			// strictly before "<origBase>.json" and before any later queued events.
			base := strings.TrimSuffix(e.Name(), ".json")
			nextSeq := c.NextSeq
			var writtenPaths []string
			var persistErr error
			for _, subj := range order {
				np := filepath.Join(qdir, fmt.Sprintf("%s-%06d.json", base, nextSeq))
				nextSeq++
				if werr := writeQueueFile(np, bgmChange{Refs: bySubject[subj], On: c.On, FromServer: c.FromServer, Source: "episode_id"}); werr != nil {
					persistErr = werr
					break
				}
				writtenPaths = append(writtenPaths, np)
			}
			if persistErr != nil {
				for _, wp := range writtenPaths {
					_ = removeQueueFile(wp)
				}
				log.Printf("bangumi: queue expand write failed result=retry")
				return persistErr
			}
			remaining := c.Pending[processed:]
			if len(remaining) > 0 {
				updated := c
				updated.Pending = remaining
				updated.NextSeq = nextSeq
				if werr := writeQueueFile(p, updated); werr != nil {
					for _, wp := range writtenPaths {
						_ = removeQueueFile(wp)
					}
					log.Printf("bangumi: queue chunk update failed result=retry")
					return werr
				}
			} else if rerr := removeQueueFile(p); rerr != nil {
				for _, wp := range writtenPaths {
					_ = removeQueueFile(wp)
				}
				log.Printf("bangumi: queue remove failed result=retry")
				return rerr
			}

			if len(resolved) > 0 {
				b.note(dir, func(s *bgmSeen) {
					for _, r := range resolved {
						if c.On {
							delete(s.Not, r.key())
							if k := r.idKey(); k != "" {
								delete(s.Not, k)
							}
						} else if s.has(r) {
							s.Not[r.key()] = true
							if k := r.idKey(); k != "" {
								s.Not[k] = true
							}
						}
					}
				})
			}

			if retryErr != nil {
				log.Printf("bangumi: resolve source=episode_id result=retry status=%d", bangumi.Status(retryErr))
				return retryErr
			}
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		res, err := b.send(ctx, acc, c, allowWrite)
		cancel()
		if errors.Is(err, errBgmLost) {
			return errBgmLost
		}
		if bangumi.Status(err) == http.StatusUnauthorized {
			b.lost(dir, acc.Token)
			return errBgmLost
		}
		if errors.Is(err, errBgmAborted) {
			log.Printf("bangumi: send source=%s subject=%d result=aborted", bgmSource(c.Source), c.Refs[0].Subject)
			if nowAcc, ok := readBgm(dir); ok && a.bgmDir() == dir && nowAcc.User == acc.User && c.FromServer && nowAcc.NoServers {
				if rerr := removeQueueFile(p); rerr != nil {
					return rerr
				}
				continue
			}
			return nil
		}
		if bangumi.Again(err) {
			log.Printf("bangumi: send source=%s subject=%d result=retry status=%d", bgmSource(c.Source), c.Refs[0].Subject, bangumi.Status(err))
			return err
		}
		if err != nil {
			log.Printf("bangumi: send source=%s subject=%d result=dropped status=%d", bgmSource(c.Source), c.Refs[0].Subject, bangumi.Status(err))
		} else {
			outcome := "unmatched"
			switch {
			case res.written > 0:
				outcome = "written"
			case res.already > 0:
				outcome = "already"
			case res.conflict > 0:
				outcome = "conflict"
			}
			log.Printf("bangumi: send source=%s subject=%d written=%d already=%d unmatched=%d conflict=%d result=%s",
				bgmSource(c.Source), c.Refs[0].Subject, res.written, res.already, res.unmatched, res.conflict, outcome)
			if res.written > 0 && c.On {
				if _, gerr := allowWrite(); gerr == nil {
					subj := c.Refs[0].Subject
					isFilm := c.Refs[0].isFilm()
					b.setCollection(dir, func(m map[int]bgmCollected) map[int]bgmCollected {
						x := m[subj]
						if isFilm || res.finalKind == bangumi.Done {
							x.Kind = bangumi.Done
							m[subj] = x
						} else if x.Kind != bangumi.Done {
							x.Kind = bangumi.Doing
							m[subj] = x
						}
						return m
					})
					if dir == a.bgmDir() {
						a.calendarChanged()
					}
				}
			}
		}
		if rerr := removeQueueFile(p); rerr != nil {
			return rerr
		}
		if res.written > 0 {
			time.Sleep(bangumi.Pace)
		}
	}
}

func (b *bgmService) lost(dir, token string) {
	b.change(dir, func(acc *bgmAccount) { acc.Lost = acc.Lost || acc.Token == token })
}

type bgmSendResult struct {
	written   int
	already   int
	unmatched int
	conflict  int
	finalKind int
}

// send makes one change. The subject has to be in the collection before its
// episodes can be marked, and is finished with its last one. allowWrite is
// re-checked before every remote write.
func (b *bgmService) send(ctx context.Context, acc bgmAccount, c bgmChange, allowWrite bgmWriteGuard) (bgmSendResult, error) {
	var res bgmSendResult
	if len(c.Refs) == 0 {
		return res, nil
	}
	guard := func() (string, error) {
		if allowWrite == nil {
			return acc.Token, nil
		}
		return allowWrite()
	}
	subject := c.Refs[0].Subject
	if subject <= 0 {
		res.unmatched = len(c.Refs)
		return res, nil
	}
	if c.Refs[0].isFilm() {
		col, err := b.cl.Collection(ctx, acc.Token, acc.User, subject)
		if err != nil {
			return res, err
		}
		res.finalKind = col.Kind
		if !c.On || col.Kind == bangumi.Done {
			res.already = 1
			return res, nil
		}
		tok, err := guard()
		if err != nil {
			return res, err
		}
		if err := b.cl.SetCollection(ctx, tok, subject, bangumi.Done); err != nil {
			return res, err
		}
		res.written = 1
		res.finalKind = bangumi.Done
		return res, nil
	}
	var validRefs []bgmRef
	for _, r := range c.Refs {
		if !r.valid() || r.isFilm() || r.Subject != subject {
			if r.Subject != subject && r.Subject > 0 {
				res.conflict++
			} else {
				res.unmatched++
			}
			continue
		}
		validRefs = append(validRefs, r)
	}
	if len(validRefs) == 0 {
		return res, nil
	}
	col, err := b.cl.Collection(ctx, acc.Token, acc.User, subject)
	if err != nil {
		return res, err
	}
	res.finalKind = col.Kind
	if !c.On && (col.Kind == 0 || col.Kind == bangumi.Done) {
		res.already = len(validRefs)
		return res, nil
	}
	eps, err := b.cl.Episodes(ctx, acc.Token, subject, col.Kind != 0)
	if err != nil {
		return res, err
	}
	var ids []int
	picked := map[int]bool{}
	for _, r := range validRefs {
		i, conflict := r.findEpisode(eps)
		if i < 0 {
			if conflict {
				res.conflict++
				log.Printf("bangumi: send source=%s subject=%d ep=%d ep_id=%d result=conflict", bgmSource(c.Source), subject, r.Ep, r.EpisodeID)
			} else {
				res.unmatched++
				log.Printf("bangumi: send source=%s subject=%d ep=%d ep_id=%d result=unmatched", bgmSource(c.Source), subject, r.Ep, r.EpisodeID)
			}
			continue
		}
		if eps[i].Seen == c.On {
			res.already++
			continue
		}
		if !picked[eps[i].ID] {
			picked[eps[i].ID] = true
			ids = append(ids, eps[i].ID)
			eps[i].Seen = c.On
		}
	}
	if len(ids) == 0 {
		return res, nil
	}
	if c.On && col.Kind != bangumi.Doing && col.Kind != bangumi.Done {
		tok, err := guard()
		if err != nil {
			return res, err
		}
		if err := b.cl.SetCollection(ctx, tok, subject, bangumi.Doing); err != nil {
			return res, err
		}
		col.Kind = bangumi.Doing
	}
	tok, err := guard()
	if err != nil {
		return res, err
	}
	if err := b.cl.SetEpisodes(ctx, tok, subject, ids, c.On); err != nil {
		return res, err
	}
	res.written = len(ids)
	res.finalKind = col.Kind
	if c.On && col.Kind != bangumi.Done && len(eps) > 0 && !slices.ContainsFunc(eps, func(e bangumi.Episode) bool { return !e.Seen }) {
		tok, err := guard()
		if err != nil {
			return res, err
		}
		if err := b.cl.SetCollection(ctx, tok, subject, bangumi.Done); err != nil {
			return res, err
		}
		res.finalKind = bangumi.Done
	}
	return res, nil
}

/* ---------- Watched elsewhere ---------- */

// BangumiSyncNow reads the collection again (立即同步).
func (a *AppAPI) BangumiSyncNow() BangumiState {
	a.bgmSync(true)
	return a.BangumiState()
}

// bgmSync sends what waits and marks the files Bangumi has as watched. whole
// asks for every subject's episodes, not only where their number changed.
func (a *AppAPI) bgmSync(whole bool) {
	b := a.bgm()
	dir := a.bgmDir()
	if _, ok := readBgm(dir); !ok {
		return
	}
	b.round.Lock()
	defer b.round.Unlock()
	b.mu.Lock()
	b.busy++
	b.mu.Unlock()
	a.bgmTell()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if err := b.tables.Update(ctx); err != nil {
		log.Printf("bangumi: table: %v", err)
	}
	err := a.bgmSendKept(dir)
	if err == nil {
		err = a.bgmRead(ctx, dir, whole)
	}
	if err == nil {
		b.change(dir, func(acc *bgmAccount) { acc.Synced = time.Now().UnixMilli() })
	} else {
		log.Printf("bangumi: sync: %v", err)
	}
	b.mu.Lock()
	b.busy--
	b.fail = ""
	if err != nil && !errors.Is(err, errBgmLost) {
		b.fail = i18n.T("svc.err.bangumiReach")
	}
	b.mu.Unlock()
	a.bgmTell()
}

func (a *AppAPI) bgmRead(ctx context.Context, dir string, whole bool) error {
	b := a.bgm()
	acc, ok := readBgm(dir)
	if !ok {
		return errBgmLost
	}
	ms := a.meta().store
	keys := ms.Keys()
	here := map[int]bool{} // subjects of files here
	for _, k := range keys {
		if m, ok := ms.Get(k); ok {
			if r, ok := b.ofMeta(m); ok {
				here[r.Subject] = true
			}
		}
	}
	kinds := []int{bangumi.Done, bangumi.Doing, bangumi.OnHold, bangumi.Dropped}
	if len(here) == 0 {
		kinds = []int{bangumi.Doing} // for 日历 alone
	}
	was := b.seen(dir)
	now := map[int]bgmSubject{}
	all := map[int]bgmCollected{}
	for _, kind := range kinds {
		list, err := b.cl.Collections(ctx, acc.Token, acc.User, kind)
		if err == nil {
			err = func() error {
				for _, c := range list {
					all[c.Subject] = bgmCollected{Kind: kind, Seen: c.Seen, Eps: c.About.Eps}
					switch old, known := was.Subjects[c.Subject]; {
					case !here[c.Subject]:
					case kind == bangumi.Done:
						now[c.Subject] = bgmSubject{All: true}
					case c.Seen == 0:
					case known && !whole && !old.All && old.Count == c.Seen:
						now[c.Subject] = old
					default:
						eps, err := b.cl.Episodes(ctx, acc.Token, c.Subject, true)
						if err != nil {
							return err
						}
						eps = slices.DeleteFunc(eps, func(e bangumi.Episode) bool { return !e.Seen })
						now[c.Subject] = bgmSubject{Count: c.Seen, Seen: eps}
						time.Sleep(bangumi.Pace)
					}
				}
				return nil
			}()
		}
		if bangumi.Status(err) == http.StatusUnauthorized {
			b.lost(dir, acc.Token)
			return errBgmLost
		}
		if err != nil {
			return err
		}
	}
	b.setCollection(dir, func(map[int]bgmCollected) map[int]bgmCollected { return all })
	if len(here) == 0 {
		return nil
	}
	b.note(dir, func(s *bgmSeen) { s.Subjects = now })
	if dir == a.bgmDir() { // the account may have been switched
		a.bgmLay(b.seen(dir), keys)
	}
	return nil
}

func (a *AppAPI) bgmLay(seen bgmSeen, keys []string) {
	b := a.bgm()
	a.layWatched(keys, func(m scrape.Meta) int64 {
		if r, ok := b.ofMeta(m); ok && seen.has(r) {
			return 1 // Bangumi doesn't say when
		}
		return 0
	})
}

// bgmMatched marks a file as watched once it is known what it is.
func (a *AppAPI) bgmMatched(key string, m scrape.Meta) {
	dir := a.bgmDir()
	if _, ok := readBgm(dir); !ok {
		return
	}
	b := a.bgm()
	if r, ok := b.ofMeta(m); ok {
		if s := b.seen(dir); s.has(r) {
			a.bgmLay(s, []string{key})
		}
	}
}
