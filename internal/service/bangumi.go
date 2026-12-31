package service

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/buildinfo"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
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
//
// This file owns account state. bangumi_watched.go gathers local changes,
// bangumi_match.go identifies subjects and episodes, bangumi_queue.go keeps
// pending changes and bangumi_send.go writes them. bangumi_sync.go imports
// the remote collection and applies watched marks locally.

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
	bgmOnce sync.Once
	bgmSvc  *bgmService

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

func (b *bgmService) lost(dir, token string) {
	b.change(dir, func(acc *bgmAccount) { acc.Lost = acc.Lost || acc.Token == token })
}
