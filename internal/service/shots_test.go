package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
)

func TestShotName(t *testing.T) {
	now := time.Date(2026, 12, 27, 20, 15, 9, 0, time.Local)
	for _, c := range []struct {
		title    string
		pos, dur float64
		want     string
	}{
		{"流浪地球 2", 3192.9, 10380, "流浪地球 2 00-53-12"},
		{"Dune: Part Two", 0, 9960, "Dune - Part Two 00-00-00"},
		{"Inception.2010.1080p.mkv", 7384, 8880, "Inception.2010.1080p 02-03-04"},
		{"Mr. Robot", 61, 3000, "Mr. Robot 00-01-01"},
		{`a/b\c*d?"e"<f>|g`, 1, 2, "a-b-c_d_'e'_f__g 00-00-01"},
		{"CON", 1, 2, "CON_ 00-00-01"},
		{"..hidden", 1, 2, "hidden 00-00-01"},
		{"to be continued...", 1, 2, "to be continued 00-00-01"},
		{"a\u202egnp.exe\n\x7f", 1, 2, "agnp.exe 00-00-01"},
		{"", 1, 2, "MyPlayerGO 00-00-01"},
		{"???", 1, 2, "MyPlayerGO 00-00-01"},
		{"CCTV-1", 12, 0, "CCTV-1 20261227-201509"},
	} {
		if got := shotName(mpv.LiveSnapshot{Title: c.title, TimePos: c.pos, Duration: c.dur}, now); got != c.want {
			t.Errorf("%q: %q, want %q", c.title, got, c.want)
		}
	}
	long := shotName(mpv.LiveSnapshot{Title: strings.Repeat("很长的片名", 40), TimePos: 1, Duration: 2}, now)
	if len(long)+len(" (99).avif") > 143 || !utf8.ValidString(long) || !strings.HasSuffix(long, " 00-00-01") {
		t.Errorf("%d bytes: %q", len(long), long)
	}
	if got := shotName(mpv.LiveSnapshot{Title: "IMG_1", Image: true}, now); got != "IMG_1" {
		t.Error(got)
	}
}

func TestShotFormat(t *testing.T) {
	windows, mac, linux := []string{"png", "jpg", "jxr", "avif"}, []string{"png", "jpg", "avif"}, []string{"png", "jpg"}
	for _, c := range []struct {
		want string
		have []string
		got  string
	}{
		{"", windows, "png"}, {"jxr", windows, "jxr"}, {"jxr", mac, "avif"}, {"jxr", linux, "png"},
		{"avif", linux, "png"}, {"jpg", linux, "jpg"}, {"bmp", windows, "png"},
	} {
		if got := shotFormat(c.want, c.have); got != c.got {
			t.Errorf("%q of %v: %q, want %q", c.want, c.have, got, c.got)
		}
	}
}

// A screenshot never takes the place of a file.
func TestWriteNew(t *testing.T) {
	p := filepath.Join(t.TempDir(), "Film 00-00-01.png")
	for i, want := range []string{"Film 00-00-01.png", "Film 00-00-01 (2).png", "Film 00-00-01 (3).png"} {
		got, err := writeNew(p, []byte{byte(i)})
		if err != nil || filepath.Base(got) != want {
			t.Fatalf("%q, %v, want %q", got, err, want)
		}
	}
	if b, _ := os.ReadFile(p); len(b) != 1 || b[0] != 0 {
		t.Errorf("the first file changed: %v", b)
	}
	if _, err := writeNew(filepath.Join(p, "x", "y.png"), nil); err == nil || errors.Is(err, os.ErrExist) {
		t.Errorf("no folder: %v", err)
	}
}
