package mpv

import (
	"math"
	"testing"
)

func TestDetectVrFormat(t *testing.T) {
	cases := []struct {
		name      string
		w, h      int
		title     string
		path      string
		keywords  []string
		auto2to1  bool
		wantOn    bool
		wantGeom  string
		wantSt    string
		wantEye   string
		wantFish  float64
	}{
		{
			name:     "plain 16:9 movie stays 2D",
			w:        3840, h: 2160,
			title:    "Interstellar.2014.2160p.mkv",
			wantOn:   false,
			wantGeom: "flat",
		},
		{
			name:     "untagged 2:1 Univisium cinema stays 2D by default",
			w:        3840, h: 1920,
			title:    "Stranger Things S04E01.mkv",
			wantOn:   false,
			wantGeom: "flat",
		},
		{
			name:     "untagged 2:1 high-res triggers VR180 when auto2to1 enabled",
			w:        7680, h: 3840,
			title:    "sample.mp4",
			auto2to1: true,
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "left",
		},
		{
			name:     "VR180 SBS tag",
			w:        7680, h: 3840,
			title:    "Demo_180_LR.mp4",
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "left",
		},
		{
			name:     "right-left swaps default eye to right",
			w:        7680, h: 3840,
			title:    "Demo_180_RL.mp4",
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "right",
		},
		{
			name:     "MKX200 fisheye detects 200 degree lens",
			w:        7680, h: 3840,
			title:    "Clip_MKX200.mp4",
			wantOn:   true,
			wantGeom: "fisheye",
			wantSt:   "sbs",
			wantEye:  "left",
			wantFish: 200,
		},
		{
			name:     "360 top-bottom",
			w:        4096, h: 4096,
			title:    "SpaceWalk_360_TB.mp4",
			wantOn:   true,
			wantGeom: "360",
			wantSt:   "tb",
			wantEye:  "left",
		},
		{
			name:     "unambiguous 4:1 shape detects 360 SBS",
			w:        7680, h: 1920,
			title:    "plain_name.mp4",
			wantOn:   true,
			wantGeom: "360",
			wantSt:   "sbs",
			wantEye:  "left",
		},
		{
			name:     "VR folder path triggers VR180 SBS",
			w:        5760, h: 2880,
			title:    "Episode 1",
			path:     "smb://nas/videos/VR/clip.mp4",
			wantOn:   true,
			wantGeom: "180",
			wantSt:   "sbs",
			wantEye:  "left",
		},
		{
			name:     "custom regex keyword matches",
			w:        5760, h: 2880,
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
