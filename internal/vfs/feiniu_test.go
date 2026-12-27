package vfs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

// A stand-in for the server of 飞牛影视, with the shapes fntv-electron and
// FlyNarwhal parse: a library of films, one of shows (a show with a season of
// two episodes), one of live channels.
type fakeFeiniu struct {
	*httptest.Server
	t *testing.T

	mu       sync.Mutex
	calls    []string // "<method> <path>?<query> <body>"
	logins   int
	token    string
	said     string // how a refused token is told: "" HTTP 401, else a message
	badSigns int    // so many signs are taken as wrong
	watched  map[string]bool
	favorite map[string]bool
	ts       map[string]int
	images   map[string]int
	cloud    string // where the cloud drive's file lies
}

const fnFilm = "the film's own bytes, from the first to the last"

func (f *fakeFeiniu) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *fakeFeiniu) called(part ...string) int {
	n := 0
	for _, c := range f.log() {
		if !slices.ContainsFunc(part, func(p string) bool { return !strings.Contains(c, p) }) {
			n++
		}
	}
	return n
}

func (f *fakeFeiniu) expire(said string) {
	f.mu.Lock()
	f.token, f.said = "gone", said
	f.mu.Unlock()
}

// signed checks the request's sign the way the web page makes it.
func (f *fakeFeiniu) signed(r *http.Request, body []byte) bool {
	v, _ := url.ParseQuery(r.Header.Get("Authx"))
	payload := string(body)
	if r.Method == http.MethodGet {
		var ps []string
		for k := range r.URL.Query() {
			ps = append(ps, k+"="+r.URL.Query().Get(k))
		}
		slices.Sort(ps)
		payload = strings.Join(ps, "&")
	}
	want := fnMD5("NDzZTVxnRKP8Z0jXg1VAMonaG8akvh_" + r.URL.Path + "_" + v.Get("nonce") + "_" + v.Get("timestamp") + "_" + fnMD5(payload) + "_16CCEB3D-AB42-077D-36A1-F355324E4237")
	return len(v.Get("nonce")) == 6 && v.Get("sign") == want
}

type obj = map[string]any

func (f *fakeFeiniu) items() map[string]obj {
	n := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	mark := func(m obj) obj {
		id := m["guid"].(string)
		m["watched"], m["is_watched"], m["is_favorite"], m["ts"] = n(f.watched[id]), n(f.watched[id]), n(f.favorite[id]), f.ts[id]
		return m
	}
	ep := func(i int) obj {
		return mark(obj{"guid": fmt.Sprintf("ep%d", i), "type": "Episode", "title": fmt.Sprintf("Part %d", i), "tv_title": "Severance", "parent_guid": "season1", "parent_title": "Season 1",
			"season_number": 1, "episode_number": i, "poster": fmt.Sprintf("/still/ep%d.webp", i), "duration": 3000, "runtime": 50, "file_name": fmt.Sprintf("Severance.S01E0%d.mkv", i),
			"air_date": "2022-02-18", "vote_average": "8.1", "imdb_id": fmt.Sprintf("tt90000%d", i), "media_stream": obj{"resolutions": []string{"4k"}, "audio_type": "EAC3", "color_range_type": []string{"DolbyVision"}}})
	}
	return map[string]obj{
		"film1": mark(obj{"guid": "film1", "type": "Movie", "title": "Arrival", "original_title": "Arrival (Story)", "overview": " A linguist. ", "poster": "/ab/film1.webp", "posters": "/ab/film1.webp",
			"backdrops": "/ab/back1.webp", "logos": "/ab/logo1.png", "release_date": "2016-11-11", "vote_average": "8.2", "duration": 6960, "runtime": 116, "imdb_id": "tt2543164", "trim_id": "x1",
			"genres": []int{878}, "content_ratings": "PG-13", "ancestor_guid": "lib1", "media_stream": obj{"resolutions": nil, "audio_type": nil, "color_range_type": nil}}),
		"film2": mark(obj{"guid": "film2", "type": "Movie", "title": "Cloudy", "release_date": "2009", "poster": "/ab/film2.webp", "vote_average": "0", "runtime": 90, "genres": []string{"喜剧"}, "ancestor_guid": "lib1", "media_stream": "unknown"}),
		"tv1": mark(obj{"guid": "tv1", "type": "TV", "title": "Severance", "posters": "/ab/tv1.webp", "poster": "/ab/tv1.webp", "backdrops": "/ab/tvback.webp", "logos": "/ab/tvlogo.png", "first_air_date": "2022-02-18",
			"last_air_date": "2025-03-21", "status": "Returning Series", "local_number_of_seasons": 1, "local_number_of_episodes": 2, "imdb_id": "tt11280740", "genres": []int{18}, "ancestor_guid": "lib2"}),
		"season1": mark(obj{"guid": "season1", "type": "Season", "title": "Season 1", "tv_title": "Severance", "parent_guid": "tv1", "season_number": 1, "local_number_of_episodes": 2, "posters": "/ab/s1.webp"}),
		"ep1":     ep(1), "ep2": ep(2),
	}
}

