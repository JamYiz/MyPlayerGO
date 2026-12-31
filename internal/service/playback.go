package service

import (
	"sync"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/trakt"
)

// External watch reports share Trakt's threshold plus an actual-playback
// check. The local resume cutoff (store.WatchedShare) is independent.
const watchedFrom = 80.0

// playbackNow is replaced in tests to simulate elapsed playback time deterministically.
var playbackNow = time.Now

type playbackTracker struct {
	mu       sync.Mutex
	cur      *playbackSession
	lastPart partResult // mpv may save the preceding disc after a file change
	over     string     // ignore late snapshots for a finished file until it restarts
	closed   bool
}

type playbackSession struct {
	path      string
	req       mpv.PlayRequest
	startPos  float64
	pos, dur  float64
	lastPos   float64
	lastAt    time.Time
	lastSpeed float64
	watched   float64
	paused    bool
	done      chan struct{}
	trakt     *traktSitting
	account   string
}

func (s *playbackSession) progress() float64 {
	return min(100, 100*s.pos/s.dur)
}

// advance accumulates actually played media seconds while ignoring scrubber jumps.
func (s *playbackSession) advance(pos, dur, speed float64, skip bool, now time.Time) {
	if pos < 0 {
		pos = 0
	}
	if !s.paused && !skip && !s.lastAt.IsZero() {
		dtMedia := pos - s.lastPos
		dtWall := max(0.0, now.Sub(s.lastAt).Seconds())
		rate := s.lastSpeed
		if rate < 0.25 || rate > 4 {
			rate = 1
		}
		maxStep := dtWall*rate*2.0 + 2.0
		if dtMedia > 0 && dtMedia <= maxStep {
			s.watched += dtMedia
			if dur > 0 && s.watched > dur {
				s.watched = dur
			}
		}
	}
	s.pos, s.dur = pos, dur
	s.lastPos, s.lastAt = pos, now
	if speed >= 0.25 && speed <= 4 {
		s.lastSpeed = speed
	}
}

// minWatchSeconds is the minimum actual media duration that must be played
// in this session before reporting a watch, preventing false triggers
// when a user opens a file and drags straight to the end while still allowing
// resumed playback near the end to complete cleanly.
func (s *playbackSession) minWatchSeconds() float64 {
	if s.dur <= 0 {
		return 0
	}
	remaining := max(0.0, s.dur-s.startPos)
	floor := min(min(s.dur*0.10, 30.0), max(min(5.0, s.dur*0.5), remaining*0.70))
	need := (s.dur*watchedFrom/100 - s.startPos) * 0.70
	return max(floor, min(s.dur*0.60, need))
}

func (s *playbackSession) watchedEnough() bool {
	return s.dur > 0 && s.progress() >= watchedFrom && s.watched >= s.minWatchSeconds()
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
	now := playbackNow()
	if p.cur == nil {
		if p.over != "" && (p.closed || !s.Playing || s.TimePos < 1 || s.TimePos >= s.Duration*watchedFrom/100) {
			return
		}
		p.over = ""
		speed := s.Speed
		if speed < 0.25 || speed > 4 {
			speed = 1
		}
		startPos := max(0.0, s.TimePos)
		cur := &playbackSession{
			path:      s.Path,
			req:       request(),
			startPos:  startPos,
			lastPos:   startPos,
			lastAt:    now,
			lastSpeed: speed,
			paused:    true,
			done:      make(chan struct{}),
			account:   a.store.AccountDir(),
		}
		p.cur = cur
		if a.canScrobbleMovie(cur.req) {
			cur.trakt = a.matchTrakt(cur.movieRequest(), s.Duration, cur.done)
		}
	}
	cur := p.cur
	cur.advance(s.TimePos, s.Duration, s.Speed, s.Seeking || s.Buffering, now)
	if cur.paused == s.Playing {
		cur.paused = !s.Playing
		what := trakt.Start
		if cur.paused {
			what = trakt.Pause
		}
		if cur.trakt != nil {
			a.queueTrakt(cur.trakt, what, cur.progress())
		}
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
		p.cur.advance(pos, dur, p.cur.lastSpeed, false, playbackNow())
	}
	a.finishPlaybackLocked()
}

// Match the movie on external services, but leave the session's actual
// report ID intact for Emby, history and the end-of-file check.
func (s *playbackSession) movieRequest() mpv.PlayRequest {
	req := s.req
	if req.MovieID != "" {
		req.ReportItemID = req.MovieID
	}
	return req
}

// Each session ends once, whether by file change, EOF or closing the player.
func (a *AppAPI) finishPlaybackLocked() {
	p := &a.playback
	cur := p.cur
	p.cur, p.over = nil, cur.path
	close(cur.done)
	if cur.req.MoreParts {
		p.lastPart = partResult{account: cur.account, server: cur.req.ServerID, item: cur.req.ReportItemID, watched: cur.watchedEnough()}
	}
	if cur.account != a.store.AccountDir() || (cur.req.BlurayMenu && cur.dur < 20*60) || !a.canScrobbleMovie(cur.req) {
		return
	}
	progress := cur.progress()
	watched := cur.watchedEnough()
	if cur.trakt != nil {
		// Trakt counts a stop at 80% as watched. A pause preserves the
		// position after a seek without scrobbling or queuing a watch.
		what := trakt.Stop
		if progress >= watchedFrom && !watched {
			what = trakt.Pause
		}
		a.queueTrakt(cur.trakt, what, progress)
	}
	if watched {
		req := cur.movieRequest()
		a.bgmWatched(req)
		a.webhookWatched(cur.account, req, progress)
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
