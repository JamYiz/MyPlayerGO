package mpv

import (
	"slices"
	"strings"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/shot"
)

func TestParseAVIFEncoders(t *testing.T) {
	const muxers = "Available output formats:\n  --of=avi           AVI\n  --of=avif          AVIF\n"
	const windows = "  --ovc=libaom-av1   libaom AV1\n  --ovc=libsvtav1    SVT-AV1\n  --ovc=av1_nvenc    NVENC\n"
	if got := parseAVIFEncoders(muxers, windows); !slices.Equal(got, []string{"libsvtav1", "libaom-av1"}) {
		t.Error(got)
	}
	// The Linux build has no AV1 encoder; another may lack the container.
	if got := parseAVIFEncoders(muxers, "  --ovc=libjxl  JPEG XL\n"); len(got) != 0 {
		t.Error(got)
	}
	if got := parseAVIFEncoders("  --of=avi  AVI\n", windows); len(got) != 0 {
		t.Error(got)
	}
	if got := avifEncodersOf(""); len(got) != 0 {
		t.Error(got)
	}
}

func TestAVIFArgs(t *testing.T) {
	got := strings.Join(avifArgs("libsvtav1", "in.yuv", "out.avif", shot.YUV{W: 64, H: 32, Primaries: 9, Transfer: 16, Matrix: 9}), " ")
	for _, want := range []string{"rawvideo-w=64", "rawvideo-h=32", "colorlevels=full", "crf=8,preset=8,color_primaries=9,color_trc=16,colorspace=9", "--of=avif --o=out.avif", "-- in.yuv"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
}
