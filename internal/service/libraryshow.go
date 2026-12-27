package service

import (
	"path"
	"strings"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/scrape"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// tagShows marks the episodes among a library scan's files with their
// show's folder (MediaItem.ShowPath), by the rules of showEpisodes: the
// folder above their season folders, or the one they lie in. The home shows
// each such folder as one poster. It also marks the trailers and samples
// kept beside a video (MediaItem.Extra), which the home leaves out.
func tagShows(items []vfs.MediaItem) {
	type group struct {
		items    []int
		numbered int
		titles   map[string]bool
		packs    map[string]bool
		named    bool // in season folders
		season   bool
	}
	groups := map[string]*group{}
	guess := make([]scrape.Guess, len(items))
	place := func(key, dir string, i int, named, season bool, pack string) {
		k := key + "\x00" + dir
		g := groups[k]
		if g == nil {
			g = &group{titles: map[string]bool{}, packs: map[string]bool{}}
			groups[k] = g
		}
		g.items = append(g.items, i)
		g.named = g.named || named
		g.season = season
		if pack != "" {
			g.packs[pack] = true
		}
		if guess[i].Episode > 0 {
			g.numbered++
			if t := scrape.TitleKey(guess[i].Title); t != "" {
				g.titles[t] = true
			}
		}
	}
	source := func(m *vfs.MediaItem) string {
		return m.ServerID + "\x00" + m.ShortcutID + "\x00" + m.LibraryPath
	}
	folder := func(m *vfs.MediaItem) string { return path.Clean("/" + strings.Trim(m.Dir, "/")) }
	extra := make([]bool, len(items))
	videos := map[string][]int{} // by folder
	for i := range items {
		m := &items[i]
		if m.Dir == "" || m.HasBlurayMenu {
			continue
		}
		if extra[i] = scrape.IsExtra(path.Base(strings.ReplaceAll(m.Path, "\\", "/"))); !extra[i] {
			k := source(m) + "\x00" + folder(m)
			videos[k] = append(videos[k], i)
		}
	}
	for _, is := range videos {
		paths := make([]string, len(is))
		for j, i := range is {
			paths[j] = items[i].Path
		}
		for j, g := range scrape.ParseFolder(paths) {
			guess[is[j]] = g
		}
	}
	for i := range items {
		m := &items[i]
		m.Extra = false
		if m.Dir == "" || m.HasBlurayMenu {
			continue
		}
		key, dir := source(m), folder(m)
		if extra[i] {
			m.Extra = len(videos[key+"\x00"+dir]) > 0 ||
				scrape.SidelineFolder(path.Base(dir)) && len(videos[key+"\x00"+path.Dir(dir)]) > 0
			continue
		}
		root := "/"
		if m.ShortcutID == "" && m.LibraryPath != "" {
			root = path.Clean("/" + strings.Trim(m.LibraryPath, "/"))
		}
		if dir == root {
			continue // loose files of the library itself
		}
		up := path.Dir(dir)
		_, pack, isSeason := scrape.SeasonFolder(path.Base(dir))
		switch {
		case isSeason && up != root:
			place(key, up, i, true, false, pack)
		case isSeason:
			place(key, dir, i, true, true, "")
		default:
			place(key, dir, i, false, false, "")
		}
	}
	for k, g := range groups {
		if len(g.packs) > 1 || g.numbered == 0 || g.numbered*2 < len(g.items) ||
			!g.named && (len(g.items) < 2 || len(g.titles) > 1) {
			continue
		}
		dir := k[strings.LastIndex(k, "\x00")+1:]
		for _, i := range g.items {
			items[i].ShowPath, items[i].ShowSeason = dir, g.season
		}
	}
}
