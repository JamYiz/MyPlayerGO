package scrape

import (
	"fmt"
	"testing"
	"time"
)

// Names that are certain with their folder alone.
func TestNumberedPath(t *testing.T) {
	for in, w := range map[string]want{
		"/动漫/光阴之外/光阴之外01.mp4":                               {Title: "光阴之外", Season: 1, Episode: 1, Kind: "tv"},
		"/动漫/光阴之外/光阴之外(01).mp4":                             {Title: "光阴之外", Season: 1, Episode: 1, Kind: "tv"},
		"/动漫/光阴之外/光阴之外-01.1080p.x265.mp4":                   {Title: "光阴之外", Season: 1, Episode: 1, Kind: "tv"},
		"/动漫/光阴之外/光阴之外 4K 01.mp4":                           {Title: "光阴之外", Season: 1, Episode: 1, Kind: "tv"},
		"/动漫/光阴之外/01-4K.mkv":                                {Title: "光阴之外", Season: 1, Episode: 1, Kind: "tv"},
		"/动漫/光阴之外/01(4K).mp4":                               {Title: "光阴之外", Season: 1, Episode: 1, Kind: "tv"},
		"/动漫/光阴之外/4K 01.mp4":                                {Title: "光阴之外", Season: 1, Episode: 1, Kind: "tv"},
		"/动漫/光阴之外/S1/光阴之外-01.mp4":                           {Title: "光阴之外", Season: 1, Episode: 1, Kind: "tv"},
		"/动漫/光阴之外/S2/01 开始.mp4":                             {Title: "光阴之外", Season: 2, Episode: 1, Kind: "tv"},
		"/动漫/一念永恒/一念永恒 第三季 01 4K.mp4":                       {Title: "一念永恒", Season: 3, Episode: 1, Kind: "tv"},
		"/动漫/一念永恒/一念永恒第三季12.mp4":                            {Title: "一念永恒", Season: 3, Episode: 12, Kind: "tv"},
		"/动漫/凡人修仙传/凡人修仙传 年番3 150.mp4":                       {Title: "凡人修仙传", Season: 1, Episode: 150, Kind: "tv"},
		"/TV/3 Body Problem/Season 1/3 Body Problem 02.mkv": {Title: "3 Body Problem", Season: 1, Episode: 2, Kind: "tv"},

		"/电影/2012.mkv":                 {Kind: "movie"},
		"/电影/1917 (2019).mkv":          {Title: "1917", Year: 2019, Kind: "movie"},
		"/电影/21 Grams.mkv":             {Title: "21 Grams", Kind: "movie"},
		"/电影/127 Hours.mkv":            {Title: "127 Hours", Kind: "movie"},
		"/电影/12 Angry Men.mkv":         {Title: "12 Angry Men", Kind: "movie"},
		"/电影/9 Songs.mkv":              {Title: "9 Songs", Kind: "movie"},
		"/电影/007 大破天幕杀机.mkv":           {Title: "007 大破天幕杀机", Kind: "movie"},
		"/电影/300.mkv":                  {Kind: "movie"},
		"/300.mkv":                     {Kind: "movie"},
		"/电影/300 (2006)/300.mkv":       {Title: "300", Year: 2006, Kind: "movie"},
		"/电影/300 (2006)/300 4K.mkv":    {Title: "300", Year: 2006, Kind: "movie"},
		"/电影/阿凡达2/阿凡达2.mkv":            {Title: "阿凡达2", Kind: "movie"},
		"/电影/速度与激情10.mkv":              {Title: "速度与激情10", Kind: "movie"},
		"/电影/流浪地球2/流浪地球2.mkv":          {Title: "流浪地球2", Kind: "movie"},
		"/电影/让子弹飞 4K.mkv":              {Title: "让子弹飞", Kind: "movie"},
		"/电影/Titanic/Titanic CD01.avi": {Kind: "movie"},
	} {
		got := ParsePath(in)
		if w.Title == "" { // the kind alone
			if w.Kind != "" && (got.Kind != w.Kind || got.Episode != 0) {
				t.Errorf("%s: %+v", in, got)
			}
			continue
		}
		checkGuess(t, in, got, w)
	}
	// The kind of season folder names doesn't change.
	for name, want := range map[string]int{"某剧 第二季 4K": 2, "Show.S02.1080p.WEB-DL.DDP5.1": 2, "Show S02 10bit": 2, "Season 1": 1} {
		if n, _, ok := SeasonFolder(name); !ok || n != want {
			t.Errorf("%s: season %d %v", name, n, ok)
		}
	}
}

