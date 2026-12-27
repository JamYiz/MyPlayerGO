package mpv

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/shot"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/sysproc"
)

/* ---------- Screenshots ---------- */

// ShotHDR says whether the picture shown is HDR, and whether the display
// it goes to is.
func (c *Controller) ShotHDR() (picture, display bool) {
	hdr := func(g string) bool { return g == "pq" || g == "hlg" }
	raw, err := c.conn().call(time.Second, "get_property", "video-out-params/gamma")
	var g string
	if err == nil {
		_ = json.Unmarshal(raw, &g)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return hdr(strings.ToLower(g)), hdr(c.targetGamma)
}

// Grab saves the current frame, in the film's size and with subtitles and
// shaders, as a PNG: mapped to sRGB, or with hdr in the film's own colours
// (PQ or HLG, said in the file). quick leaves it uncompressed, for a file
// that is only read again: a 4K frame takes 0.3 s instead of 3.
func (c *Controller) Grab(path string, hdr, quick bool) error {
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	cc := c.conn()
	if cc == nil {
		return errNotConnected
	}
	c.shotMu.Lock()
	defer c.shotMu.Unlock()
	// mpv picks the colours by this option, not by the file's name: with
	// "jpg" they are sRGB, with "png" the film's.
	format, level, filter := "jpg", 7, 5
	if hdr {
		format = "png"
	}
	if quick {
		level, filter = 0, 0
	}
	for _, o := range []struct {
		name string
		v    any
	}{{"screenshot-format", format}, {"screenshot-tag-colorspace", true}, {"screenshot-png-compression", level}, {"screenshot-png-filter", filter}} {
		if _, err := cc.call(2*time.Second, "set_property", o.name, o.v); err != nil {
			return err
		}
	}
	// 明亮 / 动态 lift the picture by the display's signal: on an SDR display
	// the shader would take the film's PQ for gamma. It pauses for the grab.
	c.mu.Lock()
	lifted := hdr && c.shOpts["taOn"] == "1" && c.shOpts["taPQ"] != "1"
	c.mu.Unlock()
	if lifted {
		_ = c.setShaderOpts(map[string]string{"taOn": "0"})
		defer func() {
			c.mu.Lock()
			c.toneSent = ""
			c.mu.Unlock()
			c.applyTone()
		}()
	}
	_, err := cc.call(15*time.Second, "screenshot-to-file", path, "subtitles")
	return err
}

var avifEncoders sync.Map // exe path -> []string

// avifEncodersOf are the AV1 encoders of an mpv that can write AVIF, the
// steadier first. (libaom crashes now and then in the Windows build, which
// is also why the player itself never writes AVIF.)
func avifEncodersOf(exe string) []string {
	if exe == "" {
		return nil
	}
	if v, ok := avifEncoders.Load(exe); ok {
		return v.([]string)
	}
	list := func(opt string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, append([]string{"--no-config", opt}, NoMediaControls()...)...)
		sysproc.Background(cmd, true, 0)
		out, _ := cmd.Output()
		return string(out)
	}
	found := parseAVIFEncoders(list("--of=help"), list("--ovc=help"))
	avifEncoders.Store(exe, found)
	return found
}

func parseAVIFEncoders(muxers, encoders string) []string {
	has := func(text, opt string) bool {
		for l := range strings.Lines(text) {
			if f := strings.Fields(l); len(f) > 0 && f[0] == opt {
				return true
			}
		}
		return false
	}
	found := []string{}
	if !has(muxers, "--of=avif") {
		return found
	}
	for _, e := range []string{"libsvtav1", "libaom-av1"} {
		if has(encoders, "--ovc="+e) {
			found = append(found, e)
		}
	}
	return found
}

// CanAVIF says whether this mpv writes AVIF.
func (c *Controller) CanAVIF() bool { return len(avifEncodersOf(c.mpvExe)) > 0 }

// avifArgs turn the raw frame in (shot.YUV) into the AVIF out. Nothing is
// converted on the way: mpv would bend the tones to another gamma.
func avifArgs(encoder, in, out string, f shot.YUV) []string {
	opts := "crf=8,preset=8"
	if encoder == "libaom-av1" {
		opts = "usage=allintra,crf=8,cpu-used=8"
	}
	n := strconv.Itoa
	args := []string{
		"--no-config", "--no-audio", "--sid=no", "--msg-level=all=error", "--frames=1",
		"--demuxer=rawvideo", "--demuxer-rawvideo-mp-format=yuv420p10",
		"--demuxer-rawvideo-w=" + n(f.W), "--demuxer-rawvideo-h=" + n(f.H),
		"--vf=format=colorlevels=full",
		"--ovc=" + encoder,
		"--ovcopts=" + opts + ",color_primaries=" + n(f.Primaries) + ",color_trc=" + n(f.Transfer) + ",colorspace=" + n(f.Matrix),
		"--of=avif", "--o=" + out,
	}
	return append(append(args, NoMediaControls()...), "--", in)
}

// WriteAVIF makes the AVIF out, in a process of its own: an encoder that
// fails takes no player with it.
func (c *Controller) WriteAVIF(f shot.YUV, out string) error {
	in := out + ".yuv"
	defer os.Remove(in)
	if err := os.WriteFile(in, f.Pix, 0o600); err != nil {
		return err
	}
	err := errors.New("no AV1 encoder")
	for _, e := range avifEncodersOf(c.mpvExe) {
		_ = os.Remove(out)
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		cmd := exec.CommandContext(ctx, c.mpvExe, avifArgs(e, in, out, f)...)
		sysproc.Background(cmd, true, sysproc.BelowNormalPriority)
		err = cmd.Run()
		cancel()
		if err == nil {
			if st, serr := os.Stat(out); serr == nil && st.Size() > 0 {
				return nil
			}
			err = errors.New("nothing written")
		}
	}
	return err
}