func newFakeFeiniu(t *testing.T) *fakeFeiniu {
	t.Helper()
	f := &fakeFeiniu{t: t, watched: map[string]bool{"ep1": true}, favorite: map[string]bool{"film1": true}, ts: map[string]int{"film1": 1200}, images: map[string]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeFeiniu) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+string(body))
	answer := func(code int, msg string, data any) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(obj{"code": code, "msg": msg, "data": data})
	}
	p, isAPI := strings.CutPrefix(r.URL.Path, "/v/api/v1")
	if !isAPI {
		http.NotFound(w, r)
		return
	}
	files := strings.HasPrefix(p, "/sys/img/") || strings.HasPrefix(p, "/media/range/")
	if !files {
		if f.badSigns > 0 || !f.signed(r, body) {
			f.badSigns--
			answer(5000, "invalid sign", nil)
			return
		}
	}
	var in obj
	_ = json.Unmarshal(body, &in)
	if (r.Method == http.MethodPost || r.Method == http.MethodPut) && in["nonce"] == nil {
		f.t.Errorf("%s %s without a nonce", r.Method, p)
	}
	str := func(k string) string { s, _ := in[k].(string); return s }
	switch p {
	case "/sys/config":
		answer(0, "", obj{"nas_oauth": obj{"app_id": "a", "url": "u"}})
		return
	case "/login":
		f.logins++
		if str("username") != "me" || str("password") != "pass" {
			time.Sleep(150 * time.Millisecond) // others come meanwhile
			answer(-15, "username or password error", nil)
			return
		}
		f.token = "tok-" + strconv.Itoa(f.logins)
		answer(0, "", obj{"token": f.token})
		return
	}
	if r.Header.Get("Authorization") != f.token || f.token == "" {
		if f.said != "" {
			answer(-2, f.said, nil)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	all := f.items()
	list := func(ids ...string) []obj {
		out := []obj{}
		for _, id := range ids {
			out = append(out, all[id])
		}
		return out
	}
	seg := strings.Split(strings.Trim(p, "/"), "/")
	last := seg[len(seg)-1]
	switch {
	case p == "/user/info":
		answer(0, "", obj{"guid": "u1", "username": "me", "is_admin": 1})
	case p == "/mediadb/list":
		answer(0, "", []obj{
			{"guid": "lib1", "title": "Films", "category": "Movie", "posters": []string{"/ab/lib1.webp"}, "poster_type": 0},
			{"guid": "lib2", "title": "Shows", "category": "TV", "posters": nil, "poster": "/ab/lib2.webp"},
			{"guid": "live", "title": "Channels", "category": "IPTV", "posters": []string{}},
		})
	case p == "/mediadb/sum":
		answer(0, "", obj{"total": 3, "movie": 2, "tv": 1, "favorite": 1})
	case p == "/play/list":
		answer(0, "", list("film1", "ep2"))
	case p == "/item/list", p == "/favorite/list":
		tags, _ := in["tags"].(obj)
		types, _ := tags["type"].([]any)
		var out []obj
		for _, it := range list("film1", "film2", "tv1") {
			id := it["guid"].(string)
			if len(types) > 0 && !slices.Contains(types, it["type"]) || in["ancestor_guid"] != nil && it["ancestor_guid"] != in["ancestor_guid"] ||
				p == "/favorite/list" && !f.favorite[id] || tags["watched"] == "1" && !f.watched[id] || tags["watched"] == "0" && f.watched[id] ||
				tags["genres"] == float64(878) && id != "film1" {
				continue
			}
			out = append(out, it)
		}
		total, size, page := len(out), int(in["page_size"].(float64)), int(in["page"].(float64))
		from := min((page-1)*size, total)
		answer(0, "", obj{"mdb_name": "x", "total": total, "list": out[from:min(total, from+size)], "jump_list": nil})
	case p == "/search/list":
		if r.URL.Query().Get("q") != "到来 a" {
			answer(0, "", nil)
			return
		}
		answer(0, "", append(list("film1", "tv1"), obj{"guid": "p1", "title": "Amy", "type": "Person"}))
	case p == "/tag/list":
		answer(0, "", obj{"genres": []int{878, 18, 99999}, "decades": []string{"2020"}})
	case p == "/tag/genres":
		if r.URL.Query().Get("lan") == "en-US" {
			answer(0, "", []obj{{"id": 878, "value": "Science Fiction"}, {"id": 18, "value": "Drama"}})
			return
		}
		answer(0, "", []obj{{"id": 878, "value": "科幻"}, {"id": 18, "value": "剧情"}})
	case strings.HasPrefix(p, "/item/") && len(seg) == 2 && (last == "watched" || last == "favorite"):
		marks, on := f.watched, http.MethodPost
		if last == "favorite" {
			marks, on = f.favorite, http.MethodPut
		}
		switch r.Method {
		case on:
			marks[str("item_guid")] = true
		case http.MethodDelete:
			delete(marks, str("item_guid"))
		default:
			answer(-1, "method", nil)
			return
		}
		answer(0, "", true)
	case strings.HasPrefix(p, "/item/"):
		if it := all[last]; it != nil {
			answer(0, "", it)
			return
		}
		answer(-6, "no record", nil)
	case strings.HasPrefix(p, "/season/list/"):
		answer(0, "", list("season1"))
	case strings.HasPrefix(p, "/episode/list/"):
		answer(0, "", list("ep2", "ep1"))
	case strings.HasPrefix(p, "/person/list/"):
		// A show's are with its season.
		if last != "film1" && last != "season1" {
			answer(0, "", obj{"list": []obj{}, "total": 0})
			return
		}
		answer(0, "", obj{"total": 3, "list": []obj{
			{"person_guid": "p2", "name": "Denis", "job": "Director", "order": 0},
			{"person_guid": "p1", "name": "Amy", "role": "Louise", "job": "Actor", "order": 0, "profile_path": "/pp/amy.webp"},
			{"person_guid": "p3", "name": "Eric", "job": "Screenplay", "order": 0},
		}})
	case p == "/person/item/list":
		if str("job") == "Actor" {
			answer(0, "", obj{"total": 1, "list": list("film1")})
			return
		}
		answer(0, "", obj{"total": 0, "list": nil})
	case p == "/person/p1":
		answer(0, "", obj{"guid": "p1", "name": "Amy", "biography": "An actor.", "profile": "/pp/amy.webp", "imdb_id": "nm0010736"})
	case p == "/play/info":
		id := str("item_guid")
		if id == "tv1" {
			id = "ep2"
		}
		it := all[id]
		if it == nil {
			answer(-6, "no record", nil)
			return
		}
		media := str("media_guid")
		if media == "" {
			media = map[string]string{"film1": "m1b", "film2": "cloud1"}[id]
			if media == "" {
				media = "m-" + id
			}
		}
		answer(0, "", obj{"guid": id, "type": it["type"], "parent_guid": it["parent_guid"], "grand_guid": "", "media_guid": media, "video_guid": "v-" + media, "audio_guid": "a-" + media, "subtitle_guid": "",
			"ts": f.ts[id], "item": it, "play_config": obj{"skip_opening": 90, "skip_ending": 60}})
	case strings.HasPrefix(p, "/stream/list/"):
		answer(0, "", obj{
			"files": []obj{{"guid": "m1a", "path": "/vol1/films/Arrival.1080p.mkv", "size": 1000, "can_play": 1}, {"guid": "m1b", "path": "/vol1/films/Arrival.iso", "file_name": "Arrival.iso", "size": 6960000}},
			"video_streams": []obj{
				{"media_guid": "m1a", "guid": "v1", "codec_name": "h264", "width": 1920, "height": 1080, "color_range_type": "SDR", "level": "41", "avg_frame_rate": "24000/1001", "duration": 6960},
				{"media_guid": "m1b", "guid": "v2", "codec_name": "hevc", "width": 3840, "height": 2160, "color_range_type": "DolbyVision", "dv_profile": 7, "level": 153, "duration": 6960}},
			"audio_streams": []obj{{"media_guid": "m1b", "guid": "a2", "codec_name": "truehd", "channels": 8, "language": "eng", "sample_rate": "48000", "is_default": 1, "index": 1}},
			"subtitle_streams": []obj{
				{"media_guid": "m1b", "guid": "sub1", "is_external": 1, "format": "ass", "title": "简体", "language": "chi"},
				{"media_guid": "m1b", "guid": "sub2", "is_external": 0, "codec_name": "hdmv_pgs_subtitle", "index": 3},
				{"media_guid": "m1a", "guid": "sub3", "is_external": 1, "format": "srt"}},
		})
	case p == "/stream":
		answer(0, "", obj{"cloud_storage_info": obj{"cloud_storage_type": 3}, "header": obj{"Cookie": []string{"drive=1"}}, "direct_link_qualities": []obj{
			{"url": f.cloud + "/list.m3u8", "is_m3u8": true}, {"url": f.cloud + "/file", "is_m3u8": false, "expired_at": 7201}}})
	case p == "/play/record":
		f.ts[str("item_guid")] = int(in["ts"].(float64))
		answer(0, "", nil)
	case p == "/subtitle/dl/sub1":
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("[Script Info]"))
	case strings.HasPrefix(p, "/sys/img/"):
		f.images[p]++
		if f.images[p] == 1 && strings.Contains(p, "cold") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write([]byte("img:" + strings.TrimPrefix(p, "/sys/img") + ":" + r.URL.Query().Get("w")))
	case strings.HasPrefix(p, "/media/range/"):
		if last == "cloud1" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":-1,"msg":"unsupported"}`))
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Unix(1700000000, 0), strings.NewReader(fnFilm))
	default:
		http.NotFound(w, r)
	}
}