// Names that need the other videos of the folder.
func TestParseFolder(t *testing.T) {
	run := func(format string, from, to int) []string {
		var out []string
		for i := from; i <= to; i++ {
			out = append(out, fmt.Sprintf(format, i))
		}
		return out
	}
	for _, c := range []struct {
		dir   string
		files []string
		title string // "" for films
		first int
	}{
		{"/动漫/光阴之外/", run("光阴之外%02d.mp4", 1, 30), "光阴之外", 1},
		{"/动漫/光阴之外/", run("光阴之外 %02d.mp4", 1, 30), "光阴之外", 1},
		{"/动漫/光阴之外/", run("光阴之外%d.mp4", 1, 26), "光阴之外", 1},
		{"/动漫/光阴之外/", run("%02d 开始.mp4", 1, 26), "光阴之外", 1},
		{"/动漫/光阴之外/", run("%02d.开始.mp4", 1, 26), "光阴之外", 1},
		{"/动漫/光阴之外/", run("%d、开始.mp4", 1, 26), "光阴之外", 1},
		{"/动漫/光阴之外/", run("【%02d】开始.mp4", 1, 26), "光阴之外", 1},
		{"/动漫/光阴之外/", run("光阴之外 %02d 开始.mp4", 1, 26), "光阴之外", 1},
		{"/动漫/光阴之外/第一季/", run("%d 开始.mp4", 1, 3), "光阴之外", 1},
		{"/D/光阴之外/S1/", run("光阴之外-%d.mp4", 7, 12), "光阴之外", 7},
		{"/D/海贼王/", run("海贼王%d.mp4", 1001, 1020), "海贼王", 1001},
		{"/电视剧/某剧/", run("%d.开始.mp4", 1, 3), "某剧", 1},

		{"/电影/速度与激情/", run("速度与激情%d.mkv", 1, 10), "", 0},
		{"/D/速度与激情/", run("速度与激情%d.mkv", 1, 10), "", 0},
		{"/动漫/功夫熊猫/", run("功夫熊猫%d.mkv", 1, 4), "", 0},
		{"/电影/哈利波特/", run("%d.魔法石.mkv", 1, 8), "", 0},
		{"/D/哈利波特/", run("%d.魔法石.mkv", 1, 8), "", 0},
		{"/D/007/", run("%02d 诺博士.mkv", 1, 25), "", 0},
		{"/动漫/宫崎骏作品/", run("%02d 龙猫.mkv", 1, 12), "", 0},
		{"/动漫/", run("%02d 龙猫.mkv", 1, 12), "", 0}, // no folder of its own
		{"/动漫/柯南剧场版/", run("名侦探柯南剧场版%02d.mkv", 1, 26), "", 0},
	} {
		var paths []string
		for _, f := range c.files {
			paths = append(paths, c.dir+f)
		}
		for i, g := range ParseFolder(paths) {
			if c.title == "" && (g.Kind != "movie" || g.Episode != 0) ||
				c.title != "" && (g.Title != c.title || g.Episode != c.first+i || g.Kind != "tv" || !g.Matchable()) {
				t.Errorf("%s: %+v", paths[i], g)
				break
			}
		}
	}
}

// Matching reads the file's folder too.
func TestGuessBeside(t *testing.T) {
	files := map[string]string{}
	for i := 1; i <= 26; i++ {
		files[fmt.Sprintf("/动漫/光阴之外/光阴之外%02d.mp4", i)] = "v"
		files[fmt.Sprintf("/动漫/甲乙/S1/%d 开始.mp4", i)] = "v"
	}
	for i := 1; i <= 10; i++ {
		files[fmt.Sprintf("/电影/速度与激情/速度与激情%d.mkv", i)] = "v"
	}
	fs := &memFS{files: files}
	sc := newTestScraper(newFake(t, keyV3), t.TempDir(), keyV3)
	sc.Locate = fs.locate
	for p, ep := range map[string]int{"/动漫/光阴之外/光阴之外20.mp4": 20, "/动漫/甲乙/S1/10 开始.mp4": 10, "/电影/速度与激情/速度与激情10.mkv": 0} {
		if g := sc.guessBeside("s|"+p, "", time.Time{}); g.Episode != ep {
			t.Errorf("%s: %+v", p, g)
		}
	}
}
