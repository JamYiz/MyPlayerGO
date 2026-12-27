package vfs

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

// Fan releases carry the fonts of their subtitles, often 100 MB and more, at
// the head of the MKV, and mpv reads all of them before the first picture:
// over the internet the film stayed at "loading" for a minute. Such a film is
// opened through the gateway, which hands out its head with the fonts marked
// as empty space; the player jumps over them and is sent to the real address
// for everything after. The fonts follow while the film plays (package
// service), first those its subtitles name.

// FilmFontsFrom is how large the fonts have to be: less is read in a moment,
// and the player's own buffer would not jump over it.
const FilmFontsFrom = 12 << 20

const (
	mkvEBML        = 0x1A45DFA3
	mkvSegment     = 0x18538067
	mkvSeekHead    = 0x114D9B74
	mkvTracks      = 0x1654AE6B
	mkvAttachments = 0x1941A469
	mkvCluster     = 0x1F43B675
	mkvAttached    = 0x61A7
	mkvFileName    = 0x466E
	mkvFileMime    = 0x4660
	mkvFileData    = 0x465C
	mkvTrack       = 0xAE
	mkvCodecID     = 0x86
	mkvCodecInit   = 0x63A2

	filmHead     = 64 << 10 // read to find out
	filmHeadMost = 4 << 20
)

// FilmFonts is a film whose fonts are kept out of the player's way.
type FilmFonts struct {
	Target string // its real address
	Size   int64  // of the film

	head      []byte // its first bytes, the fonts marked as empty space
	from, to  int64  // the fonts
	client    *http.Client
	Styles    []string // the fonts its subtitles' styles name
	Subtitles bool     // there are some that take fonts
}

// FilmFont is one of the fonts.
type FilmFont struct {
	Name  string // the file's
	Names []string
	Size  int64
	Key   string // the same for the same font in another episode

	at int64
}

/* ---------- The gateway ---------- */

const filmPath = "/stream/film/"

type filmStore struct {
	mu   sync.Mutex
	by   map[string]*FilmFonts // by ID
	list []string              // the oldest first
}

const filmsKept = 12

func filmID(target string) string {
	h := sha1.Sum([]byte(target))
	return hex.EncodeToString(h[:12])
}

// LightFilm looks at the head of the film at target and says whether it has
// so many fonts; light is the address to open it at then. One request, two
// when the head is long. srv is the server it is of.
func (g *Gateway) LightFilm(ctx context.Context, srv store.MountServer, target string) (light string, f *FilmFonts, err error) {
	f, err = readFilmFonts(ctx, streamClientFor(srv), target)
	if f == nil || err != nil {
		return "", nil, err
	}
	id := filmID(target)
	g.films.mu.Lock()
	defer g.films.mu.Unlock()
	if g.films.by == nil {
		g.films.by = map[string]*FilmFonts{}
	}
	if _, had := g.films.by[id]; !had {
		g.films.list = append(g.films.list, id)
		if len(g.films.list) > filmsKept {
			delete(g.films.by, g.films.list[0])
			g.films.list = g.films.list[1:]
		}
	}
	g.films.by[id] = f
	return g.BaseURL + filmPath + id, f, nil
}

// filmAside marks a reader beside the player.
const filmAside = "aside"

// LightAddress is where a reader beside the player opens target: pictures for
// the bar or its sound must not wait for the fonts either. target itself when
// LightFilm found none.
func (g *Gateway) LightAddress(target string) string {
	id := filmID(target)
	g.films.mu.Lock()
	defer g.films.mu.Unlock()
	if g.films.by[id] == nil {
		return target
	}
	return g.BaseURL + filmPath + id + "?" + filmAside
}

func (g *Gateway) handleFilm(w http.ResponseWriter, r *http.Request) {
	g.films.mu.Lock()
	f := g.films.by[strings.TrimPrefix(r.URL.Path, filmPath)]
	g.films.mu.Unlock()
	if f == nil {
		http.NotFound(w, r)
		return
	}
	f.serve(w, r)
}

