package vfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

func el(id uint32, body ...[]byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, id)
	b = bytes.TrimLeft(b, "\x00")
	data := bytes.Join(body, nil)
	b = binary.BigEndian.AppendUint64(b, uint64(len(data))|1<<56)
	return append(b, data...)
}

type nameRec struct {
	platform, enc, id uint16
	text              []byte
}

func utf16be(s string) (b []byte) {
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.BigEndian.AppendUint16(b, u)
	}
	return b
}

// sfntOf is a font with nothing but names, its name table far from the start.
func sfntOf(size int, recs ...nameRec) []byte {
	be := binary.BigEndian
	var list, text []byte
	for _, r := range recs {
		for _, v := range []uint16{r.platform, r.enc, 0x804, r.id, uint16(len(r.text)), uint16(len(text))} {
			list = be.AppendUint16(list, v)
		}
		text = append(text, r.text...)
	}
	table := be.AppendUint16(be.AppendUint16(be.AppendUint16(nil, 0), uint16(len(recs))), uint16(6+len(list)))
	table = append(append(table, list...), text...)
	b := make([]byte, size)
	copy(b, "\x00\x01\x00\x00\x00\x01")
	copy(b[12:], "name")
	be.PutUint32(b[20:], uint32(size-len(table)))
	be.PutUint32(b[24:], uint32(len(table)))
	copy(b[size-len(table):], table)
	return b
}

func attached(name string, data []byte) []byte {
	mime := "application/x-truetype-font"
	if strings.HasSuffix(name, ".jpg") {
		mime = "image/jpeg"
	}
	return el(mkvAttached, el(mkvFileName, []byte(name)), el(mkvFileMime, []byte(mime)), el(mkvFileData, data), el(0x46AE, []byte{1, 2, 3}))
}

func filmOf(fonts ...[]byte) (film []byte, fontsAt int) {
	head := el(mkvEBML, el(0x4282, []byte("matroska")))
	seek := el(mkvSeekHead, el(0x4DBB, []byte{0x53, 0xAB, 0x84, 0x19, 0x41, 0xA4, 0x69, 0x53, 0xAC, 0x81, 100}))
	style := "[V4+ Styles]\r\nFormat: Name, Fontname\r\nStyle: Default,方正准圆_GBK,55\r\nStyle: Up,@Other Font,20\r\n"
	tracks := el(mkvTracks, el(mkvTrack, el(mkvCodecID, []byte("V_MPEGH/ISO/HEVC")), el(mkvCodecInit, make([]byte, 90<<10))),
		el(mkvTrack, el(mkvCodecID, []byte("S_TEXT/ASS")), el(mkvCodecInit, []byte(style))))
	front := slices.Concat(seek, tracks)
	body := slices.Concat(front, el(mkvAttachments, fonts...), el(mkvCluster, bytes.Repeat([]byte("picture "), 9000)))
	return slices.Concat(head, el(mkvSegment, body)), len(head) + 12 + len(front)
}

