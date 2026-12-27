package mpv

import (
	"strings"
	"testing"
)

func TestSpdifWatch(t *testing.T) {
	var w spdifWatch
	for range 5 {
		if g := w.next("spdif-eac3", true); g != "" {
			t.Fatal("it plays", g)
		}
	}
	// One look between two states says nothing.
	if g := w.next("spdif-eac3", false) + w.next("spdif-eac3", true) + w.next("spdif-eac3", false) + w.next("floatp", false) + w.next("spdif-eac3", false); g != "" {
		t.Fatal(g)
	}
	if g := w.next("spdif-eac3", false); g != "eac3" {
		t.Fatalf("stuck: %q", g)
	}
	if l := spdifWithout(w.refused); strings.Contains(l, "eac3") || !strings.HasPrefix(l, "ac3,dts") {
		t.Error(l)
	}
	if g := w.next("spdif-eac3", false) + w.next("spdif-eac3", false); g != "" {
		t.Error("given up twice")
	}
	for f, c := range spdifFormats {
		if !strings.Contains(","+"ac3,eac3,dts,dts-hd,truehd"+",", ","+c+",") {
			t.Error(f, c)
		}
	}
}
