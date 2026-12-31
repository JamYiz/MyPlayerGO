package mpv

import (
	"encoding/json"
	"math"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/shaders"
)

func TestDetectVrFormat(t *testing.T) {
	cases := []struct {
		name     string
		w, h     int
		title    string
		path     string
		keywords []string
		auto2to1 bool
		wantOn   bool
		wantGeom string
		wantSt   string
		wantEye  string
		wantFish float64
	}{
		{
			name: "plain 16:9 movie stays 2D",
			w:    3840, h: 2160,
			title:    "Interstellar.2014.2160p.mkv",
			wantOn:   false,
			wantGeom: "flat",
		},
		{
			name: "untagged 2:1 Univisium cinema stays 2D by default",
			w:    3840, h: 1920,
			title:    "Stranger Things S04E01.mkv",
			wantOn:   false,
			wantGeom: "flat",
		},
		{
			name: "untagged 2:1 high-res triggers VR180 when auto2to1 enabled",
			w:    7680, h: 3840,
			title:    "sample.mp4",
			auto2to1: true,
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "left",
		},
		{
			name: "VR180 SBS tag",
			w:    7680, h: 3840,
			title:    "Demo_180_LR.mp4",
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "left",
		},
		{
			name: "right-left swaps default eye to right",
			w:    7680, h: 3840,
			title:    "Demo_180_RL.mp4",
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "right",
		},
		{
			name: "MKX200 fisheye detects 200 degree lens",
			w:    7680, h: 3840,
			title:    "Clip_MKX200.mp4",
			wantOn:   true,
			wantGeom: "fisheye",
			wantSt:   "sbs",
			wantEye:  "left",
			wantFish: 200,
		},
		{
			name: "360 top-bottom",
			w:    4096, h: 4096,
			title:    "SpaceWalk_360_TB.mp4",
			wantOn:   true,
			wantGeom: "360",
			wantSt:   "tb",
			wantEye:  "left",
		},
		{
			name: "unambiguous 4:1 shape detects 360 SBS",
			w:    7680, h: 1920,
			title:    "plain_name.mp4",
			wantOn:   true,
			wantGeom: "360",
			wantSt:   "sbs",
			wantEye:  "left",
		},
		{
			name: "VR folder path triggers VR180 SBS",
			w:    5760, h: 2880,
			title:    "Episode 1",
			path:     "smb://nas/videos/VR/clip.mp4",
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "left",
		},
		{
			name: "custom regex keyword matches",
			w:    5760, h: 2880,
			title:    "DEMO-VR-001",
			keywords: []string{"re:demo-vr-\\d+"},
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "left",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DetectVrFormat(tc.w, tc.h, tc.title, tc.path, "", tc.keywords, tc.auto2to1, 100)
			if got.Enabled != tc.wantOn {
				t.Fatalf("Enabled=%v, want %v (%+v)", got.Enabled, tc.wantOn, got)
			}
			if got.Geometry != tc.wantGeom {
				t.Fatalf("Geometry=%q, want %q", got.Geometry, tc.wantGeom)
			}
			if tc.wantSt != "" && got.Stereo != tc.wantSt {
				t.Fatalf("Stereo=%q, want %q", got.Stereo, tc.wantSt)
			}
			if tc.wantEye != "" && got.Eye != tc.wantEye {
				t.Fatalf("Eye=%q, want %q", got.Eye, tc.wantEye)
			}
			if tc.wantFish > 0 && math.Abs(got.FisheyeFov-tc.wantFish) > 0.1 {
				t.Fatalf("FisheyeFov=%v, want %v", got.FisheyeFov, tc.wantFish)
			}
		})
	}
}

func TestVrModeNormalizedUnsupportedPair(t *testing.T) {
	// 180 + TB is not a supported packing; should normalize to 180 + SBS.
	m := VrMode{Enabled: true, Geometry: "180", Stereo: "tb", Eye: "right", Fov: 300}.Normalized(100)
	if !m.Enabled || m.Geometry != "180" || m.Stereo != "sbs" || m.Eye != "right" || m.Fov != VrMaxFovDeg {
		t.Fatalf("unexpected normalized mode: %+v", m)
	}
}