func fnTestServer(raw string) store.MountServer {
	u, _ := url.Parse(raw)
	port, _ := strconv.Atoi(u.Port())
	return store.MountServer{ID: "fn", Name: "NAS", Protocol: Feiniu, Scheme: u.Scheme, Host: u.Hostname(), Port: port, Path: "/v", Username: "me", Password: "pass"}
}

func fnGateway(t *testing.T, srv store.MountServer) *Gateway {
	t.Helper()
	st := store.NewManager(t.TempDir())
	_ = st.Update(func(s *store.State) { s.Servers = []store.MountServer{srv} })
	gw, err := StartGateway(st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Close)
	return gw
}

func TestFeiniuSignIn(t *testing.T) {
	f := newFakeFeiniu(t)
	srv := fnTestServer(f.URL)
	if r := TestServer(srv); !r.OK || !strings.Contains(r.Message, Feiniu) {
		t.Fatalf("sign-in: %+v", r)
	}
	bad := srv
	bad.Password = "wrong"
	if r := TestServer(bad); r.OK || !strings.Contains(r.Message, httpStatusWords(401, "").Message) {
		t.Fatalf("wrong password: %+v", r)
	}
	// Requests at the same time share one sign-in, and its failure.
	before := f.called("/login")
	fnSessions.Delete(mbKey(bad))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _, _ = MediaServerUser(bad, "") })
	}
	wg.Wait()
	if n := f.called("/login") - before; n != 1 {
		t.Fatalf("%d sign-ins", n)
	}
	open := srv
	open.Username, open.Password = "", ""
	if r := TestServer(open); !r.OK {
		t.Fatalf("without a login: %+v", r)
	}
	if _, err := MediaServerHome(open, ""); err == nil {
		t.Fatal("home without a login")
	}
	// Another web page at the address, or the access code's.
	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html></html>"))
	}))
	defer html.Close()
	if r := TestServer(fnTestServer(html.URL)); r.OK || !strings.Contains(r.Detail, "200") {
		t.Fatalf("a web page: %+v", r)
	}
}

