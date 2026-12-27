package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/jxr"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/shot"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// ScreenshotResult says what became of a screenshot: the file it was saved
// to (if any), whether it is on the clipboard, or that saving was
// cancelled.
type ScreenshotResult struct {
	Path      string `json:"path,omitempty"`
	Copied    bool   `json:"copied"`
	Cancelled bool   `json:"cancelled,omitempty"`
}

// PlayerScreenshotFormats lists the formats a screenshot can be saved in
// here: JPEG XR needs Windows, AVIF an mpv built with an AV1 encoder.
func (a *AppAPI) PlayerScreenshotFormats() []string {
	out := []string{"png", "jpg"}
	if jxr.Supported {
		out = append(out, "jxr")
	}
	if a.mpv.CanAVIF() {
		out = append(out, "avif")
	}
	return out
}

// shotFormat is the format set, or what comes closest to it here: the
// setting follows the account to computers that lack it.
func shotFormat(want string, have []string) string {
	has := func(f string) bool {
		for _, h := range have {
			if h == f {
				return true
			}
		}
		return false
	}
	if has(want) {
		return want
	}
	if want == "jxr" && has("avif") { // the other one that keeps HDR
		return "avif"
	}
	return "png"
}

// frameShot is one frame on its way to a file and the clipboard. Both come
// from the same grab, so they show the same picture.
type frameShot struct {
	format string // png, jpg, jxr or avif
	tmp    string // the grab, a PNG
	data   []byte // its bytes
	pic    *shot.Picture
	avif   func(f shot.YUV, out string) error
}

// grabFrame takes the current frame. An HDR film is grabbed in HDR when the
// format keeps it, and also on an HDR display: the player's tone mapping is
// set up for that display there, and an SDR picture made with it would be
// burnt out. Else mpv maps the frame itself, just as it shows it.
func (a *AppAPI) grabFrame(format string, copyIt bool) (*frameShot, error) {
	dir := filepath.Join(os.TempDir(), "myplayergo-shots")
	_ = os.MkdirAll(dir, 0o755)
	f, err := os.CreateTemp(dir, "frame-*.png")
	if err != nil {
		return nil, err
	}
	s := &frameShot{format: format, tmp: f.Name(), avif: a.mpv.WriteAVIF}
	_ = f.Close()
	picture, display := a.mpv.ShotHDR()
	hdr := picture && (display || format == "jxr" || format == "avif")
	// Only an SDR grab is ever kept as it is.
	quick := hdr || format != "png" && !copyIt
	if err = a.mpv.Grab(s.tmp, hdr, quick); err == nil {
		s.data, err = os.ReadFile(s.tmp)
	}
	if err != nil {
		s.done()
		return nil, err
	}
	return s, nil
}

func (s *frameShot) done() { _ = os.Remove(s.tmp) }

// picture is the grab decoded.
func (s *frameShot) picture() (*shot.Picture, error) {
	if s.pic == nil {
		p, err := shot.Read(s.data)
		if err != nil {
			return nil, err
		}
		s.pic = p
	}
	return s.pic, nil
}

// png is the frame as an ordinary picture, for the clipboard and PNG files.
func (s *frameShot) png() ([]byte, error) {
	if _, trc := shot.Colours(s.data); !shot.IsHDR(trc) {
		return s.data, nil
	}
	p, err := s.picture()
	if err != nil {
		return nil, err
	}
	return shot.PNG(p.SDR())
}

// file is the frame in its format.
func (s *frameShot) file() ([]byte, error) {
	if s.format == "png" {
		return s.png()
	}
	p, err := s.picture()
	if err != nil {
		return nil, err
	}
	switch s.format {
	case "jpg":
		return shot.JPEG(p.SDR())
	case "jxr":
		return jxr.Encode(p.JXR())
	}
	out := strings.TrimSuffix(s.tmp, ".png") + ".avif"
	defer os.Remove(out)
	if err := s.avif(p.YUV(), out); err != nil {
		return nil, err
	}
	return os.ReadFile(out)
}