func TestVrCamDeltaOpt(t *testing.T) {
	got := vrCamDeltaOpt(VrMode{Fov: 90}, VrCamera{Yaw: 0.5, Pitch: -0.25, Roll: 0, Fov: 0})
	want := "vrFov=1.57080,vrYaw=0.50000,vrPitch=-0.25000,vrRoll=0.00000"
	if got != want {
		t.Fatalf("vrCamDeltaOpt = %q, want %q", got, want)
	}
}

func TestClampVrCamera180Limit(t *testing.T) {
	m180 := VrMode{Enabled: true, Geometry: "180", Stereo: "sbs", Fov: 100}
	clamped := clampVrCamera(VrCamera{Yaw: 2.4, Pitch: 0.2}, m180, 100, true)
	if math.Abs(clamped.Yaw-math.Pi/2) > 1e-6 {
		t.Fatalf("180° clamped yaw = %v, want pi/2", clamped.Yaw)
	}
	unclamped := clampVrCamera(VrCamera{Yaw: 2.4, Pitch: 0.2}, m180, 100, false)
	if math.Abs(unclamped.Yaw-2.4) > 1e-6 {
		t.Fatalf("180° unclamped yaw = %v, want 2.4", unclamped.Yaw)
	}

	mkx200 := VrMode{Enabled: true, Geometry: "fisheye", Stereo: "sbs", FisheyeFov: 200, Fov: 100}
	fish := clampVrCamera(VrCamera{Yaw: -2.5}, mkx200, 100, true)
	wantFish := -100.0 * math.Pi / 180.0
	if math.Abs(fish.Yaw-wantFish) > 1e-6 {
		t.Fatalf("MKX200 clamped yaw = %v, want %v", fish.Yaw, wantFish)
	}

	m360 := VrMode{Enabled: true, Geometry: "360", Stereo: "mono", Fov: 100}
	free := clampVrCamera(VrCamera{Yaw: 2.8}, m360, 100, true)
	if math.Abs(free.Yaw-2.8) > 1e-6 {
		t.Fatalf("360° yaw should not clamp: got %v", free.Yaw)
	}
}

func TestVrModeNormalizedRoll(t *testing.T) {
	m := VrMode{Enabled: true, Geometry: "180", Stereo: "sbs", Roll: 90}.Normalized(100)
	if m.Roll != VrMaxRollDeg {
		t.Fatalf("Roll = %v, want %v", m.Roll, VrMaxRollDeg)
	}
}

// Delay detection across the same path reopening as well as a manual
// switch to flat. Neither case can be detected by comparing filenames.
func TestVrStaleDetection(t *testing.T) {
	for _, manual := range []bool{false, true} {
		c := &Controller{source: PlayRequest{Path: "video.mp4"}}
		c.OnVrDetect = func(req PlayRequest, w, h int) *VrMode {
			if req.Path != "video.mp4" {
				t.Fatalf("detected %q", req.Path)
			}
			if manual {
				if err := c.SetVrMode(DefaultVrMode(100)); err != nil {
					t.Fatal(err)
				}
			} else {
				c.mu.Lock()
				c.resetVrForNewFileLocked()
				c.mu.Unlock()
			}
			return &VrMode{Enabled: true, Geometry: "360"}
		}
		if err := c.maybeDetectVr(1920, 960, 0); err != nil {
			t.Fatal(err)
		}
		if c.VrEnabled() || c.vr.epoch != 1 {
			t.Fatalf("stale detection applied (manual=%v)", manual)
		}
		if err := c.maybeDetectVr(1920, 960, 0); err != nil || c.vr.epoch != 1 {
			t.Fatalf("stale event: %v", err)
		}
	}
}

