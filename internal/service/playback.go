package service

import (
	"sync"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/trakt"
)

// Playback completion is independent of sign-in and of provider ID matching.
const watchedFrom = 80.0

type playbackTracker struct {
	mu     sync.Mutex
	cur    *playbackSession
	over   string // ignore late snapshots for a finished file until it restarts
	closed bool
}

type playbackSession struct {
	path     string
	req      mpv.PlayRequest
	pos, dur float64
	paused   bool
	done     chan struct{}
	trakt    *traktSitting
	account  string
}

func (s *playbackSession) progress() float64 {
	return min(100, 100*s.pos/s.dur)
}

func (a *AppAPI) observePlayback(s mpv.LiveSnapshot, request func() mpv.PlayRequest) {
	p := &a.playback
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cur != nil && (!s.Running || s.Path != p.cur.path) {
		a.finishPlaybackLocked()
	}
	if s.Path != p.over || !s.Running || s.Loading {
		p.over, p.closed = "", false
	}
	if !s.Running || s.Path == "" || s.Loading || s.Duration <= 0 || s.Error != "" || s.Audio || s.Image || s.Live || s.DiscMenuActive {
		return
	}
	if p.cur == nil {
		if p.over != "" && (p.closed || !s.Playing || s.TimePos < 1 || s.TimePos >= s.Duration*watchedFrom/100) {
			return
		}
		p.over = ""
		cur := &playbackSession{path: s.Path, req: request(), paused: true, done: make(chan struct{}), account: a.store.AccountDir()}
		p.cur = cur
		cur.trakt = a.matchTrakt(cur.req, s.Duration, cur.done)
	}
	cur := p.cur
	cur.pos, cur.dur = s.TimePos, s.Duration
	if cur.paused == s.Playing {
		cur.paused = !s.Playing
		what := trakt.Start
		if cur.paused {
			what = trakt.Pause
		}
		a.queueTrakt(cur.trakt, what, cur.progress())
	}
}

// The next file may have begun before mpv reports the previous file's end.
func (a *AppAPI) endPlayback(req mpv.PlayRequest, pos, dur float64) {
	p := &a.playback
	p.mu.Lock()
	defer p.mu.Unlock()
	if dur == 0 {
		p.closed = true
	}
	if p.cur == nil || p.cur.req.Path != req.Path || p.cur.req.ReportItemID != req.ReportItemID {
		return
	}
	if dur > 0 && pos > 0 {
		p.cur.pos, p.cur.dur = pos, dur
	}
	a.finishPlaybackLocked()
}

// Each session ends once, whether by file change, EOF or closing the player.
func (a *AppAPI) finishPlaybackLocked() {
	p := &a.playback
	cur := p.cur
	p.cur, p.over = nil, cur.path
	close(cur.done)
	progress := cur.progress()
	a.queueTrakt(cur.trakt, trakt.Stop, progress)
	if progress >= watchedFrom && !(cur.req.BlurayMenu && cur.dur < 20*60) && cur.account == a.store.AccountDir() {
		a.bgmWatched(cur.req)
		a.webhookWatched(cur.account, cur.req, progress)
	}
}

// Give pending deliveries a short grace period before an extra player exits.
func (a *AppAPI) flushPlayback(wait time.Duration) {
	t := a.trakt()
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		t.mu.Lock()
		done := len(t.jobs) == 0 && !t.telling
		t.mu.Unlock()
		if done && a.bgm().idle() && a.webhook.pending.Load() == 0 {
			return
		}
	}
}
