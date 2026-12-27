package bangumi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func utc(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestAir(t *testing.T) {
	now := utc("2026-12-28 05:00")
	air := func(begin, rule, end string) Air {
		r, ok := airOf(1, begin, rule, end, now)
		if !ok {
			t.Fatalf("%s %s %s: left out", begin, rule, end)
		}
		return r.air()
	}
	const d = "2026-10-07T15:00:00.000Z"
	weekly := air(d, "R/"+d+"/P7D", "2026-12-30T15:00:00.000Z")
	if at, n, ok := weekly.From(utc("2026-12-28 00:00")); !ok || n != 13 || !at.Equal(utc("2026-12-30 15:00")) || weekly.Total() != 13 {
		t.Errorf("weekly: %v %d %v, %d in all", at, n, ok, weekly.Total())
	}
	if at, n, _ := weekly.From(utc("2026-12-30 15:00")); n != 13 || !at.Equal(utc("2026-12-30 15:00")) {
		t.Errorf("at its very time: %v %d", at, n)
	}
	if at, n, _ := weekly.From(utc("2026-01-01 00:00")); n != 1 || !at.Equal(utc("2026-10-07 15:00")) {
		t.Errorf("before it began: %v %d", at, n)
	}
	if _, n, _ := air(d, "R/"+d+"/P1D", "").From(utc("2026-10-09 15:01")); n != 4 {
		t.Errorf("daily: %d", n)
	}
	if at, n, ok := air(d, "R/"+d+"/P1M", "").From(utc("2026-12-01 00:00")); !ok || n != 3 || !at.Equal(utc("2026-12-07 15:00")) {
		t.Errorf("monthly: %v %d", at, n)
	}
	once := air(d, "R/"+d+"/P0D", "")
	if _, _, ok := once.From(utc("2026-10-08 00:00")); ok {
		t.Error("once, and again")
	}
	if a := air(d, "", ""); a.Every != NoRule || a.Counted() {
		t.Errorf("no rule: %+v", a)
	}
	if a := air("1999-10-20T10:00:00.000Z", "R/2005-01-16T10:00:00.000Z/P7D", ""); a.Counted() || a.Total() != 0 {
		t.Error("counted from a later time")
	}
	if _, ok := airOf(1, "2024-01-01T10:00:00.000Z", "", "2024-03-31T10:00:00.000Z", now); ok {
		t.Error("what ended long ago is kept")
	}
}

// A table kept by an earlier version has no times: the built-in ones stand
// in, and a new one is fetched though the old is not a week old.
func TestTableWithoutTimes(t *testing.T) {
	var items []string
	for i := 1; i <= 5000; i++ {
		items = append(items, fmt.Sprintf(`{"begin":"2026-10-07T15:00:00.000Z","broadcast":"R/2026-10-07T15:00:00.000Z/P7D","end":"","sites":[{"site":"bangumi","id":"%d"},{"site":"tmdb","id":"tv/%d/season/2/episode/3"}]}`, i, i+70000))
	}
	asked := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		fmt.Fprintf(w, `{"items":[%s]}`, strings.Join(items, ","))
	}))
	defer s.Close()
	was := tableURLs
	tableURLs = []string{s.URL}
	defer func() { tableURLs = was }()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "table.json.gz"), gz(`[[1,1,1,10]]`), 0o644); err != nil {
		t.Fatal(err)
	}
	ts := &Tables{Dir: dir, HTTP: http.DefaultClient}
	if s, _ := ts.Get().Show(1, 1, 1); s != 10 || len(ts.Get().air) < 300 {
		t.Fatalf("subject %d, %d times", s, len(ts.Get().air))
	}
	for range 2 {
		if err := ts.Update(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	r, ok := ts.Get().Of(7)
	a, _ := ts.Get().Air(7)
	if asked != 1 || !ok || r != (Ref{ID: 70007, Season: 2, Episode: 3}) || a.Every != 7 {
		t.Fatalf("asked %d times, %+v, %+v", asked, r, a)
	}
	// The next start takes the kept one, and asks no more this week.
	again := &Tables{Dir: dir, HTTP: http.DefaultClient}
	if err := again.Update(context.Background()); err != nil || asked != 1 || len(again.Get().air) != 5000 {
		t.Fatalf("%v, asked %d times", err, asked)
	}
}