func TestFeiniuSessionAndSign(t *testing.T) {
	f := newFakeFeiniu(t)
	srv := fnTestServer(f.URL)
	for i, said := range []string{"", "token expired"} {
		if _, err := MediaServerCounts(srv); err != nil {
			t.Fatal(err)
		}
		f.expire(said)
		if c, err := MediaServerCounts(srv); err != nil || c.Movies != 2 || c.Series != 1 {
			t.Fatalf("after the token was gone (%q): %+v %v", said, c, err)
		}
		if f.logins != i+2 {
			t.Fatalf("%d sign-ins", f.logins)
		}
	}
	f.badSigns = 2
	if _, err := MediaServerCounts(srv); err != nil {
		t.Fatalf("signs taken as wrong twice: %v", err)
	}
	f.badSigns = 99
	if _, err := MediaServerCounts(srv); err == nil {
		t.Fatal("a sign never taken")
	}
}

// A NAS that sends plain HTTP on to HTTPS: the request arrives with its body
// and token; to another host it doesn't go.
func TestFeiniuMoved(t *testing.T) {
	f := newFakeFeiniu(t)
	to := f.URL
	door := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to+r.URL.RequestURI(), http.StatusMovedPermanently)
	}))
	defer door.Close()
	if c, err := MediaServerCounts(fnTestServer(door.URL)); err != nil || c.Movies != 2 {
		t.Fatalf("sent on: %+v %v", c, err)
	}
	n := len(f.log())
	to = strings.Replace(f.URL, "127.0.0.1", "localhost", 1)
	srv := fnTestServer(door.URL)
	srv.ID = "other"
	if _, err := MediaServerCounts(srv); err == nil || len(f.log()) != n {
		t.Fatalf("followed to another host: %v", err)
	}
}

