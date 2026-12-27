package vfs

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/streamua"
)

// 飞牛影视, the media library of the NAS system fnOS, browsed through the API
// its own web page uses. There is no published description of it: the facts
// here are what the clients fntv-electron (GPL-3.0) and FlyNarwhal (AGPL-3.0)
// send and parse.

// Feiniu is the protocol's name.
const Feiniu = "飞牛影视"

// Every request is signed. The two constants are the web page's own, the same
// for everybody, as fntv-electron (src/modules/fn_api/request.ts) and
// FlyNarwhal (auth_interceptor.dart) publish them; they are no secret of a
// user's. fnApp is the only name of an application the sign-in is known to
// take.
const (
	fnKey    = "NDzZTVxnRKP8Z0jXg1VAMonaG8akvh"
	fnSecret = "16CCEB3D-AB42-077D-36A1-F355324E4237"
	fnApp    = "trimemedia-web"
	fnAPI    = "/v/api/v1"
)

// Codes of an answer.
const (
	fnCodeBadSign  = 5000
	fnCodeBadLogin = -15
	fnCodeMissing  = -6
)

// fnPath is a server's path without the web page's own (/v), which people
// copy from the browser.
func fnPath(p string) string {
	p = "/" + strings.Trim(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"), "/")
	if i := strings.Index(p+"/", "/v/"); i >= 0 {
		p = p[:i]
	}
	return strings.TrimRight(p, "/")
}

func fnBase(srv store.MountServer) string {
	e := EndpointOf(srv)
	e.Path = fnPath(e.Path)
	return e.BaseURL(Feiniu)
}

func fnMD5(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func fnNonce() string { return fmt.Sprint(100000 + rand.IntN(900000)) }

// fnAuthx signs a request: path is the API's (without a proxy's prefix),
// payload the body as sent, or a GET's parameters.
func fnAuthx(path, payload string) string {
	nonce, at := fnNonce(), fmt.Sprint(time.Now().UnixMilli())
	sign := fnMD5(strings.Join([]string{fnKey, path, nonce, at, fnMD5(payload), fnSecret}, "_"))
	return "nonce=" + nonce + "&timestamp=" + at + "&sign=" + sign
}

// fnPayload is the parameters as they are signed: by name, not escaped.
func fnPayload(q map[string]string) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		keys[i] = k + "=" + q[k]
	}
	return strings.Join(keys, "&")
}

/* ---------- Requests ---------- */

// fnRequest is one request of the API.
type fnRequest struct {
	method string
	path   string // from fnAPI on
	query  map[string]string
	body   map[string]any
	header http.Header
	slow   bool // the server may have to read a film first
	stream bool // the answer may take hours
	// raw: the answer is a file (a picture, a film), not JSON.
	raw bool
}

// The server reads a film it hasn't seen yet before it lists its streams,
// which takes longer than the other clients wait.
var fnSlowClients = sync.OnceValues(func() (strict, insecure *http.Client) {
	mk := func(insecure bool) *http.Client {
		t := newTransport(insecure)
		t.ResponseHeaderTimeout = time.Minute
		return &http.Client{Timeout: 70 * time.Second, Transport: t}
	}
	return mk(false), mk(true)
})

func (r fnRequest) client(srv store.MountServer) *http.Client {
	if r.stream {
		return streamClientFor(srv)
	}
	if r.slow {
		strict, insecure := fnSlowClients()
		if srv.SkipTLSVerify {
			return asUA(insecure, srv)
		}
		return asUA(strict, srv)
	}
	return clientFor(srv)
}

