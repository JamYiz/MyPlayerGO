package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

func TestResolveLocalStrmAndSideSubtitles(t *testing.T) {
	a := newTestAPI(t)
	dir := t.TempDir()
	strmPath := filepath.Join(dir, "Interstellar.2014.strm")
	subPath := filepath.Join(dir, "Interstellar.2014.zh.srt")
	otherSub := filepath.Join(dir, "Other.zh.srt")
	if err := os.WriteFile(strmPath, []byte("\ufeffhttps://cdn.example.com/d/电影/Interstellar 2014.mkv|User-Agent=MyAgent&Referer=https://ref.example/\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nHi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherSub, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	req, err := a.resolveStrm(mpv.PlayRequest{Path: strmPath, ServerID: "local"})
	if err != nil {
		t.Fatalf("resolveStrm failed: %v", err)
	}
	wantURL := "https://cdn.example.com/d/%E7%94%B5%E5%BD%B1/Interstellar%202014.mkv"
	if req.Path != wantURL {
		t.Fatalf("Path = %q, want %q", req.Path, wantURL)
	}
	if req.DisplayPath != strmPath {
		t.Fatalf("DisplayPath = %q, want %q", req.DisplayPath, strmPath)
	}
	if req.UserAgent != "MyAgent" || req.Referrer != "https://ref.example/" {
		t.Fatalf("headers: ua=%q ref=%q", req.UserAgent, req.Referrer)
	}

	subs := a.sideSubtitles(req)
	if len(subs) != 1 || subs[0] != subPath {
		t.Fatalf("sideSubtitles = %v, want [%s]", subs, subPath)
	}
}

func TestResolveLocalStrmRelativeAndLoop(t *testing.T) {
	a := newTestAPI(t)
	dir := t.TempDir()
	video := filepath.Join(dir, "clip.mkv")
	if err := os.WriteFile(video, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	strm := filepath.Join(dir, "clip.strm")
	if err := os.WriteFile(strm, []byte("clip.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	req, err := a.resolveStrm(mpv.PlayRequest{Path: strm, ServerID: "local"})
	if err != nil || req.Path != video || req.DisplayPath != strm {
		t.Fatalf("relative target: req=%+v err=%v", req, err)
	}

	missing := filepath.Join(dir, "missing.strm")
	if err := os.WriteFile(missing, []byte("does-not-exist.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.resolveStrm(mpv.PlayRequest{Path: missing, ServerID: "local"}); err == nil {
		t.Fatal("expected error for missing local target")
	}

	loop := filepath.Join(dir, "loop.strm")
	if err := os.WriteFile(loop, []byte("loop.strm\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.resolveStrm(mpv.PlayRequest{Path: loop, ServerID: "local"}); err == nil {
		t.Fatal("expected error for cyclic .strm")
	}
}

func TestResolveGatewayStrmAndSecurity(t *testing.T) {
	a := newTestAPI(t)
	body := "https://stream.example.com/live/film.mkv?token=123\n"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, body)
	}))
	defer ts.Close()
	a.gateway = &vfs.Gateway{BaseURL: ts.URL}

	gwURL := ts.URL + "/stream/smb/s1?path=VR%2Fclip.strm"
	req, err := a.resolveStrm(mpv.PlayRequest{Path: gwURL, DisplayPath: "smb://nas/share/VR/clip.strm", ServerID: "s1"})
	if err != nil {
		t.Fatalf("gateway strm failed: %v", err)
	}
	if req.Path != "https://stream.example.com/live/film.mkv?token=123" || req.DisplayPath != "smb://nas/share/VR/clip.strm" {
		t.Fatalf("unexpected resolved req: %+v", req)
	}

	// Remote .strm pointing to a local file must be rejected.
	body = "file:///C:/Windows/win.ini\n"
	if _, err := a.resolveStrm(mpv.PlayRequest{Path: gwURL, DisplayPath: "smb://nas/share/VR/clip.strm", ServerID: "s1"}); err == nil {
		t.Fatal("remote strm targeting file:// must fail")
	}
}

func TestStrmSkipsBackgroundProbes(t *testing.T) {
	a := newTestAPI(t)
	a.gateway = &vfs.Gateway{BaseURL: "http://127.0.0.1:9"}
	_ = a.store.Update(func(st *store.State) {
		st.Settings.FrameThumbs = "on"
		st.Settings.HoverPreview = "all"
	})
	p := filepath.Join(t.TempDir(), "movie.strm")
	if a.frameThumbAllowed("local", p) {
		t.Error("frameThumbAllowed should be false for .strm")
	}
	if a.clipAllowed("local", p) {
		t.Error("clipAllowed should be false for .strm")
	}
	if a.frameThumbURL("local", p) != "" {
		t.Error("frameThumbURL should be empty for .strm")
	}
	if f, ok := a.sniffFile("local", p); !ok || f.Known {
		t.Errorf("sniffFile should skip .strm cleanly: f=%+v ok=%v", f, ok)
	}
}