func TestFeiniuPages(t *testing.T) {
	f := newFakeFeiniu(t)
	srv := fnTestServer(f.URL)
	h, err := MediaServerHome(srv, "http://gw")
	if err != nil {
		t.Fatal(err)
	}
	if h.Product != Feiniu || h.User.Name != "me" || !h.User.IsAdmin || len(h.Views) != 2 || h.Views[0].CollectionType != "movies" || h.Views[0].ItemCount != 2 || h.Views[1].CollectionType != "tvshows" {
		t.Fatalf("home: %+v", h)
	}
	if len(h.Resume) != 1 || h.Resume[0].PositionSec != 1200 || h.Resume[0].BackdropURL == "" || len(h.NextUp) != 1 {
		t.Fatalf("continue: %+v %+v", h.Resume, h.NextUp)
	}
	if e := h.NextUp[0]; e.ID != "ep2" || e.SeriesID != "tv1" || e.SeasonID != "season1" || e.EpisodeLabel != "S01E02" || !strings.Contains(e.PosterURL, "tv1.webp") || !strings.Contains(e.ThumbURL, "ep2.webp") || e.LogoURL == "" {
		t.Fatalf("next up: %+v", e)
	}
	if len(h.Latest) != 2 || len(h.Favorites) != 1 || !h.Favorites[0].Favorite || len(h.Featured) != 2 {
		t.Fatalf("rows: %d %+v %+v", len(h.Latest), h.Favorites, h.Featured)
	}
	raw, _ := json.Marshal(h)
	if bytes.Contains(raw, []byte("tok-")) {
		t.Fatal("the token is in the page")
	}
	film := h.Resume[0].Media
	if film == nil || film.StreamURL != f.URL+"/v/api/v1/media/range/default?item=film1" || film.ID != "fn-film1" || film.RemoteID != "film1" || film.Container != "FILE" || film.VideoCodec != "" {
		t.Fatalf("film: %+v", film)
	}
	if e := h.NextUp[0].Media; e.Resolution != "4K" || e.HdrFormat != "DV" || e.AudioCodec != "EAC3" || e.Container != "MKV" || e.OriginalTitle != "Severance" {
		t.Fatalf("episode: %+v", e)
	}

	ids := func(q MSQuery) string {
		t.Helper()
		p, err := MediaServerItems(srv, "http://gw", q)
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		out := []string{}
		for _, it := range p.Items {
			out = append(out, it.ID)
		}
		return strings.Join(out, " ") + " /" + strconv.Itoa(p.Total)
	}
	both := []string{"Movie", "Series"}
	for want, q := range map[string]MSQuery{
		"film1 film2 /2":     {ParentID: "lib1", Types: []string{"Movie"}, SortBy: "rating", SortOrder: "desc"},
		"film2 /2":           {ParentID: "lib1", Types: []string{"Movie"}, Start: 1, Limit: 120},
		"film1 film2 tv1 /3": {Types: both, Recursive: true},
		"film1 /1":           {Types: both, Genres: []string{"Science Fiction"}},
		"film1 tv1 /2":       {Types: both, Search: "到来 a"},
		"tv1 /1":             {ParentID: "lib2", Types: []string{"Series"}, Search: "到来 a"},
		"film2 /1":           {Types: both, Years: []int{2009}},
		"season1 /1":         {ParentID: "tv1"},
		" /0":                {Types: both, Genres: []string{"Western"}},
	} {
		if got := ids(q); got != want {
			t.Errorf("%+v: %q, want %q", q, got, want)
		}
	}
	if f.called("/item/list", `"sort_column":"vote_average"`, `"sort_type":"DESC"`, `"ancestor_guid":"lib1"`) == 0 {
		t.Errorf("the order wasn't asked for: %v", f.log())
	}
	if got := ids(MSQuery{Types: both, PersonIDs: []string{"p1"}}); got != "film1 /1" {
		t.Errorf("works: %q", got)
	}
	if got := ids(MSQuery{Filters: []string{"resumable"}}); got != "film1 /1" {
		t.Errorf("resumable: %q", got)
	}
	if g, err := MediaServerGenres(srv, "lib1"); err != nil || len(g) != 2 {
		t.Errorf("genres: %v %v", g, err)
	}
	if _, err := MediaServerGenres(srv, "folder1"); err != nil || f.called("/tag/list", "parent_guid=folder1") != 1 {
		t.Errorf("genres of a folder: %v", err)
	}

	// Marks.
	for _, step := range []error{MediaServerSetFavorite(srv, "film1", false), MediaServerSetFavorite(srv, "tv1", true), MediaServerSetPlayed(srv, "film2", true), MediaServerSetPlayed(srv, "ep1", false)} {
		if step != nil {
			t.Fatal(step)
		}
	}
	if got := ids(MSQuery{Filters: []string{"favorite"}, Types: both}); got != "tv1 /1" {
		t.Errorf("favourites: %q", got)
	}
	if got := ids(MSQuery{Filters: []string{"played"}, Types: both}); got != "film2 /1" {
		t.Errorf("watched: %q", got)
	}
	if f.watched["ep1"] {
		t.Error("ep1 is still watched")
	}

	// Shows.
	eps, err := MediaServerEpisodes(srv, "http://gw", "tv1", "")
	if err != nil || len(eps) != 2 || eps[0].ID != "ep1" || eps[1].SeriesID != "tv1" {
		t.Fatalf("episodes: %+v %v", eps, err)
	}
	if n, err := MediaServerNextUp(srv, "http://gw", "tv1"); err != nil || n == nil || n.ID != "ep2" || n.SeriesID != "tv1" {
		t.Fatalf("next: %+v %v", n, err)
	}
	if it, err := MediaServerItem(srv, "http://gw", "ep2"); err != nil || it.SeriesID != "tv1" || it.SeasonID != "season1" || it.Media == nil {
		t.Fatalf("item: %+v %v", it, err)
	}
	if _, err := MediaServerItem(srv, "http://gw", "nothing"); !IsNotFound(err) {
		t.Fatalf("missing item: %v", err)
	}

	// Folders and the home page's libraries.
	l, err := ListDir(srv, "http://gw", "/")
	if err != nil || len(l.Entries) != 2 || l.Entries[1].Path != "/lib2" {
		t.Fatalf("root: %+v %v", l, err)
	}
	if l, err = ListDir(srv, "http://gw", "/lib2/tv1/season1"); err != nil || len(l.Entries) != 2 || l.Entries[0].Media == nil || l.Crumbs[1].Name != "Shows" || l.Crumbs[2].Name != "Severance" {
		t.Fatalf("season: %+v %v", l, err)
	}
	home := srv
	home.LibraryPaths = []string{"/lib1", "/lib2"}
	if items, err := Scan(home, "http://gw", 200); err != nil || len(items) != 4 || items[0].Library != "Films" || items[3].LibraryPath != "/lib2" {
		t.Fatalf("scan: %+v %v", items, err)
	}
}

