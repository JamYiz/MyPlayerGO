package scrape

import (
	"fmt"
	"regexp"
	"strings"
)

// Episodes whose names carry a bare number: "光阴之外01.mp4", "01 开始.mp4",
// "01-4K.mkv". Such a number may as well be part of a film's title or its
// place in a collection, so the folder has to agree, and where one name is
// not enough, the other videos in it.

type numberForm int

const (
	formNone   numberForm = iota
	formAlone             // the number and release tags only
	formBare              // a title, then the number
	formTitled            // the number, then the episode's own title
)

// numberedName is what a name says about its number.
type numberedName struct {
	form   numberForm
	title  string // before the number, "" when it leads
	num    int
	padded bool // "01", which films rarely are
	film   bool // carries a year or a film marker
}

var (
	reLoneNum   = regexp.MustCompile(`(?i)^(\d{1,3})(?:v\d)?(?:完|end|fin)?$`)
	reLeadTitle = regexp.MustCompile(`^(?:(\d{1,3})(?:v\d)?\s+|(0\d{1,2}))([^\d\s].*)$`)
	reNumTitle  = regexp.MustCompile(`(?i)^(.*?[^\d\s])\s*(\d{1,4})(?:v\d)?(?:完|end|fin)?(?:\s+(\D.*))?$`)
	reTagNum    = regexp.MustCompile(`^(.+)-(\d{1,3})$`) // "4K-01"
	rePartWord  = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:cd|dis[ck]|part|pt|vol|track)$`)
	reOpenClose = regexp.MustCompile(`[()【】、,]`)
	// A folder of several films.
	reCollection = regexp.MustCompile(`(?i)电影|剧场版|劇場版|系列|合集|作品|[三四五六七]部曲|movies?|films?|collection|trilogy|saga`)
)

// readNumber finds a bare number in a video's name. show are the titles
// its folder goes by, which may hold numbers themselves.
func readNumber(file string, show []string) numberedName {
	var none numberedName
	name := foldWidth(baseName(file))
	if tmdbMarker(name) > 0 {
		return none
	}
	if m := reGenreLead.FindStringSubmatchIndex(name); m != nil && titleAfterLead(name[m[2]:]) {
		name = name[m[2]:]
	}
	out := numberedName{film: reParenYear.MatchString(name) || reMovieWord.MatchString(name) || reMovieCJK.MatchString(name)}
	name = reDotAudio.ReplaceAllString(reDotCodec.ReplaceAllString(name, "$1$2"), "$1$2$3")
	name = reSquare.ReplaceAllStringFunc(reFps.ReplaceAllString(name, " "), func(b string) string {
		if in := strings.TrimSpace(b[1 : len(b)-1]); reLoneNum.MatchString(in) {
			return " " + in + " "
		}
		return " " // a release group, tags
	})
	name = reOpenClose.ReplaceAllString(name, " ")

	// The words up to the first release tag, and what follows it.
	var head, tail []string
	tagged := false
	put := func(w string) {
		if tagged && len(head) > 0 {
			tail = append(tail, w)
		} else {
			head = append(head, w)
		}
	}
	for _, t := range reSplit.Split(name, -1) {
		if m := reTagNum.FindStringSubmatch(t); m != nil && isStrongNoise(strings.ToLower(m[1])) {
			tagged = true
			put(m[2])
			continue
		}
		if isStrongNoise(strings.ToLower(t)) {
			tagged = true
			continue
		}
		for _, w := range strings.FieldsFunc(t, func(r rune) bool { return strings.ContainsRune("-–—~#", r) }) {
			switch k := classify(w); {
			case k == tMarker:
				return none // "S01E02", "第3集": read elsewhere
			case k == tStrong:
				tagged = true
			case k == tPunct:
			default:
				out.film = out.film || k == tYear
				put(w)
			}
		}
	}
	for len(head) > 1 && classify(head[len(head)-1]) == tWeak {
		head = head[:len(head)-1]
	}
	text := strings.Join(head, " ")
	set := func(form numberForm, title, num string) numberedName {
		out.form, out.title, out.num, out.padded = form, strings.TrimSpace(title), atoi(num), num[0] == '0'
		if out.num == 0 || out.num >= 1900 && out.num <= 2099 {
			return none
		}
		return out
	}
	if m := reLoneNum.FindStringSubmatch(text); m != nil {
		return set(formAlone, "", m[1])
	}
	byShow := false
	for _, s := range show {
		byShow = byShow || strings.HasPrefix(TitleKey(text), s)
	}
	if m := reLeadTitle.FindStringSubmatch(text); m != nil && !byShow && hasLetter(m[3]) {
		return set(formTitled, "", firstNonEmpty(m[1], m[2]))
	}
	if m := reNumTitle.FindStringSubmatch(text); m != nil && hasLetter(m[1]) && !rePartWord.MatchString(m[1]) {
		if m[3] == "" {
			return set(formBare, m[1], m[2])
		}
		// "光阴之外 01 开始"; "Apollo 13 Story" only where the show is so called.
		for _, s := range show {
			if TitleKey(m[1]) == s && hasLetter(m[3]) {
				return set(formTitled, m[1], m[2])
			}
		}
	}
	// "光阴之外 4K 01"
	if len(tail) == 1 && hasLetter(text) && reLoneNum.MatchString(tail[0]) {
		return set(formBare, text, reLoneNum.FindStringSubmatch(tail[0])[1])
	}
	return none
}

type shelfKind int

const (
	shelfUnknown shelfKind = iota
	shelfFilms
	shelfSeries
	shelfAnime // series mostly, but films as well
)

var (
	filmShelves   = toSet(`movie movies film films 电影 影片 电影库 动画电影 剧场版`)
	seriesShelves = toSet(`tv tvshows tvseries shows 剧集 电视剧 连续剧 美剧 日剧 韩剧 国产剧 英剧 泰剧 港剧 台剧 陆剧 番剧 新番 短剧`)
	animeShelves  = toSet(`anime 动漫 动画 动画片 国漫 日漫 韩漫 美漫`)
	reShelfNum    = regexp.MustCompile(`^\d+[\s._-]+`) // "3 Anime"
)

func shelfOf(dir string) shelfKind {
	k := TitleKey(reShelfNum.ReplaceAllString(strings.TrimSpace(dir), ""))
	switch {
	case filmShelves[k]:
		return shelfFilms
	case seriesShelves[k]:
		return shelfSeries
	case animeShelves[k]:
		return shelfAnime
	}
	return shelfUnknown
}

// numberPlace is what the folders above a file say.
type numberPlace struct {
	dirs       []string
	show       []string // titles of the show's folder, as keys
	season     bool     // in a season's folder
	specials   bool
	collection bool
	shelf      shelfKind
}

func placeOf(dirs []string) numberPlace {
	p := numberPlace{dirs: dirs}
	i := 0
	if len(dirs) > 0 {
		if n, title, ok := SeasonFolder(dirs[0]); ok {
			p.season, p.specials = n > 0, n == 0
			if title == "" {
				i = 1
			}
		}
	}
	for i < len(dirs) && shelfOf(dirs[i]) == shelfUnknown && genericDir(dirs[i]) {
		i++
	}
	if i < len(dirs) && shelfOf(dirs[i]) == shelfUnknown {
		g := ParseName(dirs[i])
		for _, t := range []string{g.Title, g.AltTitle} {
			if k := TitleKey(t); k != "" {
				p.show = append(p.show, k)
			}
		}
		if len(p.show) == 0 && g.Episode > 0 {
			p.show = []string{fmt.Sprint(g.Episode)} // "007", "24"
		}
		p.collection = reCollection.MatchString(dirs[i])
		i++
	}
	for _, d := range dirs[min(i, len(dirs)):min(i+2, len(dirs))] {
		if p.shelf = shelfOf(d); p.shelf != shelfUnknown {
			break
		}
	}
	return p
}

// names reports whether title is the show's folder's, or nearly.
func (p numberPlace) names(title string) bool {
	k := TitleKey(title)
	for _, s := range p.show {
		if k == s || titleQuality(title) >= 60 && strings.Contains(s, k) || titleQuality(s) >= 60 && strings.Contains(k, s) {
			return true
		}
	}
	return false
}

// numberRun is what the names of one form in a folder have in common.
type numberRun struct {
	nums   map[int]bool
	lo, hi int
	files  int
	padded bool
	film   bool
}

const (
	// maxNumberedFilms: more films than this don't share a title and tell
	// themselves apart by a number only (速度与激情1 … 10).
	maxNumberedFilms = 12
	// minAnimeRun: titled files that make a season on a shelf with films.
	minAnimeRun = 5
)

func (n numberedName) runKey() string {
	if n.form == formBare {
		return TitleKey(n.title)
	}
	return ""
}

// episode decides whether a number is an episode's. all: how many videos
// the folder holds.
func (p numberPlace) episode(n numberedName, r numberRun, all int) bool {
	if n.film || p.specials {
		return false
	}
	count := len(r.nums)
	inRow := !r.film && count >= 2 && r.hi-r.lo < 2*count
	switch n.form {
	case formAlone:
		_, film := numberFolder(p.dirs, n)
		return !film // as "01.mkv" always was
	case formBare:
		own := p.season || p.names(n.title)
		switch {
		case own && (n.padded || r.padded):
			return true
		case !inRow:
			return false
		case p.season, p.shelf == shelfSeries, p.shelf == shelfAnime && r.padded:
			return true
		}
		return (own || p.shelf == shelfAnime) && count > maxNumberedFilms && p.shelf != shelfFilms && !p.collection
	case formTitled:
		if p.season {
			return n.padded || inRow
		}
		// A numbered collection of films looks just the same.
		if !inRow || len(p.show) == 0 || p.collection || r.files*2 < all {
			return false
		}
		return p.shelf == shelfSeries || p.shelf == shelfAnime && count >= minAnimeRun
	}
	return false
}

// episodeName returns the name of an episode with its number marked as one
// ("光阴之外 EP01.mp4"), for ParseName; file as it is when it says nothing or
// isn't one. videos are the names of the videos in its folder.
func episodeName(file string, p numberPlace, runs map[string]numberRun, all int) string {
	n := readNumber(file, p.show)
	if n.form == formNone || !p.episode(n, runs[n.runKey()], all) {
		return file
	}
	if g := ParseName(file); g.Episode > 0 || g.Junk || g.KindSure {
		return file // known already, or a film
	}
	ext := ""
	if isVideoName(file) {
		ext = file[strings.LastIndexByte(file, '.'):]
	}
	return strings.TrimSpace(fmt.Sprintf("%s EP%02d", n.title, n.num)) + ext
}

func numberRuns(files []string, p numberPlace) map[string]numberRun {
	runs := map[string]numberRun{}
	for _, f := range files {
		n := readNumber(f, p.show)
		if n.form != formBare && n.form != formTitled {
			continue
		}
		r := runs[n.runKey()]
		if r.nums == nil {
			r = numberRun{nums: map[int]bool{}, lo: n.num, hi: n.num}
		}
		r.nums[n.num] = true
		r.lo, r.hi = min(r.lo, n.num), max(r.hi, n.num)
		r.files++
		r.padded = r.padded || n.padded
		r.film = r.film || n.film
		runs[n.runKey()] = r
	}
	return runs
}

// ParseFolder is ParsePath for the videos of one folder, which are read
// together: "光阴之外 10.mp4" is an episode beside "光阴之外 01.mp4".
func ParseFolder(paths []string) []Guess {
	out := make([]Guess, len(paths))
	if len(paths) == 0 {
		return out
	}
	files := make([]string, len(paths))
	var dirs []string
	for i, p := range paths {
		files[i], dirs = splitPath(p)
	}
	place := placeOf(dirs)
	runs := numberRuns(files, place)
	for i, f := range files {
		out[i] = parseIn(episodeName(f, place, runs, len(files)), dirs)
	}
	return out
}

// parseBeside is ParsePath for one file, given the names of the videos in
// its folder.
func parseBeside(fullPath string, videos []string) Guess {
	file, dirs := splitPath(fullPath)
	place := placeOf(dirs)
	return parseIn(episodeName(file, place, numberRuns(videos, place), len(videos)), dirs)
}

// numberFolder reports whether a lone number names a film where it lies: in
// a folder of films, or in its own ("300 (2006)"), whose year it returns.
func numberFolder(dirs []string, n numberedName) (year int, ok bool) {
	if n.padded {
		return 0, false
	}
	if len(dirs) == 0 || shelfOf(dirs[0]) == shelfFilms {
		return 0, true
	}
	d := ParseName(dirs[0])
	return d.Year, d.Title == "" && d.AltTitle == "" && d.Episode == n.num
}

// numberFilm is the film a lone number names, "300.mkv".
func numberFilm(file string, g Guess, dirs []string) (Guess, bool) {
	n := readNumber(file, nil)
	if n.form != formAlone || g.Title != "" || g.AltTitle != "" || g.Episode != n.num || g.Season > 1 {
		return g, false
	}
	year, ok := numberFolder(dirs, n)
	if !ok {
		return g, false
	}
	if g.Year == 0 {
		g.Year = year
	}
	g.Title, g.Season, g.Episode = fmt.Sprint(n.num), 0, 0
	g.Kind, g.KindSure = "movie", false
	g.rate(file, false, false)
	return g, true
}