// fnRelay: an address of FN Connect, whose relay wants to be told that an
// application asks.
func fnRelay(host string) bool {
	host = strings.ToLower(host)
	for _, d := range []string{"5ddd.com", "fnos.net"} {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// fnSend sends r with the token. A NAS that wants HTTPS answers with the
// address of the same page there: the request follows, body and token
// included, but to no other host.
func fnSend(ctx context.Context, srv store.MountServer, r fnRequest, token string) (*http.Response, error) {
	hc := *r.client(srv)
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var body []byte
	payload := fnPayload(r.query)
	if r.body != nil {
		sent := r.body
		if r.method == http.MethodPost || r.method == http.MethodPut {
			sent = map[string]any{"nonce": fnNonce()}
			for k, v := range r.body {
				sent[k] = v
			}
		}
		var err error
		if body, err = json.Marshal(sent); err != nil {
			return nil, err
		}
		payload = string(body)
	}
	target := fnBase(srv) + r.path
	if len(r.query) > 0 {
		q := url.Values{}
		for k, v := range r.query {
			q.Set(k, v)
		}
		target += "?" + q.Encode()
	}
	for hop := 0; ; hop++ {
		req, err := http.NewRequestWithContext(ctx, r.method, target, bytes.NewReader(body))
		if err != nil {
			return nil, userErr(i18n.T("vfs.err.badAddress"), err)
		}
		if body == nil {
			req.Body, req.ContentLength = http.NoBody, 0
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range r.header {
			req.Header[k] = v
		}
		if token != "" {
			req.Header.Set("Authorization", token)
		}
		if !r.raw {
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Authx", fnAuthx(r.path, payload))
		}
		if fnRelay(req.URL.Hostname()) {
			req.Header.Set("Cookie", "mode=relay")
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, Humanize(err, EndpointOf(srv).Port)
		}
		next := fnMoved(resp)
		if next == "" || hop == 3 {
			return resp, nil
		}
		resp.Body.Close()
		target = next
	}
}

// fnMoved is where an answer sends the request on to: the same page of the
// same host, never from HTTPS to HTTP.
func fnMoved(resp *http.Response) string {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return ""
	}
	from := resp.Request.URL
	to, err := resp.Location()
	if err != nil || !strings.EqualFold(to.Hostname(), from.Hostname()) || to.Path != from.Path || from.Scheme == "https" && to.Scheme != "https" {
		return ""
	}
	return to.String()
}

// fnAnswer is what every answer of the API is wrapped in.
type fnAnswer struct {
	Code pxInt           `json:"code"`
	Msg  pxStr           `json:"msg"`
	Data json.RawMessage `json:"data"`
}

var errFnToken = errors.New("the server doesn't take the token")

// fnRefusal reads an answer that isn't what was asked for. errFnToken: the
// session is over.
func fnRefusal(status int, a fnAnswer) error {
	if status == http.StatusUnauthorized || a.Code == http.StatusUnauthorized {
		return errFnToken
	}
	msg := string(a.Msg)
	low := strings.ToLower(msg)
	for _, w := range []string{"token", "unauthorized", "not login", "expired", "未登录", "登录", "令牌"} {
		if strings.Contains(low, w) {
			return errFnToken
		}
	}
	if status >= 400 && a.Code == 0 {
		return httpStatusErr(status, Feiniu)
	}
	if a.Code == fnCodeMissing {
		return &UserError{Message: i18n.T("vfs.err.pathNotFound"), Detail: msg, missing: true}
	}
	return &UserError{Message: i18n.T("vfs.err.serverError"), Detail: strings.TrimSpace(fmt.Sprintf("%d %s", a.Code, msg))}
}

// fnAsk is one request with its answer, its data read into dst.
func fnAsk(ctx context.Context, srv store.MountServer, r fnRequest, token string, dst any) error {
	for try := 0; ; try++ {
		resp, err := fnSend(ctx, srv, r, token)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if err != nil {
			return Humanize(err, EndpointOf(srv).Port)
		}
		var a fnAnswer
		var shape struct {
			Code *json.RawMessage `json:"code"`
		}
		if json.Unmarshal(b, &a) != nil || json.Unmarshal(b, &shape) != nil || shape.Code == nil {
			if resp.StatusCode == http.StatusUnauthorized {
				return errFnToken
			}
			if resp.StatusCode >= 500 {
				return httpStatusErr(resp.StatusCode, Feiniu)
			}
			// Another web page: something else at this address, or the page
			// that asks for the NAS's access code (访问码).
			return &UserError{Message: i18n.T("vfs.err.fnNotFound"), Detail: fmt.Sprintf("HTTP %d", resp.StatusCode)}
		}
		// The server takes a sign as wrong now and then: another one goes through.
		if a.Code == fnCodeBadSign && strings.Contains(string(a.Msg), "sign") && try < 3 {
			select {
			case <-time.After(100 * time.Millisecond):
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if resp.StatusCode >= 400 || a.Code != 0 {
			if token == "" && a.Code != 0 {
				return fnLoginErr(a)
			}
			return fnRefusal(resp.StatusCode, a)
		}
		if dst == nil || len(a.Data) == 0 {
			return nil
		}
		if err := json.Unmarshal(a.Data, dst); err != nil {
			return userErr(i18n.T("vfs.err.fnAnswer"), err)
		}
		return nil
	}
}

/* ---------- Signing in ---------- */

func fnLoginErr(a fnAnswer) error {
	if a.Code == fnCodeBadLogin {
		return &UserError{Message: i18n.T("vfs.err.badCredentials"), Detail: string(a.Msg)}
	}
	return &UserError{Message: i18n.T("vfs.err.fnSignIn"), Detail: strings.TrimSpace(fmt.Sprintf("%d %s", a.Code, a.Msg))}
}

type fnSession struct {
	sync.Mutex
	token  string
	failed error // the last sign-in, when it failed
	at     time.Time
}

var fnSessions sync.Map // mbKey -> *fnSession

// fnToken is the account's token, signed in if there is none or the server
// refused the one it is told. Requests that need one at the same time wait
// for a single sign-in, and share its failure: a wrong password is tried once.
func fnToken(ctx context.Context, srv store.MountServer, refused string) (string, error) {
	v, _ := fnSessions.LoadOrStore(mbKey(srv), &fnSession{})
	s := v.(*fnSession)
	asked := time.Now()
	s.Lock()
	defer s.Unlock()
	if s.token != "" && s.token != refused {
		return s.token, nil
	}
	if s.failed != nil && s.at.After(asked) {
		return "", s.failed
	}
	if srv.Username == "" || srv.Password == "" {
		return "", &UserError{Message: i18n.T("vfs.err.fnNeedLogin")}
	}
	var out struct {
		Token string `json:"token"`
	}
	err := fnAsk(ctx, srv, fnRequest{method: http.MethodPost, path: fnAPI + "/login", body: map[string]any{"app_name": fnApp, "username": srv.Username, "password": srv.Password}}, "", &out)
	if errors.Is(err, errFnToken) {
		err = &UserError{Message: i18n.T("vfs.err.badCredentials"), Detail: "HTTP 401"}
	}
	if err == nil && out.Token == "" {
		err = &UserError{Message: i18n.T("vfs.err.badLoginData")}
	}
	s.token, s.failed, s.at = out.Token, err, time.Now()
	if ctx.Err() != nil {
		s.failed = nil // given up, not refused
	}
	return s.token, err
}

// fnWith runs fn with a token, and once more with a new one when the server
// refused the first.
func fnWith(ctx context.Context, srv store.MountServer, fn func(token string) error) error {
	tok, err := fnToken(ctx, srv, "")
	if err != nil {
		return err
	}
	if err = fn(tok); !errors.Is(err, errFnToken) {
		return err
	}
	if tok, err = fnToken(ctx, srv, tok); err != nil {
		return err
	}
	if err = fn(tok); errors.Is(err, errFnToken) {
		return &UserError{Message: i18n.T("vfs.err.accessDenied"), Detail: err.Error()}
	}
	return err
}

func fnDo(ctx context.Context, srv store.MountServer, r fnRequest, dst any) error {
	r.path = fnAPI + r.path
	return fnWith(ctx, srv, func(tok string) error { return fnAsk(ctx, srv, r, tok, dst) })
}

func fnGet(srv store.MountServer, path string, query map[string]string, dst any) error {
	return fnDo(context.Background(), srv, fnRequest{method: http.MethodGet, path: path, query: query}, dst)
}

func fnPost(srv store.MountServer, path string, body map[string]any, dst any) error {
	return fnDo(context.Background(), srv, fnRequest{method: http.MethodPost, path: path, body: body}, dst)
}

// testFeiniu is 测试连接.
func testFeiniu(srv store.MountServer, start time.Time) TestResult {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := func(msg string) TestResult {
		return TestResult{OK: true, LatencyMs: int(time.Since(start).Milliseconds()), Message: msg}
	}
	if srv.Username == "" && srv.Password == "" {
		// Its settings are public: they tell the server is one.
		if err := fnAsk(ctx, srv, fnRequest{method: http.MethodGet, path: fnAPI + "/sys/config"}, "", nil); err != nil {
			return failed(start, err, EndpointOf(srv).Port)
		}
		return done(i18n.T("vfs.probe.msNeedLogin"))
	}
	fnSessions.Delete(mbKey(srv))
	var u fnUser
	if err := fnDo(ctx, srv, fnRequest{method: http.MethodGet, path: "/user/info"}, &u); err != nil {
		return failed(start, err, EndpointOf(srv).Port)
	}
	return done(i18n.T("vfs.probe.msLoggedIn", Feiniu))
}

/* ---------- The API's shapes ---------- */

// fnText is a text, or the first of a list of them (posters come as either).
type fnText string

func (s *fnText) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*s = fnText(one)
		return nil
	}
	var l fnTexts
	_ = l.UnmarshalJSON(b)
	if len(l) > 0 {
		*s = fnText(l[0])
	}
	return nil
}

// fnTexts is a list of texts or numbers, or one of them.
type fnTexts []string

func (l *fnTexts) UnmarshalJSON(b []byte) error {
	*l = nil
	var many []pxStr
	if json.Unmarshal(b, &many) != nil {
		many = nil
		if len(b) > 0 && b[0] != '{' && b[0] != '[' {
			many = make([]pxStr, 1)
			_ = many[0].UnmarshalJSON(b)
		}
	}
	for _, s := range many {
		if s != "" {
			*l = append(*l, string(s))
		}
	}
	return nil
}

type fnUser struct {
	GUID     string `json:"guid"`
	Username string `json:"username"`
	IsAdmin  pxInt  `json:"is_admin"`
}

type fnLibrary struct {
	GUID     string  `json:"guid"`
	Title    string  `json:"title"`
	Category string  `json:"category"` // Movie TV Mix Others IPTV
	Poster   fnText  `json:"poster"`
	Posters  fnTexts `json:"posters"`
}

// fnItem is an item as the lists, its own page and the playing one have it:
// each fills in some of the fields.
type fnItem struct {
	GUID          string  `json:"guid"`
	Type          string  `json:"type"` // Movie TV Season Episode Video Directory
	Title         string  `json:"title"`
	OriginalTitle string  `json:"original_title"`
	TVTitle       string  `json:"tv_title"`
	ParentGUID    string  `json:"parent_guid"`
	ParentTitle   string  `json:"parent_title"`
	AncestorGUID  string  `json:"ancestor_guid"` // its library
	FileName      string  `json:"file_name"`
	Overview      string  `json:"overview"`
	Status        pxStr   `json:"status"`
	IMDB          pxStr   `json:"imdb_id"`
	Genres        fnTexts `json:"genres"` // names in a list, numbers on its page
	ContentRating pxStr   `json:"content_ratings"`
	Rating        pxFloat `json:"vote_average"`
	Poster        fnText  `json:"poster"`
	Posters       fnText  `json:"posters"`
	PosterList    fnText  `json:"poster_list"`
	Backdrops     fnText  `json:"backdrops"`
	Logos         fnText  `json:"logos"`
	Still         fnText  `json:"still_path"`
	ReleaseDate   string  `json:"release_date"`
	AirDate       string  `json:"air_date"`
	FirstAirDate  string  `json:"first_air_date"`
	LastAirDate   string  `json:"last_air_date"`
	Season        pxInt   `json:"season_number"`
	Episode       pxInt   `json:"episode_number"`
	Seasons       pxInt   `json:"local_number_of_seasons"`
	Episodes      pxInt   `json:"local_number_of_episodes"`
	Favorite      pxInt   `json:"is_favorite"`
	Watched       pxInt   `json:"watched"`
	IsWatched     pxInt   `json:"is_watched"`
	Position      pxInt   `json:"ts"` // seconds
	WatchedAt     pxInt   `json:"watched_ts"`
	Duration      pxInt   `json:"duration"` // seconds
	Runtime       pxInt   `json:"runtime"`  // minutes
	Stream        fnBrief `json:"media_stream"`
}

// fnBrief is what a list tells of an item's streams.
type fnBrief struct {
	Resolutions fnTexts `json:"resolutions"`
	Audio       fnTexts `json:"audio_type"`
	Range       fnTexts `json:"color_range_type"`
}

func (b *fnBrief) UnmarshalJSON(raw []byte) error {
	type plain fnBrief
	var p plain
	if json.Unmarshal(raw, &p) == nil { // some answers have a word here
		*b = fnBrief(p)
	}
	return nil
}

type fnList struct {
	Total pxInt    `json:"total"`
	List  []fnItem `json:"list"`
}

// fnPlayInfo is how an item plays: the version, where it was left. For a
// show it is of the episode to go on with.
type fnPlayInfo struct {
	GUID         string `json:"guid"`
	Type         string `json:"type"`
	ParentGUID   string `json:"parent_guid"`
	GrandGUID    string `json:"grand_guid"`
	MediaGUID    string `json:"media_guid"`
	VideoGUID    string `json:"video_guid"`
	AudioGUID    string `json:"audio_guid"`
	SubtitleGUID string `json:"subtitle_guid"`
	Position     pxInt  `json:"ts"`
	Item         fnItem `json:"item"`
	Config       struct {
		Opening pxInt `json:"skip_opening"` // seconds from the start
		Ending  pxInt `json:"skip_ending"`  // seconds before the end
	} `json:"play_config"`
}

type fnFile struct {
	GUID string `json:"guid"` // the version's: "media_guid" elsewhere
	Path string `json:"path"`
	Name string `json:"file_name"`
	Size pxInt  `json:"size"`
}

func (f fnFile) name() string { return firstNonEmptyStr(f.Name, fileName(f.Path)) }

type fnVideo struct {
	Media     string `json:"media_guid"`
	Title     string `json:"title"`
	Codec     string `json:"codec_name"`
	Profile   string `json:"profile"`
	Range     string `json:"color_range_type"`
	Index     pxInt  `json:"index"`
	Width     pxInt  `json:"width"`
	Height    pxInt  `json:"height"`
	Aspect    string `json:"display_aspect_ratio"`
	Space     string `json:"color_space"`
	Transfer  string `json:"color_transfer"`
	Primaries string `json:"color_primaries"`
	Duration  pxInt  `json:"duration"`
	DvProfile pxInt  `json:"dv_profile"`
	Rate      string `json:"avg_frame_rate"`
	RealRate  string `json:"r_frame_rate"`
	BPS       pxInt  `json:"bps"`
	BitDepth  pxInt  `json:"bit_depth"`
}

type fnAudio struct {
	Media    string `json:"media_guid"`
	Title    string `json:"title"`
	Codec    string `json:"codec_name"`
	Profile  string `json:"profile"`
	Language string `json:"language"`
	Index    pxInt  `json:"index"`
	Channels pxInt  `json:"channels"`
	Layout   string `json:"channel_layout"`
	Rate     pxInt  `json:"sample_rate"`
	BPS      pxInt  `json:"bps"`
	Default  pxInt  `json:"is_default"`
}

type fnSubtitle struct {
	GUID     string `json:"guid"`
	Media    string `json:"media_guid"`
	Title    string `json:"title"`
	Codec    string `json:"codec_name"`
	Format   string `json:"format"`
	Language string `json:"language"`
	Index    pxInt  `json:"index"`
	Default  pxInt  `json:"is_default"`
	Forced   pxInt  `json:"forced"`
	External pxInt  `json:"is_external"`
}

type fnStreams struct {
	Files     []fnFile     `json:"files"`
	Videos    []fnVideo    `json:"video_streams"`
	Audios    []fnAudio    `json:"audio_streams"`
	Subtitles []fnSubtitle `json:"subtitle_streams"`
}

type fnPerson struct {
	GUID    string `json:"person_guid"`
	Name    string `json:"name"`
	Role    string `json:"role"`
	Job     string `json:"job"`
	Order   pxInt  `json:"order"`
	Picture fnText `json:"profile_path"`
}

// fnUA is what the server is told will fetch a cloud drive's link: some
// drives tie a link to it.
func fnUA(srv store.MountServer) string {
	if ua := streamua.Clean(srv.UserAgent); ua != "" {
		return ua
	}
	return PlayerUserAgent
}