func TestFeiniuDetail(t *testing.T) {
	f := newFakeFeiniu(t)
	srv := fnTestServer(f.URL)
	d, err := MediaServerDetail(srv, "http://gw", "film1")
	if err != nil {
		t.Fatal(err)
	}
	if d.Type != "Movie" || d.Overview != "A linguist." || d.Year != 2016 || d.Rating != 8.2 || d.PositionSec != 1200 || d.OfficialRate != "PG-13" || len(d.Genres) != 1 || d.LogoURL == "" {
		t.Fatalf("detail: %+v", d)
	}
	if len(d.People) != 3 || d.People[0].Name != "Amy" || d.People[0].ID != "p1" || d.People[1].Type != "Director" || d.People[2].Type != "Writer" {
		t.Fatalf("people: %+v", d.People)
	}
	if len(d.ExternalLinks) != 1 || !strings.Contains(d.ExternalLinks[0].URL, "tt2543164") {
		t.Fatalf("links: %+v", d.ExternalLinks)
	}
	// The version the server plays comes first, a disc as the film in it.
	if len(d.Sources) != 2 || d.Sources[0].ID != "m1b" || d.Sources[0].Container != "m2ts" || d.Sources[0].Disc || d.Sources[0].Bitrate != 8000 || !strings.HasSuffix(d.Sources[0].StreamURL, "/default?item=film1") || !strings.HasSuffix(d.Sources[1].StreamURL, "/m1a?item=film1") {
		t.Fatalf("sources: %+v", d.Sources)
	}
	if s := d.Sources[0].Streams; len(s) != 4 || s[0].VideoRangeType != "DOVI" || s[0].DvProfile != 7 || s[1].Channels != 8 || s[1].SampleRate != 48000 || !s[2].IsExternal || s[3].IsExternal {
		t.Fatalf("streams: %+v", s)
	}
	if s := d.Sources[1].Streams; s[0].FrameRate != 23.976 || s[0].VideoRange != "SDR" {
		t.Fatalf("streams of the other version: %+v", s)
	}
	if d, err = MediaServerDetail(srv, "http://gw", "tv1"); err != nil || d.SeasonCount != 1 || d.EpisodeCount != 2 || d.Status != "Continuing" || len(d.People) != 3 {
		t.Fatalf("show: %+v %v", d, err)
	}
	if d, _ = MediaServerDetail(srv, "http://gw", "ep2"); d.SeriesName != "Severance" || d.EpisodeLabel != "S01E02" || d.LogoURL == "" || len(d.People) != 3 {
		t.Fatalf("episode: %+v", d)
	}
	if p, err := MediaServerPerson(srv, "http://gw", "p1"); err != nil || p.Name != "Amy" || p.Overview == "" || len(p.Links) != 1 {
		t.Fatalf("person: %+v %v", p, err)
	}

	o, err := MediaServerOutside(srv, "ep2")
	if err != nil || o.Type != "Episode" || o.IDs["imdb"] != "tt900002" || o.Show["imdb"] != "tt11280740" || o.ShowID != "tv1" || o.Season != 1 || o.Episode != 2 {
		t.Fatalf("outside: %+v %v", o, err)
	}
	if id, _ := MediaServerSeries(srv, "ep1"); id != "tv1" {
		t.Fatalf("series: %q", id)
	}
	ep, err := MediaServerEpisodeSkip(srv, "ep2")
	if err != nil || ep.Type != "Episode" || len(ep.Segments) != 2 || ep.Segments[0].End != 90 || ep.Segments[1].Start != 2940 {
		t.Fatalf("skip: %+v %v", ep, err)
	}
}