func TestFilmFonts(t *testing.T) {
	gbk, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("方正准圆_GBK"))
	round := sfntOf(5<<20, nameRec{3, 3, 4, gbk}, nameRec{1, 0, 1, []byte("FZZhunYuan-M02")})
	other := sfntOf(9<<20, nameRec{3, 1, 1, utf16be("Other Font")}, nameRec{3, 1, 2, utf16be("Regular")})
	film, at := filmOf(attached("a.TTF", round), attached("cover.jpg", make([]byte, 9000)), attached("很长的名字.otf", other))
	small, _ := filmOf(attached("a.ttf", round))
	var asked []string
	fail := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Header.Get("Range"))
		if r.URL.Path == "/whole" { // knows no ranges
			_, _ = w.Write(film)
			return
		}
		b := map[string][]byte{"/film": film, "/small": small, "/text": bytes.Repeat([]byte("no film"), 90000)}[r.URL.Path]
		if fail > 0 && strings.HasPrefix(r.Header.Get("Range"), "bytes="+strconv.Itoa(len(film)-60000)) {
			fail--
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
	}))
	defer srv.Close()
	g, err := StartGateway(store.NewManagerAt(t.TempDir(), t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	ctx := context.Background()
	for _, p := range []string{"/small", "/text", "/whole", "/none"} {
		if light, f, _ := g.LightFilm(ctx, store.MountServer{}, srv.URL+p); f != nil || light != "" || g.LightAddress(srv.URL+p) != srv.URL+p {
			t.Errorf("%s: %q", p, light)
		}
	}
	asked = nil
	u := srv.URL + "/film?PlaySessionId=7&x=1"
	light, f, err := g.LightFilm(ctx, store.MountServer{}, u)
	if err != nil || f == nil {
		t.Fatal(err)
	}
	if !f.Subtitles || !slices.Equal(f.Styles, []string{"方正准圆_GBK", "@Other Font"}) || len(asked) != 2 {
		t.Fatalf("%q, %d requests", f.Styles, len(asked))
	}
	get := func(u, rng string) (*http.Response, []byte) {
		cl := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		req, _ := http.NewRequest(http.MethodGet, u, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := cl.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, b
	}
	// The head has empty space where the fonts were, of the same length.
	resp, b := get(light, "bytes=0-")
	if resp.StatusCode != 206 || len(b) != len(film) || resp.Header.Get("Content-Range") != "bytes 0-"+strconv.Itoa(len(film)-1)+"/"+strconv.Itoa(len(film)) {
		t.Fatalf("%d, %d of %d bytes, %v", resp.StatusCode, len(b), len(film), resp.Header)
	}
	id, n, l, err := element(b[at:])
	if err != nil || id != 0xEC || int64(at+l)+n != f.to || !bytes.Equal(b[f.to:], film[f.to:]) || bytes.Contains(b[:at], []byte{0x19, 0x41, 0xA4, 0x69}) {
		t.Fatalf("%x %d %d %v", id, n, l, err)
	}
	if next, _, _, _ := element(film[f.to:]); next != mkvCluster {
		t.Fatalf("%x follows", next)
	}
	// A failure in between is asked again; pieces are right.
	fail = 2
	if _, p := get(light, "bytes=50000-60000"); !bytes.Equal(p, b[50000:60001]) {
		t.Fatal("a piece")
	}
	// Beyond the fonts: at the server itself; a reader beside the player
	// without its session.
	from := "bytes=" + strconv.FormatInt(f.to, 10) + "-"
	if resp, _ := get(light, from); resp.StatusCode != 302 || resp.Header.Get("Location") != u {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := get(g.LightAddress(u), from); resp.StatusCode != 302 || resp.Header.Get("Location") != srv.URL+"/film?x=1" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := get(light, "bytes="+strconv.Itoa(len(film))+"-"); resp.StatusCode != 416 {
		t.Fatal(resp.StatusCode)
	}
	// The fonts.
	fonts, err := f.Fonts(ctx)
	if err != nil || len(fonts) != 2 {
		t.Fatalf("%+v %v", fonts, err)
	}
	if x := fonts[0]; x.Name != "a.TTF" || !slices.Equal(x.Names, []string{"方正准圆_gbk", "fzzhunyuan-m02"}) || x.Key == "" || x.Key == fonts[1].Key {
		t.Fatalf("%+v", x)
	}
	if x := fonts[1]; x.Name != "很长的名字.otf" || !slices.Equal(x.Names, []string{FontKey(f.Styles[1])}) {
		t.Fatalf("%+v", x)
	}
	var out bytes.Buffer
	if err := f.Copy(ctx, &out, fonts[1]); err != nil || !bytes.Equal(out.Bytes(), other) {
		t.Fatal(err, out.Len())
	}
}

// Whatever a file holds, reading its head ends.
func FuzzFilmHead(f *testing.F) {
	film, _ := filmOf(attached("a.ttf", sfntOf(4000, nameRec{3, 1, 1, utf16be("A")})))
	f.Add(film[:4000])
	f.Fuzz(func(t *testing.T, b []byte) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		}))
		defer srv.Close()
		_, _ = readFilmFonts(context.Background(), srv.Client(), srv.URL)
		fontNames(b, int64(len(b)), func(at, n int64) ([]byte, error) { return b[at : at+n], nil })
	})
}
