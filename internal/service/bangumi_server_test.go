package service

import (
	"github.com/WhiteBr1ck/MyPlayerGO/internal/bangumi"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
	"testing"
)

func TestBangumiLaterSeasonWithoutMapping(t *testing.T) {
	b := &bgmService{tables: &bangumi.Tables{Dir: t.TempDir()}}
	for _, n := range []int{0, 5, 8} {
		item := vfs.OutsideItem{Type: "Episode", Show: map[string]string{"bangumi": "123735"}, Season: 12, Episode: n}
		if r, ok := b.ofServer(item); ok || r.Subject != 0 {
			t.Errorf("S12E%02d returned a first-season reference: %+v, ok=%v", n, r, ok)
		}
	}
}