func TestFeiniuPlaying(t *testing.T) {
	f := newFakeFeiniu(t)
	srv := fnTestServer(f.URL)
	gw := fnGateway(t, srv)
	drive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/file" || r.Header.Get("User-Agent") != PlayerUserAgent || r.Header.Get("Cookie") != "drive=1" || r.Header.Get("Authorization") != "" {
			t.Errorf("the drive was asked for %s with %v", r.URL.Path, r.Header)
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader("cloud: "+fnFilm))
	}))
	defer drive.Close()
	f.cloud = drive.URL

	play := func(addr string) string {
		t.Helper()
		u, ok, err := FeiniuPlayable(srv, gw.BaseURL, addr)
		if !ok || err != nil || strings.Contains(u, "tok-") {
			t.Fatalf("%s: %q %v %v", addr, u, ok, err)
		}
		return u
	}
	get := func(u, rng string) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	film := play(fnStreamAddr(srv, "film1", ""))
	if item, version := StreamVersion(film); item != "film1" || version != "m1b" {
		t.Fatalf("version of %s: %q %q", film, item, version)
	}
	if code, b, h := get(film, "bytes=4-7"); code != 206 || b != fnFilm[4:8] || h.Get("Content-Range") != fmt.Sprintf("bytes 4-7/%d", len(fnFilm)) {
		t.Fatalf("a range: %d %q %v", code, b, h)
	}
	// The token goes while the film plays.
	f.expire("")
	if code, b, _ := get(film, "bytes=10-"); code != 206 || b != fnFilm[10:] {
		t.Fatalf("after the token was gone: %d %q", code, b)
	}
	if play(fnStreamAddr(srv, "film1", "m1a")) == film {
		t.Fatal("the other version is the same address")
	}
	if _, ok, _ := FeiniuPlayable(srv, gw.BaseURL, "http://elsewhere/v/api/v1/media/range/x?item=y"); ok {
		t.Fatal("another server's address")
	}
	// A file the NAS only has a drive's link of: asked for once.
	cloud := play(fnStreamAddr(srv, "film2", ""))
	for range 2 {
		if code, b, _ := get(cloud, "bytes=0-4"); code != 206 || b != "cloud" {
			t.Fatalf("cloud: %d %q", code, b)
		}
	}
	if n := f.called("POST /v/api/v1/stream?"); n != 1 {
		t.Fatalf("%d links asked for", n)
	}
	if code, _, _ := get(gw.BaseURL+"/stream/feiniu/nobody/m1a", ""); code != 404 {
		t.Fatalf("no such server: %d", code)
	}

	// Subtitles beside the version that plays.
	subs, err := MediaServerSubs(srv, "film1", "m1b")
	if err != nil || len(subs) != 1 || subs[0].Ext != ".ass" || subs[0].Lang != "chi" {
		t.Fatalf("subtitles: %+v %v", subs, err)
	}
	if b, err := ReadServerSub(context.Background(), srv, subs[0]); err != nil || string(b) != "[Script Info]" {
		t.Fatalf("subtitle: %q %v", b, err)
	}

	// Progress, of the version that plays.
	NotePlaying(srv, "film1", play(fnStreamAddr(srv, "film1", "m1a")))
	report := func(pos float64, st PlayState) {
		t.Helper()
		if err := ReportPlayback(srv, "film1", pos, st); err != nil {
			t.Fatal(err)
		}
	}
	report(0, PlayStarted)
	report(2, PlayProgress)
	if f.called("/play/record") != 0 {
		t.Fatal("the first seconds were told")
	}
	report(600.7, PlayProgress)
	if f.ts["film1"] != 600 || f.called("/play/record", `"media_guid":"m1a"`, `"video_guid":"v-m1a"`, `"duration":6960`) != 1 {
		t.Fatalf("progress: %v", f.log())
	}
	report(3000, PlayStopped)
	if f.watched["film1"] {
		t.Fatal("watched half way")
	}
	report(6900, PlayStopped)
	if !f.watched["film1"] {
		t.Fatal("not watched at the end")
	}

	// Pictures: by path, by item, made at the second request; no way out of
	// the pictures' folder.
	for u, want := range map[string]string{
		fnImage(gw.BaseURL, srv, "/ab/film1.webp", 480):                                "img:/ab/film1.webp:480",
		fnImage(gw.BaseURL, srv, "/ab/cold.webp", 480):                                 "img:/ab/cold.webp:480",
		gw.BaseURL + "/proxy/image/fn/film1?type=Backdrop":                             "img:/ab/back1.webp:1920",
		gw.BaseURL + "/proxy/image/fn/ep1?type=Primary&w=600":                          "img:/ab/tv1.webp:600",
		gw.BaseURL + "/proxy/image/fn/ep1?type=Logo":                                   "img:/ab/tvlogo.png:800",
		gw.BaseURL + "/proxy/image/fn/feiniu?p=" + url.QueryEscape("/../../user/info"): "404 page not found\n",
	} {
		if _, b, _ := get(u, ""); b != want {
			t.Errorf("%s: %q, want %q", u, b, want)
		}
	}
}

