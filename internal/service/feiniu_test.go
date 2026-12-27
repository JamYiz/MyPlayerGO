package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/mpv"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// The history keeps a 飞牛影视 film at the server's address, without a
// token; the player gets the gateway's, of one version.
func TestFeiniuResolve(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/login") {
			_, _ = w.Write([]byte(`{"code":0,"data":{"token":"tok"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"guid":"film","media_guid":"file1"}}`))
	}))
	defer s.Close()
	a := &AppAPI{store: store.NewManager(t.TempDir())}
	srv := vfs.NormalizeServer(store.MountServer{ID: "fn", Protocol: vfs.Feiniu, Address: s.URL + "/v", Username: "u", Password: "p"})
	_ = a.store.Update(func(st *store.State) { st.Servers = []store.MountServer{srv} })
	gw, err := vfs.StartGateway(a.store)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	a.gateway = gw
	addr := s.URL + "/v/api/v1/media/range/default?item=film"
	req, err := a.resolvePlayable(mpv.PlayRequest{Path: addr, ServerID: "fn"})
	if err != nil || req.DisplayPath != addr || req.Path != gw.BaseURL+"/stream/feiniu/fn/file1?item=film" {
		t.Fatalf("resolved: %+v %v", req, err)
	}
	if store.StripMediaToken(addr) != addr || !a.playsRemote(req) {
		t.Fatal("the address changes, or counts as on this PC")
	}
}

// The same NAS on two PCs, one given with the web page's path and port.
func TestFeiniuIdentity(t *testing.T) {
	a := vfs.NormalizeServer(store.MountServer{ID: "1", Protocol: vfs.Feiniu, Address: "http://NAS:5666/v", Username: "a"})
	b := vfs.NormalizeServer(store.MountServer{ID: "2", Protocol: vfs.Feiniu, Scheme: "http", Host: "nas", Username: "b"})
	if serverIdentity(a) != "飞牛影视://nas:5666/" || serverIdentity(a) != serverIdentity(b) {
		t.Fatalf("%q and %q", serverIdentity(a), serverIdentity(b))
	}
}