func (f *FilmFonts) serve(w http.ResponseWriter, r *http.Request) {
	start, end, ranged := int64(0), f.Size-1, false
	if h := r.Header.Get("Range"); h != "" {
		a, b, ok := strings.Cut(strings.TrimPrefix(h, "bytes="), "-")
		n, err := strconv.ParseInt(a, 10, 64)
		if !ok || err != nil || n < 0 || n >= f.Size {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", f.Size))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		start, ranged = n, true
		if m, err := strconv.ParseInt(b, 10, 64); err == nil && m >= start && m < end {
			end = m
		}
	}
	if start >= f.to { // the player goes on at the server itself
		to := f.Target
		if r.URL.RawQuery == filmAside {
			to = WithoutPlaySession(to)
		}
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Type", "video/x-matroska")
	h.Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	if ranged {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, f.Size))
		w.WriteHeader(http.StatusPartialContent)
	}
	if r.Method == http.MethodHead {
		return
	}
	at := start
	if at < int64(len(f.head)) {
		n, err := w.Write(f.head[at:min(int64(len(f.head)), end+1)])
		if at += int64(n); err != nil {
			return
		}
	}
	zeros := make([]byte, 64<<10)
	for at < f.to && at <= end {
		n, err := w.Write(zeros[:min(int64(len(zeros)), f.to-at, end+1-at)])
		if at += int64(n); err != nil {
			return
		}
	}
	// Read on past the fonts, not jumped.
	for tries := 0; at <= end && tries < 3 && r.Context().Err() == nil; tries++ {
		resp, err := f.get(r.Context(), at, end)
		if err != nil {
			continue
		}
		to := errWriter{w: w}
		n, _ := io.Copy(&to, resp.Body)
		resp.Body.Close()
		if at += n; to.err != nil {
			return
		}
		if n > 0 {
			tries = 0
		}
	}
	if at <= end {
		panic(http.ErrAbortHandler) // a cut, not the film's end
	}
}

// get asks for the bytes from one to another, both included.
func (f *FilmFonts) get(ctx context.Context, from, to int64) (*http.Response, error) {
	return filmGet(ctx, f.client, f.Target, from, to)
}

func filmGet(ctx context.Context, cl *http.Client, target string, from, to int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to))
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	if a, _, _, ok := parseContentRange(resp.Header.Get("Content-Range")); resp.StatusCode != http.StatusPartialContent || !ok || a != from {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

/* ---------- The film's head ---------- */

var errMKVShort = errors.New("mkv: more is needed")

// element reads an EBML element's ID and size at b[0:]; n is how long both
// are.
func element(b []byte) (id uint32, size int64, n int, err error) {
	num := func(b []byte, most int, keep bool) (uint64, int, error) {
		if len(b) == 0 {
			return 0, 0, errMKVShort
		}
		l := 1
		for m := byte(0x80); m != 0 && b[0]&m == 0; m >>= 1 {
			l++
		}
		if l > most {
			return 0, 0, errors.New("mkv: no element")
		}
		if len(b) < l {
			return 0, 0, errMKVShort
		}
		v := uint64(b[0])
		if !keep {
			v &= 1<<(8-l) - 1
		}
		for _, c := range b[1:l] {
			v = v<<8 | uint64(c)
		}
		return v, l, nil
	}
	i, a, err := num(b, 4, true)
	if err != nil {
		return 0, 0, 0, err
	}
	s, c, err := num(b[a:], 8, false)
	if err != nil {
		return 0, 0, 0, err
	}
	if s == 1<<(7*c)-1 || s > 1<<56 {
		return uint32(i), -1, a + c, nil // not told
	}
	return uint32(i), int64(s), a + c, nil
}

// readFilmFonts is nil without an error for a film without such fonts.
func readFilmFonts(ctx context.Context, cl *http.Client, target string) (*FilmFonts, error) {
	resp, err := filmGet(ctx, cl, target, 0, filmHead-1)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, filmHead))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	_, _, size, _ := parseContentRange(resp.Header.Get("Content-Range"))
	f := &FilmFonts{Target: target, Size: size, client: cl}
	// more makes b at least n long.
	more := func(n int64) error {
		if n <= int64(len(b)) {
			return nil
		}
		if n > filmHeadMost || n > size {
			return errors.New("mkv: a long head")
		}
		n = min(size, n+filmHead)
		resp, err := f.get(ctx, int64(len(b)), n-1)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		rest, err := io.ReadAll(io.LimitReader(resp.Body, n-int64(len(b))))
		b = append(b, rest...)
		if err == nil && int64(len(b)) < n {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	id, n, l, err := element(b)
	if err != nil || id != mkvEBML || n < 0 || n > 4096 {
		return nil, nil // no MKV
	}
	at := int64(l) + n
	if at+12 > int64(len(b)) {
		return nil, nil
	}
	if id, _, l, err = element(b[at:]); err != nil || id != mkvSegment {
		return nil, nil
	}
	at += int64(l)
	var seek []byte
	for {
		if at+12 > size {
			return nil, nil
		}
		if err := more(at + 12); err != nil {
			return nil, err
		}
		id, n, l, err := element(b[at:])
		if err != nil {
			return nil, err
		}
		if id == mkvCluster || n < 0 {
			return nil, nil
		}
		if id == mkvAttachments {
			if n < FilmFontsFrom || at+int64(l)+n > size {
				return nil, nil
			}
			f.from, f.to = at+int64(l), at+int64(l)+n
			break
		}
		if id == mkvSeekHead || id == mkvTracks {
			if err := more(at + int64(l) + n); err != nil {
				return nil, err
			}
			part := b[at+int64(l) : at+int64(l)+n]
			if id == mkvTracks {
				f.readTracks(part)
			} else if seek == nil {
				seek = part
			}
		}
		at += int64(l) + n
	}
	// The fonts' element becomes empty space: its ID, and its size in eight
	// bytes (which reach into the fonts, given out as zeros anyway).
	space := make([]byte, 9)
	binary.BigEndian.PutUint64(space[1:], uint64(f.to-at-9)|1<<56)
	space[0] = 0xEC
	f.head = append(bytes.Clone(b[:at]), space...)
	// Nor does the list of the parts name it: the player would go there.
	if i := bytes.Index(f.head, []byte{0x53, 0xAB, 0x84, 0x19, 0x41, 0xA4, 0x69}); i >= 0 && seek != nil {
		copy(f.head[i+3:], []byte{0x1F, 0, 0, 1}) // an ID nobody has
	}
	return f, nil
}

func (f *FilmFonts) readTracks(b []byte) {
	each(b, func(id uint32, track []byte) {
		if id != mkvTrack {
			return
		}
		codec, init := "", []byte(nil)
		each(track, func(id uint32, v []byte) {
			switch id {
			case mkvCodecID:
				codec = string(bytes.TrimRight(v, "\x00"))
			case mkvCodecInit:
				init = v
			}
		})
		if codec != "S_TEXT/ASS" && codec != "S_TEXT/SSA" && codec != "S_ASS" && codec != "S_SSA" {
			return
		}
		f.Subtitles = true
		for line := range strings.Lines(string(init)) {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "Style:"); ok {
				if p := strings.Split(rest, ","); len(p) > 1 {
					f.Styles = append(f.Styles, strings.TrimSpace(p[1]))
				}
			}
		}
	})
}

