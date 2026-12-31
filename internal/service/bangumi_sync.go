package service

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
)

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
