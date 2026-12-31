package service

import (
	"fmt"
	"slices"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// Emby may not know the runtime of a STRM file. Keep the observed runtime
// and position per item, independent of the stream URL and its access token.
func movieResume(parts []vfs.MSItem, history []store.HistoryEntry, remember bool) int {
	latest := -1
	used := make(map[string]bool, len(parts))
	for _, h := range history { // newest first
		if h.DurationSec <= 0 || h.RemoteID == "" || used[h.RemoteID] {
			continue
		}
		for i := range parts {
			p := &parts[i]
			if h.ServerID != p.ServerID || h.RemoteID != p.ID {
				continue
			}
			if latest < 0 {
				latest = i
			}
			used[h.RemoteID] = true
			p.RuntimeSec, p.PositionSec = int(h.DurationSec), int(h.PositionSec)
			p.Played = h.Finished()
			break
		}
	}
	if !remember {
		return 1
	}
	if latest >= 0 {
		if !parts[latest].Played {
			return latest + 1
		}
		return (latest+1)%len(parts) + 1
	}
	for i, p := range parts {
		if !p.Played {
			return i + 1
		}
	}
	return 1
}

// prepareMovie runs before resolving a STRM address. Every disc needs its
// own server item ID, stream, subtitles, history key and playback reports.
func (a *AppAPI) prepareMovie(req mpv.PlayRequest, item vfs.MSItem) (mpv.PlayRequest, []PlaylistItem) {
	root := item.Parts[0]
	at := item.ResumePart - 1
	if req.MoviePartID != "" || item.ID != root.ID {
		id := req.MoviePartID
		if id == "" {
			id = item.ID
		}
		at = slices.IndexFunc(item.Parts, func(p vfs.MSItem) bool { return p.ID == id })
	} else if req.FromStart {
		at = 0
	}
	if at < 0 || at >= len(item.Parts) {
		at = 0
	}
	st := a.store.Snapshot()
	list := make([]PlaylistItem, len(item.Parts))
	var pending []string
	for i, part := range item.Parts {
		m := part.Media
		label := fmt.Sprintf("CD%d", i+1)
		it := PlaylistItem{Title: label, Sub: root.Name, PlayTitle: root.Name + " · " + label,
			MovieID: root.ID, MoreParts: i+1 < len(list), ServerID: root.ServerID, RemoteID: part.ID,
			Path: m.StreamURL, MediaID: m.ID, HasBlurayMenu: m.HasBlurayMenu,
			LogoURL: root.LogoURL, ThumbURL: root.ThumbURL, Duration: float64(part.RuntimeSec), Watched: part.Played}
		if !part.Played && it.Duration > 0 {
			it.Progress = float64(part.PositionSec) / it.Duration
		}
		if it.MoreParts && (!part.Played || partHistory(st.History, root.ServerID, part.ID).PartSkipped) {
			pending = append(pending, part.ID)
		}
		list[i] = it
	}
	list[len(list)-1].PendingParts = pending
	chosen := list[at]
	if chosen.RemoteID != req.ReportItemID {
		req.Path, req.DisplayPath = chosen.Path, ""
		req.MediaID, req.ReportItemID = chosen.MediaID, chosen.RemoteID
		req.HasBlurayMenu = chosen.HasBlurayMenu
	}
	req.Title, req.LogoURL = chosen.PlayTitle, chosen.LogoURL
	req.MovieID, req.MoreParts = chosen.MovieID, chosen.MoreParts
	req.PendingParts = chosen.PendingParts
	req.StartSec = 0
	if !req.FromStart && !chosen.Watched && st.Settings.RememberProgress {
		req.StartSec = float64(item.Parts[at].PositionSec)
	}
	return req, list
}

func partHistory(history []store.HistoryEntry, server, id string) store.HistoryEntry {
	for _, h := range history {
		if h.ServerID == server && h.RemoteID == id {
			return h
		}
	}
	return store.HistoryEntry{}
}

// Keep only the last disc's outcome for late history callbacks.
type partResult struct {
	account, server, item string
	watched               bool
}

// History may arrive before endPlayback. Project the final sample on a copy
// so saving progress never advances the real session twice.
func (p *playbackTracker) partSkipped(req mpv.PlayRequest, pos, dur float64, account string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.cur
	if s != nil && s.account == account && s.req.ServerID == req.ServerID && s.req.ReportItemID == req.ReportItemID && s.req.Path == req.Path {
		final := *s
		final.advance(pos, dur, s.lastSpeed, false, playbackNow())
		return !final.watchedEnough()
	}
	last := p.lastPart
	return last.account != account || last.server != req.ServerID || last.item != req.ReportItemID || !last.watched
}

// Jumping straight to the last disc should not scrobble the whole movie.
// Earlier parts may have finished since the playlist was assembled.
func (a *AppAPI) canScrobbleMovie(req mpv.PlayRequest) bool {
	if req.MoreParts {
		return false
	}
	if len(req.PendingParts) == 0 {
		return true
	}
	history := a.store.Snapshot().History
	for _, id := range req.PendingParts {
		h := partHistory(history, req.ServerID, id)
		if h.PartSkipped || h.DurationSec <= 0 || h.PositionSec*100 < h.DurationSec*watchedFrom {
			return false
		}
	}
	return true
}