func TestFeiniuAddresses(t *testing.T) {
	for in, want := range map[string]string{"": "", "/v": "", "/v/": "", "v/list/movie": "", "/nas/v": "/nas", "/video": "/video", "/": ""} {
		if got := fnPath(in); got != want {
			t.Errorf("path %q: %q, want %q", in, got, want)
		}
	}
	srv := NormalizeServer(store.MountServer{Protocol: Feiniu, Address: "http://nas:5666/v"})
	if srv.Path != "" || srv.Address != "http://nas:5666" || EndpointOf(store.MountServer{Protocol: Feiniu, Scheme: "https", Host: "nas"}).Port != 5667 {
		t.Fatalf("server: %+v", srv)
	}
	now := time.Unix(1_790_000_000, 0)
	for v, want := range map[float64]time.Duration{0: 5 * time.Minute, 600: 9 * time.Minute, 7201: 30 * time.Minute, 1_790_000_300: 4 * time.Minute, 1_790_000_300_000: 4 * time.Minute} {
		if got := fnExpires(v, now).Sub(now); got != want {
			t.Errorf("a link until %v: %v, want %v", v, got, want)
		}
	}
	if !fnRelay("abc.5ddd.com") || fnRelay("5ddd.com.example.org") {
		t.Error("FN Connect's hosts")
	}
}
