package vfs

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

// Servers that refuse a part of writing beside and moving still get the
// file, nothing stays beside it, and a real refusal is said as it is.
func TestDavStorePutRefusals(t *testing.T) {
	dot := func(p string) bool { return strings.HasPrefix(path.Base(p), ".") }
	for name, c := range map[string]struct {
		refuse func(method, p string, there bool) int // of the file written to
		fails  bool
	}{
		"does it all":                {func(string, string, bool) int { return 0 }, false},
		"500 for a move onto a file": {func(m, _ string, there bool) int { return map[bool]int{true: 500}[m == "MOVE" && there] }, false},
		"500 for any move":           {func(m, _ string, _ bool) int { return map[bool]int{true: 500}[m == "MOVE"] }, false},
		"no move":                    {func(m, _ string, _ bool) int { return map[bool]int{true: 405}[m == "MOVE"] }, false},
		"no names with a dot":        {func(m, p string, _ bool) int { return map[bool]int{true: 500}[m == "PUT" && dot(p)] }, false},
		"nothing onto a file": {func(m, p string, there bool) int {
			return map[bool]int{true: 500}[(m == "PUT" || m == "MOVE") && !dot(p) && there]
		}, false},
		"no moves, nothing onto a file": {func(m, p string, there bool) int {
			return map[bool]int{true: 500}[m == "MOVE" || m == "PUT" && !dot(p) && there]
		}, false},
		"half of it the first time": {func(m, _ string, _ bool) int { return map[bool]int{true: 500}[m == "MOVE"] }, false},
		"read only":                 {func(m, _ string, _ bool) int { return map[bool]int{true: 403}[m != "GET"] }, true},
		"full":                      {func(m, _ string, _ bool) int { return map[bool]int{true: 507}[m == "PUT"] }, true},
	} {
		var mu sync.Mutex
		files := map[string]string{"/dav/sync/a.json": "old"}
		half := strings.HasPrefix(name, "half")
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			to := r.URL.Path
			if r.Method == "MOVE" {
				u, _ := url.Parse(r.Header.Get("Destination"))
				to = u.Path
			}
			_, there := files[to]
			if code := c.refuse(r.Method, to, there); code != 0 {
				w.WriteHeader(code)
				return
			}
			switch r.Method {
			case "GET":
				if !there {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = io.WriteString(w, files[to])
				return
			case "PUT":
				b, _ := io.ReadAll(r.Body)
				if half && !dot(to) {
					half, b = false, b[:1]
				}
				files[to] = string(b)
			case "MOVE":
				files[to] = files[r.URL.Path]
				delete(files, r.URL.Path)
			case "DELETE":
				delete(files, to)
			}
			w.WriteHeader(http.StatusCreated)
		}))
		srv := NormalizeServer(store.MountServer{ID: "s", Protocol: "WebDAV", Address: s.URL + "/dav"})
		err := davStorePut(srv, "/sync/a.json", []byte("new"))
		s.Close()
		want := map[bool]string{false: "new", true: "old"}[c.fails]
		if (err != nil) != c.fails || files["/dav/sync/a.json"] != want || len(files) != 1 {
			t.Errorf("%s: %v, %v", name, err, files)
		}
	}
}
