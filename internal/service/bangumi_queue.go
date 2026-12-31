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
	"strings"
	"sync/atomic"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
)

type bgmChange struct {
	Refs       []bgmRef     `json:"refs,omitempty"` // of one subject
	Pending    []bgmPending `json:"pending,omitempty"`
	NextSeq    int          `json:"nextSeq,omitempty"`
	On         bool         `json:"on"`
	FromServer bool         `json:"fromServer,omitempty"`
	Source     string       `json:"source,omitempty"`
}

var (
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
