package service

import (
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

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