func each(b []byte, do func(id uint32, v []byte)) {
	for len(b) > 0 {
		id, n, l, err := element(b)
		if err != nil || n < 0 || int64(l)+n > int64(len(b)) {
			return
		}
		do(id, b[l:int64(l)+n])
		b = b[int64(l)+n:]
	}
}

/* ---------- The fonts ---------- */

// Fonts lists the fonts with the names subtitles call them by: a few small
// reads for each.
func (f *FilmFonts) Fonts(ctx context.Context) ([]FilmFont, error) {
	var out []FilmFont
	const look = 4 << 10
	read := func(at, n int64) ([]byte, error) {
		n = min(n, f.Size-at)
		resp, err := f.get(ctx, at, at+n-1)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		b := make([]byte, n)
		_, err = io.ReadFull(resp.Body, b)
		return b, err
	}
	for at := f.from; at < f.to; {
		b, err := read(at, look)
		if err != nil {
			return out, err
		}
		id, n, l, err := element(b)
		if err != nil || n < 0 {
			return out, errors.New("mkv: the fonts' list")
		}
		end := at + int64(l) + n
		if id == mkvAttached {
			font, mime := FilmFont{}, ""
			// Its parts one by one; the data itself is only pointed at.
			for p := at + int64(l); p < end; {
				if p-at+16 > int64(len(b)) {
					if b, err = read(p, look); err != nil {
						return out, err
					}
					at = p
				}
				id, n, l, err := element(b[p-at:])
				if err != nil || n < 0 {
					break
				}
				v := p + int64(l)
				switch id {
				case mkvFileName, mkvFileMime:
					if v-at+n > int64(len(b)) {
						if b, err = read(p, look+n); err != nil {
							return out, err
						}
						at = p
					}
					s := string(b[v-at : v-at+n])
					if id == mkvFileName {
						font.Name = s
					} else {
						mime = s
					}
				case mkvFileData:
					font.at, font.Size = v, n
				}
				p = v + n
			}
			if font.Size > 0 && isFontFile(font.Name, mime) {
				out = append(out, font)
			}
		}
		at = end
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i := range out {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			x := &out[i]
			h, err := read(x.at, min(look, x.Size))
			if err != nil {
				return
			}
			sum := sha1.Sum(append([]byte(x.Name+"\x00"+strconv.FormatInt(x.Size, 10)+"\x00"), h...))
			x.Key = hex.EncodeToString(sum[:12])
			x.Names = fontNames(h, x.Size, func(at, n int64) ([]byte, error) { return read(x.at+at, n) })
		})
	}
	wg.Wait()
	return out, ctx.Err()
}