func TestVrCameraCoalescingAndReset(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	defer client.Close()
	commands := make(chan string, 4)
	release := make(chan struct{})
	done := make(chan struct{})
	defer close(done)
	go func() {
		dec, enc := json.NewDecoder(server), json.NewEncoder(server)
		first := true
		for {
			var req struct {
				ID      int64    `json:"request_id"`
				Command []string `json:"command"`
			}
			if dec.Decode(&req) != nil {
				return
			}
			if req.Command[0] != "disable_event" {
				select {
				case commands <- strings.Join(req.Command, " "):
				case <-done:
					return
				}
				if first {
					first = false
					select {
					case <-release:
					case <-done:
						return
					}
				}
			}
			if enc.Encode(map[string]any{"request_id": req.ID, "error": "success"}) != nil {
				return
			}
		}
	}()
	expect := func(part string) {
		t.Helper()
		select {
		case cmd := <-commands:
			if !strings.Contains(cmd, part) {
				t.Fatalf("want %s, got %s", part, cmd)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("missing %s", part)
		}
	}
	c := &Controller{cmdc: newCmdConn(client), vr: vrState{mode: VrMode{Enabled: true, Geometry: "360", Fov: 100}}}
	move := func(epoch uint64, yaw float64) {
		t.Helper()
		if err := c.SetVrCamera(VrCamera{Epoch: epoch, Yaw: yaw, Fov: 100}); err != nil {
			t.Fatal(err)
		}
	}
	move(0, 0.2)
	expect("vrYaw=0.20000")
	for i := 1; i <= 100; i++ {
		move(0, float64(i)/100)
	}
	close(release)
	expect("vrYaw=1.00000")
	if err := c.ResetVrCamera(); err != nil {
		t.Fatal(err)
	}
	expect("vrYaw=0.00000")
	move(0, 1.5)
	if cam := c.VrCamera(); cam.Yaw != 0 || cam.Epoch != 1 || cam.Epoch != c.Snapshot().VrEpoch {
		t.Fatalf("reset lost: %+v", cam)
	}
	move(1, 0.01)
	expect("vrYaw=0.01000")
}

func TestVrShaderOnDemand(t *testing.T) {
	root := t.TempDir()
	paths, err := shaders.EnsureRuntimeAssets(root)
	if err != nil {
		t.Fatal(err)
	}
	path := paths.VrProjection
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		dec, enc := json.NewDecoder(server), json.NewEncoder(server)
		var req struct {
			ID int64 `json:"request_id"`
		}
		for dec.Decode(&req) == nil {
			if enc.Encode(map[string]any{"request_id": req.ID, "error": "success"}) != nil {
				return
			}
		}
	}()
	c := &Controller{cmdc: newCmdConn(client), shaderPaths: paths, portableRoot: root}
	if err := c.syncShaders(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected no VR shader during flat playback, stat: %v", err)
	}

	// A failed write must leave flat playback usable and allow a retry.
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	on := VrMode{Enabled: true, Geometry: "360"}
	if err := c.SetVrMode(on); err == nil || c.VrEnabled() {
		t.Fatalf("expected failed activation and rollback, got %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	activate := func() string {
		t.Helper()
		if err := c.SetVrMode(on); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.SetVrMode(DefaultVrMode(100)); err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	want := activate()
	if !strings.Contains(want, "//!DESC MyPlayerGO VR") {
		t.Fatal("missing projection shader")
	}
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	activate()
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(stamp) {
		t.Fatalf("unchanged shader was not reused: %v, %v", info, err)
	}
	if err := os.WriteFile(path, []byte("old shader"), 0o644); err != nil {
		t.Fatal(err)
	}
	if activate() != want {
		t.Fatal("stale shader was not replaced")
	}
}

func TestVrActivationFailure(t *testing.T) {
	c := &Controller{cmdc: &cmdConn{turn: make(chan struct{}, 1)}, aspectMode: "fit"}
	c.shaderPaths.VrProjection = "vr-projection.glsl"
	if err := c.SetVrMode(VrMode{Enabled: true, Geometry: "360"}); err == nil {
		t.Fatal("expected IPC failure")
	}
	if s := c.Snapshot(); s.Vr.Enabled || s.Notice == nil || s.AspectMode != "fit" {
		t.Fatalf("failed rollback: %+v, notice %v", s.Vr, s.Notice)
	}
}
