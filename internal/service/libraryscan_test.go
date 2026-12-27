package service

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// scanned scans a library of empty files and returns, by path in it, what
// the home was told of each.
func scanned(t *testing.T, names []string) map[string]vfs.MediaItem {
	t.Helper()
	root := t.TempDir()
	for _, n := range names {
		p := filepath.Join(root, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	items, err := vfs.ScanLocalDir(root, "sc")
	if err != nil || len(items) != len(names) {
		t.Fatalf("%d of %d files (%v)", len(items), len(names), err)
	}
	tagShows(items)
	out := map[string]vfs.MediaItem{}
	for _, m := range items {
		rel, _ := filepath.Rel(root, m.Path)
		out[filepath.ToSlash(rel)] = m
	}
	return out
}

func numbered(format string, from, to int) []string {
	var out []string
	for i := from; i <= to; i++ {
		out = append(out, fmt.Sprintf(format, i))
	}
	return out
}

func TestScanMarksExtras(t *testing.T) {
	want := map[string]bool{
		"电影/片名 (2020)/片名.mkv":                   false,
		"电影/片名 (2020)/片名-trailer.mp4":           true,
		"电影/片名 (2020)/预告.mp4":                   true,
		"电影/片名 (2020)/片名 预告片.mp4":               true,
		"电影/片名 (2020)/Sample/sample.mkv":        true,
		"动漫/光阴之外/光阴之外01.mp4":                    false,
		"动漫/光阴之外/光阴之外02.mp4":                    false,
		"动漫/光阴之外/预告片.mp4":                       true,
		"预告合集/片名 预告片.mp4":                       false, // nothing beside it
		"电影/Trailer Park Boys/Trailer Park.mkv": false,
	}
	var names []string
	for n := range want {
		names = append(names, n)
	}
	for n, m := range scanned(t, names) {
		if m.Extra != want[n] {
			t.Errorf("%s: extra %v", n, m.Extra)
		}
		if m.Extra && m.ShowPath != "" {
			t.Errorf("%s: in the show %s", n, m.ShowPath)
		}
	}
}

func TestScanGroupsEpisodes(t *testing.T) {
	for _, c := range []struct {
		show  string // "" when each file keeps its card
		names []string
	}{
		{"/动漫/甲", numbered("动漫/甲/%02d 开始.mp4", 1, 12)},
		{"/动漫/甲", numbered("动漫/甲/%02d.开始.mp4", 1, 12)},
		{"/动漫/甲", numbered("动漫/甲/%02d、开始.mp4", 1, 12)},
		{"/动漫/甲", numbered("动漫/甲/【%02d】开始.mp4", 1, 12)},
		{"/动漫/光阴之外", numbered("动漫/光阴之外/光阴之外%02d.mp4", 1, 30)},
		{"/动漫/光阴之外", numbered("动漫/光阴之外/光阴之外 %02d.mp4", 1, 30)},
		{"/动漫/光阴之外", numbered("动漫/光阴之外/光阴之外%d.mp4", 1, 30)},
		{"/动漫/光阴之外", numbered("动漫/光阴之外/光阴之外(%02d).mp4", 1, 30)},
		{"/动漫/光阴之外", numbered("动漫/光阴之外/%02d-4K.mkv", 1, 12)},
		{"/动漫/光阴之外", numbered("动漫/光阴之外/%02d(4K).mp4", 1, 12)},
		{"/动漫/光阴之外", numbered("动漫/光阴之外/4K %02d.mp4", 1, 12)},
		{"/动漫/光阴之外", append(numbered("动漫/光阴之外/S1/光阴之外-%02d.mp4", 1, 12), numbered("动漫/光阴之外/S2/%02d 开始.mp4", 1, 12)...)},
		{"/动漫/一念永恒", numbered("动漫/一念永恒/一念永恒 第三季 %02d 4K.mp4", 1, 12)},
		{"/动漫/凡人修仙传", numbered("动漫/凡人修仙传/凡人修仙传 年番3 %d.mp4", 148, 153)},
		{"/电视剧/某剧", numbered("电视剧/某剧/某剧%d.mp4", 1, 4)},

		{"", numbered("电影/速度与激情/速度与激情%d.mkv", 1, 10)},
		{"", numbered("动漫/功夫熊猫/功夫熊猫%d.mkv", 1, 4)},
		{"", []string{"电影/哈利波特/1.魔法石.mkv", "电影/哈利波特/2.密室.mkv", "电影/哈利波特/3.阿兹卡班的囚徒.mkv", "电影/哈利波特/4.火焰杯.mkv", "电影/哈利波特/5.凤凰社.mkv"}},
		{"", numbered("电影/007/%02d 诺博士.mkv", 1, 25)},
		{"", numbered("豆瓣250/%03d 肖申克的救赎.mkv", 1, 60)},
		{"", numbered("动漫/吉卜力/%02d 龙猫 (1988).mkv", 1, 12)},
		{"", []string{"电影/数字/21 Grams.mkv", "电影/数字/127 Hours.mkv", "电影/数字/12 Angry Men.mkv", "电影/数字/9 Songs.mkv", "电影/数字/2012.mkv"}},
	} {
		items := scanned(t, c.names)
		for _, n := range c.names {
			if items[n].ShowPath != c.show {
				t.Errorf("%s (of %d): show %q, want %q", n, len(c.names), items[n].ShowPath, c.show)
				break
			}
		}
	}
}
