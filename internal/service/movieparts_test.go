package service

import (
	"testing"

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
	if last.MoreParts || last.ReportItemID != "three" || (&playbackSession{req: last}).movieRequest().ReportItemID != "one" {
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

func TestMoviePartsIntermediateEnd(t *testing.T) {
	a := newTestAPI(t)
	req := mpv.PlayRequest{Path: "a", MovieID: "one", MoreParts: true, ReportItemID: "one"}
	a.observePlayback(mpv.LiveSnapshot{Running: true, Playing: true, Path: "a", Duration: 100, TimePos: 10}, func() mpv.PlayRequest { return req })
	if a.playback.cur == nil || a.playback.cur.trakt != nil {
		t.Fatal("intermediate disc scrobbled")
	}
	a.endPlayback(req, 100, 100)
	if a.playback.cur != nil || a.webhook.pending.Load() != 0 {
		t.Fatal("intermediate disc sent a notification")
	}
}
