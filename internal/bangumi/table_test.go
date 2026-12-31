package bangumi

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	for n, want := range map[int]int{1: 0, 2: 1, 29: 0, 30: 1, 3: -1, 0: -1} {
		if got := Find(eps, n); got != want {
			t.Errorf("%d: %d, want %d", n, got, want)
		}
	}
	// Duplicate candidates or non-proper episodes must not be guessed.
	dup := []Episode{{ID: 1, Ep: 1, Sort: 1}, {ID: 2, Ep: 1, Sort: 1}}
	if got := Find(dup, 1); got != -1 {
		t.Errorf("dup ep: %d, want -1", got)
	}
	sp := []Episode{{ID: 1, Type: 1, Ep: 1, Sort: 1}}
	if got := Find(sp, 1); got != -1 {
		t.Errorf("special ep: %d, want -1", got)
	}
}

func TestNthStrict(t *testing.T) {
	// Season-local ep vs cumulative sort: Nth must respect ep when populated.
	eps := []Episode{{ID: 101, Ep: 1, Sort: 29}, {ID: 102, Ep: 2, Sort: 30}}
	if got := Nth(eps, 1); got != 0 {
		t.Errorf("ep 1: %d, want 0", got)
	}
	if got := Nth(eps, 29); got != -1 {
		t.Errorf("sort 29 should not match when ep is populated: %d", got)
	}
	// Missing numbering must not guess by slice index.
	unnumbered := []Episode{{ID: 201}, {ID: 202}}
	if got := Nth(unnumbered, 1); got != -1 {
		t.Errorf("unnumbered should not guess index: %d", got)
	}
	// Sort-only numbering (ep == 0) matches unique sort.
	sortOnly := []Episode{{ID: 301, Sort: 1}, {ID: 302, Sort: 2}}
	if got := Nth(sortOnly, 2); got != 1 {
		t.Errorf("sort-only ep 2: %d, want 1", got)
	}
	// Ambiguous duplicate ep must not guess.
	dup := []Episode{{ID: 401, Ep: 5, Sort: 5}, {ID: 402, Ep: 5, Sort: 5}}
	if got := Nth(dup, 5); got != -1 {
		t.Errorf("duplicate ep 5 should not guess: %d", got)
	}
	// Specials (Type != 0) are ignored.
	withSP := []Episode{{ID: 501, Type: 1, Ep: 1, Sort: 1}, {ID: 502, Type: 0, Ep: 1, Sort: 1}}
	if got := Nth(withSP, 1); got != 1 {
		t.Errorf("proper ep 1 alongside SP: %d, want 1", got)
	}
}

func TestEpisodeInfoPublicNoToken(t *testing.T) {
	var gotAuth, gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		fmt.Fprint(w, `{"id":487582,"subject_id":126512,"type":0,"ep":8,"sort":8,"airdate":"2013-12-15"}`)
	}))
	defer ts.Close()
	cl := &Client{HTTP: ts.Client(), API: ts.URL}
	info, err := cl.EpisodeInfo(context.Background(), 487582)
	if err != nil {
		t.Fatalf("EpisodeInfo: %v", err)
	}
	if gotPath != "/v0/episodes/487582" {
		t.Fatalf("path %q", gotPath)
	}
	if gotAuth != "" {
		t.Fatalf("public episode query must not send Authorization header, got %q", gotAuth)
	}
	if info.ID != 487582 || info.Subject != 126512 || info.Type != 0 || info.Ep != 8 || info.Sort != 8 {
		t.Fatalf("unexpected info: %+v", info)
	}
}

func gz(s string) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(s))
	_ = z.Close()
	return b.Bytes()
}
