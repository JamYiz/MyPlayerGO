package bangumi

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// The table of which Bangumi subject a TMDB film or season is, made of
// bangumi-data (https://github.com/bangumi-data/bangumi-data, CC BY 4.0) by
// gen. Seasons are cut differently: "209867 1 29" is a subject that begins
// with episode 29 of TMDB's first season.
//
//go:embed table.json.gz
var builtin []byte

//go:generate go run ./gen

// row is TMDB's ID, season and first episode (both 0 for a film), and the
// subject.
type row [4]int

// Table looks subjects up.
type Table struct {
	films map[int]int
	shows map[[2]int][]start // by show and season
}

type start struct{ ep, subject int }

var reTMDB = regexp.MustCompile(`^(?:movie/(\d+)|tv/(\d+)(?:/season/(\d+))?(?:/episode/(\d+))?)$`)

// Reduce takes the rows out of bangumi-data's data.json.
func Reduce(raw []byte) ([]byte, error) {
	var data struct {
		Items []struct {
			Sites []struct {
				Site string `json:"site"`
				ID   string `json:"id"`
			} `json:"sites"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	var rows []row
	for _, it := range data.Items {
		ids := map[string]string{}
		for _, s := range it.Sites {
			ids[s.Site] = s.ID
		}
		subject, _ := strconv.Atoi(ids["bangumi"])
		m := reTMDB.FindStringSubmatch(ids["tmdb"])
		if subject <= 0 || m == nil {
			continue
		}
		n := func(i, or int) int {
			if v, err := strconv.Atoi(m[i]); err == nil {
				return v
			}
			return or
		}
		if m[1] != "" {
			rows = append(rows, row{n(1, 0), 0, 0, subject})
		} else {
			rows = append(rows, row{n(2, 0), n(3, 1), n(4, 1), subject})
		}
	}
	if len(rows) < 5000 {
		return nil, fmt.Errorf("bangumi: only %d rows", len(rows))
	}
	js, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
	_, _ = z.Write(js)
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func readTable(gz []byte) (*Table, error) {
	z, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	var rows []row
	if err := json.NewDecoder(z).Decode(&rows); err != nil {
		return nil, err
	}
	t := &Table{films: map[int]int{}, shows: map[[2]int][]start{}}
	for _, r := range rows {
		if r[2] == 0 {
			if was, two := t.films[r[0]]; two && was != r[3] {
				t.films[r[0]] = -1 // two subjects: nobody knows which
			} else {
				t.films[r[0]] = r[3]
			}
			continue
		}
		k := [2]int{r[0], r[1]}
		t.shows[k] = append(t.shows[k], start{r[2], r[3]})
	}
	return t, nil
}

// Film is the subject of a TMDB film, 0 if it isn't known for certain.
func (t *Table) Film(id int) int { return max(t.films[id], 0) }

// Show is the subject that episode of a TMDB season belongs to and its number
// there. Whether the subject has as many is for the caller to see: a season
// may go on past what the table knows.
func (t *Table) Show(id, season, episode int) (subject, number int) {
	best := start{}
	for _, s := range t.shows[[2]int{id, season}] {
		switch {
		case s.ep > episode || s.ep < best.ep:
		case s.ep == best.ep && s.subject != best.subject:
			best.subject = 0 // two begin there: nobody knows which
		default:
			best = s
		}
	}
	if best.subject <= 0 {
		return 0, 0
	}
	return best.subject, episode - best.ep + 1
}

/* ---------- Kept up to date ---------- */

const tableFor = 7 * 24 * time.Hour

// Sources of bangumi-data's newest version.
var tableURLs = []string{"https://cdn.jsdelivr.net/npm/bangumi-data@0.3/dist/data.json", "https://unpkg.com/bangumi-data@0.3/dist/data.json"}

// Tables gives the newest table there is: the program's own, or a later one
// kept in Dir.
type Tables struct {
	Dir  string
	HTTP *http.Client

	mu    sync.Mutex
	t     *Table
	tried time.Time
}

func (ts *Tables) file() string { return filepath.Join(ts.Dir, "table.json.gz") }

func (ts *Tables) Get() *Table {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.t == nil {
		if b, err := os.ReadFile(ts.file()); err == nil {
			ts.t, _ = readTable(b)
		}
		if ts.t == nil {
			ts.t, _ = readTable(builtin)
		}
		if ts.t == nil {
			ts.t = &Table{}
		}
	}
	return ts.t
}

// Update fetches a newer table, at most once a week.
func (ts *Tables) Update(ctx context.Context) error {
	ts.mu.Lock()
	fi, err := os.Stat(ts.file())
	if err == nil && time.Since(fi.ModTime()) < tableFor || time.Since(ts.tried) < 12*time.Hour {
		ts.mu.Unlock()
		return nil
	}
	ts.tried = time.Now()
	ts.mu.Unlock()
	var last error
	for _, u := range tableURLs {
		b, err := ts.fetch(ctx, u)
		if err != nil {
			last = err
			continue
		}
		t, err := readTable(b)
		if err != nil {
			last = err
			continue
		}
		if err := os.MkdirAll(ts.Dir, 0o755); err != nil {
			return err
		}
		tmp := ts.file() + ".tmp"
		if err := os.WriteFile(tmp, b, 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, ts.file()); err != nil {
			return err
		}
		ts.mu.Lock()
		ts.t = t
		ts.mu.Unlock()
		return nil
	}
	return last
}

func (ts *Tables) fetch(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := ts.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &StatusError{resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("bangumi: an empty table")
	}
	return Reduce(raw)
}
