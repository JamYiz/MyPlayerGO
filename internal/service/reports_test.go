package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// A report that waited for its turn tells what holds by then: not "playing"
// after a pause, and nothing after the end or once another film is on.
func TestReportWaited(t *testing.T) {
	got := make(chan string, 9)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Users/AuthenticateByName" {
			_, _ = w.Write([]byte(`{"AccessToken":"t","User":{"Id":"u"}}`))
			return
		}
		var b struct{ IsPaused bool }
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b.IsPaused {
			got <- r.URL.Path + " paused"
			return
		}
		got <- r.URL.Path
	}))
	defer s.Close()
	srv := vfs.NormalizeServer(store.MountServer{ID: "s", Protocol: "Jellyfin", Address: s.URL, Username: "u", Password: "p"})
	const progress = "/Sessions/Playing/Progress"
	for name, c := range map[string]struct {
		stopped bool
		then    func(*playTold)
		want    string
	}{
		"plays on":           {false, func(*playTold) {}, progress},
		"paused":             {false, func(p *playTold) { p.paused = true }, progress + " paused"},
		"ended":              {false, func(p *playTold) { p.over = true }, ""},
		"another film":       {false, func(p *playTold) { p.path = "b" }, ""},
		"stop, another film": {true, func(p *playTold) { p.path, p.over = "b", false }, "/Sessions/Playing/Stopped"},
	} {
		a := &AppAPI{}
		ps := a.playerShell()
		ps.told.path = "a"
		ps.told.sending.Lock()
		a.reportPosition(srv, "1", 5, c.stopped)
		ps.mu.Lock()
		c.then(&ps.told)
		ps.mu.Unlock()
		ps.told.sending.Unlock()
		wait := 5 * time.Second
		if c.want == "" {
			wait = 300 * time.Millisecond
		}
		told := ""
		select {
		case told = <-got:
		case <-time.After(wait):
		}
		if told != c.want {
			t.Errorf("%s: told %q, want %q", name, told, c.want)
		}
	}
}
