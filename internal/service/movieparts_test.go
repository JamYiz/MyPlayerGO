package service

import (
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

func TestMoviePartsResumeAndSelect(t *testing.T) {
	a := newTestAPI(t)
	_ = a.store.Update(func(st *store.State) { st.Settings.RememberProgress = true })
	var parts []vfs.MSItem
	for _, id := range []string{"one", "two", "three"} {
		parts = append(parts, vfs.MSItem{ID: id, ServerID: "s", Name: "Film", Media: &vfs.MediaItem{ID: "s-" + id, StreamURL: "stream-" + id}})
	}
	history := []store.HistoryEntry{
		{ServerID: "other", RemoteID: "three", DurationSec: 1200, PositionSec: 250},
		{ServerID: "s", RemoteID: "two", DurationSec: 1200, PositionSec: 365},
		{ServerID: "s", RemoteID: "one", DurationSec: 1500, PositionSec: 1500},
		{ServerID: "s", RemoteID: "two", DurationSec: 1200, PositionSec: 15},
	}
	item := parts[0]
	item.Parts = parts
	item.ResumePart = movieResume(parts, history, true)
	if item.ResumePart != 2 || !parts[0].Played || parts[1].PositionSec != 365 {
		t.Fatal("wrong resume")
	}
	req := mpv.PlayRequest{ServerID: "s", ReportItemID: "one", MediaID: "s-one", Path: "stream-one"}
	resumed, list := a.prepareMovie(req, item)
	if resumed.ReportItemID != "two" || resumed.MediaID != "s-two" || resumed.Path != "stream-two" || resumed.StartSec != 365 || !resumed.MoreParts {
		t.Fatal("failed to resume on CD2")
	}
	p := &playlist{}
	p.set("film", list, 0)
	if !p.continuesMovie() || walk(p, 1, 1) != "CD2" || !p.continuesMovie() || walk(p, 1, 1) != "CD3" || p.continuesMovie() || p.hasNext() {
		t.Fatal("incorrect CD sequence")
	}
	req.MoviePartID = "three"
	last, _ := a.prepareMovie(req, item)
	if a.canScrobbleMovie(last) {
		t.Fatal("skipping CD2 marked the movie watched")
	}
	_ = a.store.Update(func(st *store.State) {
		st.History = []store.HistoryEntry{{ServerID: "s", RemoteID: "two", DurationSec: 1200, PositionSec: 1200}}
	})
	if !a.canScrobbleMovie(last) {
		t.Fatal("completed earlier parts not recognized")
	}
	if last.MoreParts || last.ReportItemID != "three" || movieRequest(last).ReportItemID != "one" {
		t.Fatal("wrong final scrobble identity")
	}
	req.MoviePartID = "one"
	first, _ := a.prepareMovie(req, item)
	if first.ReportItemID != "one" || first.StartSec != 0 || !first.MoreParts {
		t.Fatal("manual CD1 selection lost")
	}
	req.MoviePartID = ""
	req.FromStart = true
	first, _ = a.prepareMovie(req, item)
	if first.ReportItemID != "one" || first.StartSec != 0 {
		t.Fatal("restart did not reset selection")
	}
	if movieResume(parts, history, false) != 1 || movieResume(parts, history[2:3], true) != 2 {
		t.Fatal("resume preference or next disc ignored")
	}
}

func TestMoviePartsSeekDoesNotCompleteFilm(t *testing.T) {
	pc := newTestPC(t, "MovieParts", 1)
	pc.run(func(a *AppAPI) {
		useTrakt(t)
		first := mpv.PlayRequest{ServerID: "s", Path: "stream-one", MovieID: "one", ReportItemID: "one", MoreParts: true}
		last := mpv.PlayRequest{ServerID: "s", MovieID: "one", ReportItemID: "two", PendingParts: []string{"one"}}
		see := func(pos float64) {
			a.traktObserve(mpv.LiveSnapshot{Running: true, Playing: true, Path: first.Path, Duration: 1000, TimePos: pos}, func() mpv.PlayRequest { return first })
		}
		see(0)
		see(4)
		a.recordHistory(first, 990, 1000, false)
		a.traktEnded(first, 990, 1000)
		if a.canScrobbleMovie(last) {
			t.Fatal("skipped CD1 counted as watched")
		}
		parts := []vfs.MSItem{
			{ID: "one", ServerID: "s", Media: &vfs.MediaItem{StreamURL: "stream-one"}},
			{ID: "two", ServerID: "s", Media: &vfs.MediaItem{StreamURL: "stream-two"}},
		}
		resume := movieResume(parts, a.store.Snapshot().History, true)
		req, _ := a.prepareMovie(last, vfs.MSItem{ID: "two", Parts: parts, ResumePart: resume})
		if !parts[0].Played || a.canScrobbleMovie(req) {
			t.Fatal("reopening the playlist lost the distinction between resume and reporting")
		}
		a.traktObserve(mpv.LiveSnapshot{}, nil)
		see(0)
		tr := a.trakt()
		tr.mu.Lock()
		tr.cur.part.at = time.Now().Add(-850 * time.Second)
		tr.mu.Unlock()
		see(850)
		a.traktEnded(first, 850, 1000)
		a.recordHistory(first, 850, 1000, false)
		if !a.canScrobbleMovie(req) {
			t.Fatal("genuine playback of CD1 was ignored after EOF")
		}
	})
}

func TestMoviePartsFinalDisc(t *testing.T) {
	a := newTestAPI(t)
	now := time.Now()
	for _, tc := range []struct {
		name                string
		start, end, elapsed float64
		want                string
	}{
		{"seek to credits", 0, 990, 3, "pause"},
		{"resume and finish", 750, 850, 100, "stop"},
		{"partial", 0, 350, 350, "stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &partWatch{account: a.store.AccountDir()}
			w.observe(tc.start, 1, false, now)
			w.observe(tc.end, 1, false, now.Add(time.Duration(tc.elapsed)*time.Second))
			cur := &traktSitting{req: mpv.PlayRequest{MovieID: "root", ReportItemID: "cd2"}, part: w, pos: tc.end, dur: 1000}
			// Leave the worker stopped to inspect the queued report.
			tr := &traktService{cur: cur, working: true}
			a.traktEndLocked(tr)
			if len(tr.jobs) != 1 || tr.jobs[0].what != tc.want || cur.req.ReportItemID != "cd2" {
				t.Fatalf("unexpected report: %+v", tr.jobs)
			}
		})
	}
}
