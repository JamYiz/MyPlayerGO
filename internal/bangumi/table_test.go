package bangumi

import (
	"bytes"
	"compress/gzip"
	"testing"
)

func TestTable(t *testing.T) {
	ts := &Tables{Dir: t.TempDir()}
	tb := ts.Get()
	if len(tb.films) < 1500 || len(tb.shows) < 4000 {
		t.Fatalf("%d films, %d seasons", len(tb.films), len(tb.shows))
	}
	// 葬送のフリーレン: TMDB has the second season's episodes in the first.
	for _, c := range [][5]int{{209867, 1, 1, 400602, 1}, {209867, 1, 28, 400602, 28}, {209867, 1, 29, 515759, 1}, {209867, 1, 31, 515759, 3}, {209867, 7, 1, 0, 0}, {1396, 1, 1, 0, 0}} {
		if s, n := tb.Show(c[0], c[1], c[2]); s != c[3] || n != c[4] {
			t.Errorf("%v: %d, %d", c, s, n)
		}
	}
	two, err := readTable(gz(`[[1,1,1,10],[1,1,1,11],[1,1,13,12],[5,0,0,50],[6,0,0,60],[6,0,0,61]]`))
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := two.Show(1, 1, 5); s != 0 {
		t.Errorf("two begin there, but %d", s)
	}
	if s, n := two.Show(1, 1, 14); s != 12 || n != 2 {
		t.Errorf("%d, %d", s, n)
	}
	if two.Film(5) != 50 || two.Film(6) != 0 || two.Film(7) != 0 {
		t.Errorf("films %v", two.films)
	}
}

func TestFind(t *testing.T) {
	eps := []Episode{{ID: 1, Ep: 1, Sort: 29}, {ID: 2, Ep: 2, Sort: 30}}
	for n, want := range map[int]int{1: 0, 2: 1, 29: 0, 30: 1, 3: -1} {
		if got := Find(eps, n); got != want {
			t.Errorf("%d: %d, want %d", n, got, want)
		}
	}
}

func gz(s string) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(s))
	_ = z.Close()
	return b.Bytes()
}
