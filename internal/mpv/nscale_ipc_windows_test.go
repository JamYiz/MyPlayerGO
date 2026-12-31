package mpv

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/shaders"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/winx"
)

// TestNScaleIPC plays films in a real mpv in a window that is never shown,
// and follows NScale through sizes, films and a shader the card refuses.
// Opt-in: MPG_MPV_IT=1, MPG_MPV_EXE, MPG_NSCALE_DIR (the published shaders),
// MPG_NSCALE_SDR (a 1280x720 film) and MPG_NSCALE_HDR (another size, HDR10);
// MPG_NSCALE_SLOW, a playback speed the card can't keep up with.
func TestNScaleIPC(t *testing.T) {
	exe, from := os.Getenv("MPG_MPV_EXE"), os.Getenv("MPG_NSCALE_DIR")
	sdr, hdr := os.Getenv("MPG_NSCALE_SDR"), os.Getenv("MPG_NSCALE_HDR")
	if os.Getenv("MPG_MPV_IT") != "1" || exe == "" || from == "" || sdr == "" || hdr == "" {
		t.Skip("set MPG_MPV_IT=1, MPG_MPV_EXE, MPG_NSCALE_DIR, MPG_NSCALE_SDR and MPG_NSCALE_HDR")
	}
	root := t.TempDir()
	sp, err := shaders.EnsureRuntimeAssets(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(NScaleDir(filepath.Join(root, "data")), os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
	host, err := winx.NewHiddenHost(2560, 1440)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	user32 := windows.NewLazySystemDLL("user32.dll")
	resize := func(w, h int) {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		was, _, _ := user32.NewProc("SetThreadDpiAwarenessContext").Call(^uintptr(3))
		defer user32.NewProc("SetThreadDpiAwarenessContext").Call(was)
		user32.NewProc("SetWindowPos").Call(host.HWND(), 0, 0, 0, uintptr(w), uintptr(h), 0x16)
	}
	pipe, cleanup := ipcAddress("nscale-test", 0)
	defer cleanup()
	args := append([]string{"--no-config", "--gpu-shader-cache-dir=" + filepath.Join(root, "shaders"), "--vo=gpu-next", "--hwdec=d3d11va", "--ao=null", "--no-audio", "--loop-file=inf",
		"--target-colorspace-hint=no", "--input-ipc-server=" + pipe, "--glsl-shaders-append=" + sp.ToneAdjust, "--glsl-shaders-append=" + sp.IslandBlur}, gpuAPIArgs()...)
	cmd := exec.Command(exe, append(append(args, windowArgs(host.HWND())...), sdr)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }() // our own process only
	dial := func() *cmdConn {
		f, err := dialIPC(pipe, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return newCmdConn(f)
	}
	cc, probe := dial(), dial()
	defer cc.close()
	defer probe.close()
	c := &Controller{portableRoot: root, shaderPaths: sp, cmdc: cc, pipe: pipe, mpvExe: exe}
	ef, err := dialIPC(pipe, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := newEventConn(ef, []string{"osd-dimensions"})
	if err != nil {
		t.Fatal(err)
	}
	defer ec.close()
	go ec.loop(c.onEvent)
	c.mu.Lock()
	c.snap.Playing, c.snap.Speed = true, 1
	c.mu.Unlock()

	list := func() (own []string) {
		raw, _ := probe.call(5*time.Second, "get_property", "glsl-shaders")
		var l []string
		_ = json.Unmarshal(raw, &l)
		for _, p := range l {
			if isAnime4KPath(c.nscaleCache(), p) {
				own = append(own, filepath.Base(p))
			}
		}
		return own
	}
	runs := func() bool {
		raw, _ := probe.call(20*time.Second, "get_property", "vo-passes")
		on, _ := nscalePasses(raw)
		return on
	}
	// until waits for ok, and says how long mpv's drawing stood still meanwhile.
	until := func(what string, ok func() bool) time.Duration {
		t.Helper()
		var worst time.Duration
		for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			at := time.Now()
			_ = runs()
			worst = max(worst, time.Since(at))
			if ok() {
				t.Logf("%s: %v, stood still %v at most", what, list(), worst.Round(time.Millisecond))
				return worst
			}
		}
		n := &c.enhRun().nscale
		raw, _ := probe.call(time.Second, "get_property", "video-out-params")
		t.Fatalf("%s: never; list %v, off %q, osd %+v, next %+v, compiling %q, compiled %v, in %v\n%s", what, list(), c.Snapshot().NScaleOff, c.osd, n.next, n.compiling, n.compiled, n.in, raw)
		return 0
	}
	has := func(name string) func() bool {
		return func() bool { return slices.Contains(list(), name) && runs() }
	}
	time.Sleep(1500 * time.Millisecond)

	if err := c.ApplyEnhance(Enhance{NScale: "full"}); err != nil {
		t.Fatal(err)
	}
	if d := until("full model", has("nscale-1.0-sdr-1280x720-2560x1440.glsl")); d > 700*time.Millisecond {
		t.Errorf("the picture stood still for %v", d)
	}

	// Dragging: the list stays, whatever the size.
	before := list()
	for w := 2500; w > 1900; w -= 30 {
		resize(w, w*9/16)
		time.Sleep(60 * time.Millisecond)
		if now := list(); !slices.Equal(now, before) {
			t.Fatalf("while dragging: %v", now)
		}
	}
	resize(1920, 1080)
	until("at rest", has("nscale-1.0-sdr-1280x720-1920x1080.glsl"))
	before = list()
	resize(2560, 1440)
	until("back", runs)
	if now := list(); !slices.Equal(now, before) {
		t.Errorf("a size it had before: %v", now)
	}
	resize(1300, 731)
	until("hardly larger than the film", func() bool { return !runs() })

	resize(2560, 1440)
	if _, err := cc.call(5*time.Second, "loadfile", hdr); err != nil {
		t.Fatal(err)
	}
	until("an HDR film", func() bool {
		l := list()
		return len(l) == 1 && strings.Contains(l[0], "-hdr10-") && runs()
	})
	if err := c.ApplyEnhance(Enhance{NScale: "fast"}); err != nil {
		t.Fatal(err)
	}
	until("Fast", func() bool {
		l := list()
		return len(l) == 1 && strings.HasPrefix(l[0], "nscale-fast-") && runs()
	})
	c.syncShaders()
	time.Sleep(700 * time.Millisecond)
	if l := list(); len(l) != 1 {
		t.Errorf("after the controller's own list: %v", l)
	}

	if err := c.ApplyEnhance(Enhance{}); err != nil {
		t.Fatal(err)
	}
	until("off", func() bool { return len(list()) == 0 && !runs() })

	// A shader the card refuses: out again, and said so.
	es, _ := os.ReadDir(c.nscaleCache())
	for _, e := range es {
		if name := e.Name(); strings.HasPrefix(name, "nscale-1.0-hdr10-") {
			raw, _ := os.ReadFile(filepath.Join(c.nscaleCache(), name))
			text := strings.ReplaceAll(string(raw), "OUTPUT.w 2560 = * OUTPUT.h 1440", "OUTPUT.w 2400 = * OUTPUT.h 1350")
			text = strings.Replace(text, "void hook(){", "void hook(){nonsense;", 1)
			if err := os.WriteFile(filepath.Join(c.nscaleCache(), strings.Replace(name, "2560x1440", "2400x1350", 1)), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	resize(2400, 1350)
	time.Sleep(time.Second)
	if err := c.ApplyEnhance(Enhance{NScale: "full"}); err != nil {
		t.Fatal(err)
	}
	until("refused", func() bool { return c.Snapshot().NScaleOff == "failed" && len(list()) == 0 })
	if n := c.Snapshot().Notice; n == nil || n.Text == "" {
		t.Error("nothing was said")
	}
	if err := c.ApplyEnhance(Enhance{}); err != nil {
		t.Fatal(err)
	}
	if off := c.Snapshot().NScaleOff; off != "" {
		t.Errorf("off, and still %q", off)
	}

	// Too much for the card: MPG_NSCALE_SLOW is a speed that is.
	speed, _ := strconv.ParseFloat(os.Getenv("MPG_NSCALE_SLOW"), 64)
	if speed <= 0 {
		return
	}
	resize(2560, 1440)
	if _, err := cc.call(time.Second, "set_property", "speed", speed); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.snap.Speed = speed
	c.mu.Unlock()
	if err := c.ApplyEnhance(Enhance{NScale: "full"}); err != nil {
		t.Fatal(err)
	}
	until("too slow", func() bool { return c.Snapshot().NScaleOff == "slow" && len(list()) == 0 })
	// At its own speed the same film is tried again.
	_, _ = cc.call(time.Second, "set_property", "speed", 1)
	c.mu.Lock()
	c.snap.Speed = 1
	c.mu.Unlock()
	until("lighter again", func() bool { return c.Snapshot().NScaleOff == "" && runs() })
}