// shotName names a screenshot by the film and its time, "片名 00-53-12":
// something every file system takes, short enough for a number behind it.
// What has no time (live television) gets the date, a picture its name.
func shotName(s mpv.LiveSnapshot, now time.Time) string {
	title := strings.ToValidUTF8(s.Title, "")
	if vfs.IsMediaFile(title) { // a file's name
		title = strings.TrimSuffix(title, filepath.Ext(title))
	}
	title = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, title)
	const most = 120 // bytes; names may have 255, encrypted folders 143
	if len(title) > most {
		cut := most
		for !utf8.RuneStart(title[cut]) {
			cut--
		}
		title = title[:cut]
	}
	title = strings.TrimLeft(strings.TrimSpace(title), ". ")
	if title = sanitizeName(title); strings.Trim(title, "_- ") == "" {
		title = "MyPlayerGO"
	}
	switch {
	case s.Image:
		return title
	case s.Duration <= 0 || s.TimePos < 0:
		return title + " " + now.Format("20060102-150405")
	}
	t := int(s.TimePos)
	return fmt.Sprintf("%s %02d-%02d-%02d", title, t/3600, t/60%60, t%60)
}

// writeNew writes a file under a name nothing has yet: p, or p with a
// number.
func writeNew(p string, data []byte) (string, error) {
	for range 100 {
		out := uniquePath(p, nil)
		f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue // somebody was faster
		}
		if err != nil {
			return "", err
		}
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(out)
			return "", err
		}
		return out, nil
	}
	return "", os.ErrExist
}

func (a *AppAPI) shotDir() string {
	if dir := expandUserPath(a.store.Snapshot().Settings.ScreenshotFolder); dir != "" {
		return dir
	}
	return defaultShotDir()
}

// shotToFolder saves the current frame straight into the screenshot folder.
func (a *AppAPI) shotToFolder(s mpv.LiveSnapshot) (string, error) {
	format := shotFormat(a.store.Snapshot().Settings.ScreenshotFormat, a.PlayerScreenshotFormats())
	name := shotName(s, time.Now()) + "." + format
	dir := a.shotDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	frame, err := a.grabFrame(format, false)
	if err != nil {
		return "", err
	}
	defer frame.done()
	data, err := frame.file()
	if err != nil {
		return "", err
	}
	return writeNew(filepath.Join(dir, name), data)
}

// PlayerScreenshot takes the current frame (with subtitles) the way the
// settings say: onto the clipboard, into a file chosen each time, or
// straight into a folder; the two saving modes copy it too unless turned
// off. The clipboard always gets an ordinary picture. The frame is grabbed
// first, so a save dialog doesn't move it on.
func (a *AppAPI) PlayerScreenshot() (ScreenshotResult, error) {
	s := a.store.Snapshot().Settings
	mode, format := s.ScreenshotMode, "png"
	saving := mode == "saveas" || mode == "folder"
	if saving {
		format = shotFormat(s.ScreenshotFormat, a.PlayerScreenshotFormats())
	}
	copyIt := !saving || s.ScreenshotCopy
	name := shotName(withAudio(a.mpv.Snapshot()), time.Now()) + "." + format
	frame, err := a.grabFrame(format, copyIt)
	if err != nil {
		return ScreenshotResult{}, errors.New(i18n.T("shot.err.failedDetail", err.Error()))
	}
	defer frame.done()
	var res ScreenshotResult
	if copyIt {
		if png, err := frame.png(); err == nil {
			res.Copied = mygo.Clipboard.WriteImage(png) == nil
		}
	}
	if !saving {
		if !res.Copied {
			return res, errors.New(i18n.T("shot.err.clipboard"))
		}
		return res, nil
	}
	dir := a.shotDir()
	if err := os.MkdirAll(dir, 0o755); err != nil && mode == "folder" {
		return res, errors.New(i18n.T("shot.err.folder"))
	}
	out := filepath.Join(dir, name)
	if mode == "saveas" {
		ps := a.playerShell()
		ps.mu.Lock()
		w := ps.win
		ps.mu.Unlock()
		out, err = mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:      w,
			Title:       i18n.T("dialog.saveShot.title"),
			DefaultPath: uniquePath(out, nil),
			Filters:     []mygo.FileFilter{{Name: i18n.T("dialog.saveShot.filter", strings.ToUpper(format)), Extensions: []string{format}}},
		})
		if err != nil || out == "" {
			res.Cancelled = true
			return res, nil
		}
	}
	data, err := frame.file()
	if err != nil {
		return res, errors.New(i18n.T("shot.err.saveDetail", err.Error()))
	}
	if mode == "folder" {
		out, err = writeNew(out, data)
	} else if strings.EqualFold(filepath.Ext(out), "."+format) {
		err = os.WriteFile(out, data, 0o644) // the dialog asked about a file there
	} else {
		out, err = writeNew(out+"."+format, data)
	}
	if err != nil {
		return res, errors.New(i18n.T("shot.err.saveDetail", err.Error()))
	}
	res.Path = out
	return res, nil
}