func isFontFile(name, mime string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".ttf", ".otf", ".ttc", ".otc":
		return true
	}
	m := strings.ToLower(mime)
	return strings.HasPrefix(m, "font/") || strings.Contains(m, "truetype") || strings.Contains(m, "opentype") || strings.Contains(m, "font-sfnt")
}

// Copy writes one of the fonts to w.
func (f *FilmFonts) Copy(ctx context.Context, w io.Writer, x FilmFont) error {
	at := x.at
	for tries := 0; at < x.at+x.Size; tries++ {
		if tries == 3 {
			return io.ErrUnexpectedEOF
		}
		resp, err := f.get(ctx, at, x.at+x.Size-1)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue
		}
		n, err := io.Copy(w, resp.Body)
		resp.Body.Close()
		if at += n; ctx.Err() != nil {
			return ctx.Err()
		} else if err == nil && n > 0 {
			tries = 0
		}
	}
	return nil
}

// fontNames reads what a font is called, in every language: head are its
// first bytes, read gets others.
func fontNames(head []byte, size int64, read func(at, n int64) ([]byte, error)) []string {
	part := func(at, n int64) []byte {
		if at < 0 || n <= 0 || n > 1<<20 || at+n > size {
			return nil
		}
		if at+n <= int64(len(head)) {
			return head[at : at+n]
		}
		b, err := read(at, n)
		if err != nil {
			return nil
		}
		return b
	}
	be := binary.BigEndian
	fonts := []int64{0}
	if len(head) >= 16 && string(head[:4]) == "ttcf" {
		fonts = nil
		n := min(int64(be.Uint32(head[8:])), 64)
		for i := range n {
			if b := part(12+4*i, 4); b != nil {
				fonts = append(fonts, int64(be.Uint32(b)))
			}
		}
	}
	var out []string
	seen, done := map[string]bool{}, map[int64]bool{}
	for _, at := range fonts {
		h := part(at, 12)
		if h == nil {
			continue
		}
		tables := part(at+12, int64(be.Uint16(h[4:]))*16)
		for ; len(tables) >= 16; tables = tables[16:] {
			o := int64(be.Uint32(tables[8:]))
			if string(tables[:4]) != "name" || done[o] {
				continue
			}
			done[o] = true
			t := part(o, int64(be.Uint32(tables[12:])))
			if len(t) < 6 {
				continue
			}
			text := int(be.Uint16(t[4:]))
			for i := range int(be.Uint16(t[2:])) {
				if 6+12*i+12 > len(t) {
					break
				}
				r := t[6+12*i:]
				a, n := text+int(be.Uint16(r[10:])), int(be.Uint16(r[8:]))
				if id := be.Uint16(r[6:]); id != 1 && id != 4 && id != 6 && id != 16 || a+n > len(t) {
					continue
				}
				if s := FontKey(nameText(be.Uint16(r), be.Uint16(r[2:]), t[a:a+n])); s != "" && !seen[s] {
					seen[s] = true
					out = append(out, s)
				}
			}
		}
	}
	return out
}

func nameText(platform, enc uint16, b []byte) string {
	if platform == 3 && (enc == 3 || enc == 4) && len(b) > 1 {
		// Old Chinese fonts: GBK or Big5, each letter in two bytes.
		one := bytes.ReplaceAll(b, []byte{0}, nil)
		dec := simplifiedchinese.GBK.NewDecoder()
		if enc == 4 {
			dec = traditionalchinese.Big5.NewDecoder()
		}
		if s, err := dec.Bytes(one); err == nil {
			return string(s)
		}
	}
	if platform == 0 || platform == 3 {
		u := make([]uint16, len(b)/2)
		for i := range u {
			u[i] = binary.BigEndian.Uint16(b[2*i:])
		}
		return string(utf16.Decode(u))
	}
	for _, c := range b {
		if c >= 0x80 {
			return "" // another record has it
		}
	}
	return string(b)
}

// FontKey is a font's name as names are compared.
func FontKey(s string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "@")))
}
