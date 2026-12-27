package vfs

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

// A film in a folder of its own, a thousand times: all are found. A small
// library folder leaves its part of the limit to the next.
func TestScanFindsFilmsInFolders(t *testing.T) {
	dir := t.TempDir()
	put := func(p string) {
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("small/a.mkv")
	for i := range 1000 {
		put(fmt.Sprintf("films/%c/Film %04d (2001)/Film %04d (2001).mkv", 'A'+i%26, i, i))
	}
	srv := store.MountServer{ID: "s", Protocol: "本地", Address: dir, LibraryPaths: []string{"/small", "/films"}}
	items, gaps, err := ScanGaps(srv, "", 1100)
	if err != nil || len(gaps) != 0 || len(items) != 1001 {
		t.Fatalf("%d items, %d gaps, %v", len(items), len(gaps), err)
	}
}
