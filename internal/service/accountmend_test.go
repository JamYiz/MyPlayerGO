package service

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

// The account's file was left half-written: the PCs that synced before put it
// right, each with what it knows, and one that joins doesn't touch it.
func TestAccountFileMended(t *testing.T) {
	wait := brokenAgain
	brokenAgain = 0
	defer func() { brokenAgain = wait }()
	dav, port := testDav(t)
	favs := func(pc *testPC, ids ...string) {
		_ = pc.a.store.Update(func(s *store.State) { s.FavoriteIDs = ids })
	}
	want := func(step string, pc *testPC, ids ...string) {
		t.Helper()
		got := slices.Clone(pc.a.store.Snapshot().FavoriteIDs)
		slices.Sort(got)
		if !slices.Equal(got, ids) {
			t.Fatalf("%s: %v, want %v", step, got, ids)
		}
	}
	a := newTestPC(t, "Alice", port)
	favs(a, "m1", "m2")
	a.sync(t)
	files := accountFiles(t, dav)
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	file := filepath.Join(dav, "shared", files[0])
	b := newTestPC(t, "Alice", port)
	_ = b.a.store.Update(func(s *store.State) { s.Profiles[0].SyncID = a.a.store.Snapshot().Profiles[0].SyncID })
	b.sync(t)
	want("joined", b, "m1", "m2")
	// B adds one, which A hasn't seen when the file breaks.
	favs(b, "m1", "m2", "m3")
	b.sync(t)
	whole, _ := os.ReadFile(file)
	for name, broken := range map[string][]byte{"half": whole[:len(whole)/2], "empty": {}} {
		if err := os.WriteFile(file, broken, 0o644); err != nil {
			t.Fatal(err)
		}
		// One that never synced can't know what was in it.
		c := newTestPC(t, "Alice", port)
		_ = c.a.store.Update(func(s *store.State) { s.Profiles[0].SyncID = a.a.store.Snapshot().Profiles[0].SyncID })
		c.run(func(x *AppAPI) {
			if _, err := x.AccountSyncNow(); err == nil {
				t.Fatalf("%s: a new PC took a broken file", name)
			}
		})
		if now, _ := os.ReadFile(file); len(now) != len(broken) {
			t.Fatalf("%s: a new PC wrote over it", name)
		}
		a.sync(t)
		b.sync(t)
		a.sync(t)
		want(name+", A", a, "m1", "m2", "m3")
		want(name+", B", b, "m1", "m2", "m3")
		if got := accountFiles(t, dav); len(got) != 1 {
			t.Fatalf("%s: files %v", name, got)
		}
	}
	// A removal made before the break stays one.
	favs(b, "m1", "m3")
	b.sync(t)
	_ = os.WriteFile(file, whole[:9], 0o644)
	a.sync(t)
	b.sync(t)
	a.sync(t)
	want("removed, A", a, "m1", "m3")
	want("removed, B", b, "m1", "m3")
}
