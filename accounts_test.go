// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dhcgn/picture-frame-control/internal/account"
	"github.com/dhcgn/picture-frame-control/internal/frameo"
	"github.com/dhcgn/picture-frame-control/internal/frameo/frameotest"
	"github.com/dhcgn/picture-frame-control/internal/frameo/pb"
	"github.com/dhcgn/picture-frame-control/internal/store"
	"github.com/dhcgn/picture-frame-control/internal/syncplan"
)

// fakeAccount is an Immich with one user, one album and photos in it, each
// "<id> <checksum> <day of June 2024>". It turns away any key but its own.
func fakeAccount(t *testing.T, user, key, album string, photos ...string) *httptest.Server {
	t.Helper()
	var items []string
	for _, p := range photos {
		f := strings.Fields(p)
		items = append(items, fmt.Sprintf(`{"id":%q,"type":"IMAGE","checksum":%q,"fileCreatedAt":"2024-06-%sT10:00:00.000Z","originalFileName":"%s.jpg"}`, f[0], f[1], f[2], f[0]))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/server/version" {
			_, _ = w.Write([]byte(`{"major":3,"minor":4,"patch":0}`))
			return
		}
		if r.Header.Get("x-api-key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/users/me":
			_, _ = fmt.Fprintf(w, `{"name":%q}`, user)
		case r.URL.Path == "/api/albums":
			_, _ = fmt.Fprintf(w, `[{"id":"%s-album","albumName":%q,"assetCount":3}]`, key, album)
		case r.URL.Path == "/api/tags":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/api/search/statistics" || r.URL.Path == "/api/search/metadata":
			var q struct {
				Filter struct {
					Type     struct{ In []string }
					AlbumIDs struct{ Any []string }
				}
			}
			_ = json.NewDecoder(r.Body).Decode(&q)
			if !slices.Equal(q.Filter.AlbumIDs.Any, []string{key + "-album"}) {
				t.Errorf("%s was asked for the albums %v", user, q.Filter.AlbumIDs.Any)
			}
			if r.URL.Path == "/api/search/metadata" {
				_, _ = fmt.Fprintf(w, `{"assets":{"items":[%s],"nextCursor":null}}`, strings.Join(items, ","))
			} else if slices.Contains(q.Filter.Type.In, "IMAGE") {
				_, _ = fmt.Fprintf(w, `{"total":%d}`, len(items))
			} else {
				_, _ = w.Write([]byte(`{"total":0}`))
			}
		case strings.HasSuffix(r.URL.Path, "/thumbnail"):
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("\xff\xd8\xff" + user + r.URL.Path))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestTwoAccounts goes through the life of a second account: added, assigned,
// synced, its server off, moved up, its key rejected, and removed.
func TestTwoAccounts(t *testing.T) {
	anna := fakeAccount(t, "Anna", "ka", "Garden", "a1 one 01", "a2 both 02")
	ben := fakeAccount(t, "Ben", "kb", "Garden", "b1 both 02", "b2 two 03")

	frame := frameotest.New()
	frame.ListType, frame.DeleteType = frameo.TypeGetAllMediaMetaData, frameo.TypeDeleteMedia
	frame.LiveLibrary = true // lists what it got
	frames, st, f := withFakeFrame(t, frame)
	dir := t.TempDir()
	im := &ImmichService{store: st}
	s := &SyncService{store: st, frames: frames, immich: im, dataDir: dir, cacheDir: dir, emit: func(string, any) {}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(im.AddAccount(ctx, anna.URL+"/", "ka", ""))
	must(im.AddAccount(ctx, ben.URL, "kb", "Ben's photos"))
	if im.AddAccount(ctx, ben.URL, "kb", "") == nil {
		t.Error("the same account was added twice")
	}
	if im.AddAccount(ctx, ben.URL, "wrong", "") == nil {
		t.Error("an account with a rejected key was added")
	}
	accounts := im.Accounts()
	if len(accounts) != 2 || accounts[0].ID != account.Main || accounts[0].Name != "Anna" || accounts[1].Name != "Ben's photos" || accounts[1].User != "Ben" {
		t.Fatalf("Accounts = %+v", accounts)
	}
	two := accounts[1].ID

	sources := func(id string) AccountSources {
		t.Helper()
		l, err := im.Sources(ctx, id)
		must(err)
		return l
	}
	benAlbum := account.Ref("kb-album", two)
	if l := sources(account.Main); l.State != stateOK || l.Sources[0].ID != "ka-album" {
		t.Fatalf("Anna's sources = %+v", l)
	}
	if l := sources(two); l.State != stateOK || l.Sources[0].ID != benAlbum || l.Sources[0].Count != 2 {
		t.Fatalf("Ben's sources = %+v", l)
	}
	must(im.SetSources(f.ID, []string{"ka-album", benAlbum}, nil))
	must(st.UpdateFrame(f.ID, func(f *store.Frame) { f.Caption = "album" }))
	if sel, err := im.Preview(ctx, []string{"ka-album", benAlbum}, nil); err != nil || sel.Images != 4 {
		t.Errorf("Preview counts %+v, %v; want 4 images, the shared one twice", sel, err)
	}

	preview := func() FramePlan { t.Helper(); return s.Preview(ctx, []string{f.ID})[0] }
	expect := func(when string, keep, send, del int) FramePlan {
		t.Helper()
		p := preview()
		if p.Error != "" || p.Keep != keep || p.Send != send || p.Delete != del {
			t.Fatalf("%s: %+v; want %d kept, %d sent, %d deleted", when, p, keep, send, del)
		}
		return p
	}
	suppliers := func() (out []string) {
		m, err := syncplan.Load(s.manifestPath(f.ID))
		must(err)
		for _, e := range m.Entries {
			out = append(out, e.AssetID)
		}
		slices.Sort(out)
		return out
	}

	p := expect("first", 0, 3, 0)
	if p.Duplicates != 1 || len(p.Accounts) != 2 || p.Accounts[0].Photos != 2 || p.Accounts[1].Photos != 1 {
		t.Errorf("first: %+v; want 2 from Anna, 1 from Ben, 1 in both", p)
	}
	run := func(rf RunFrame) FrameResult {
		t.Helper()
		rf.FrameID = f.ID
		res, err := s.Run(ctx, []RunFrame{rf})
		must(err)
		if res[0].Error != "" || res[0].Failed > 0 {
			t.Fatalf("Run = %+v", res[0])
		}
		return res[0]
	}
	run(RunFrame{})
	if got := suppliers(); !slices.Equal(got, []string{"a1", "a2", "b2@" + two}) {
		t.Errorf("sent %v, want the shared photo from Anna, who is first", got)
	}
	if cached, _ := filepath.Glob(filepath.Join(dir, "media", "b2@*")); len(cached) != 1 {
		t.Errorf("Ben's photo is not in the cache under its own name: %v", cached)
	}
	expect("after the sync", 3, 0, 0)

	// Ben's server is off. Even "resend everything" leaves his photo alone.
	benURL := ben.URL
	must(st.UpdateAccount(two, func(a *store.Account) { a.Server = "http://127.0.0.1:1" }))
	p = expect("Ben away", 2, 0, 0)
	if len(p.Accounts) != 2 || p.Accounts[1].State != stateOffline || p.Accounts[1].Photos != 1 {
		t.Errorf("Ben away: %+v", p.Accounts)
	}
	if r := run(RunFrame{Force: true}); r.Sent != 2 || r.Deleted != 2 {
		t.Errorf("resending with Ben away: %+v, want only Anna's 2", r)
	}
	if got := suppliers(); !slices.Contains(got, "b2@"+two) {
		t.Errorf("resending with Ben away lost his photo: %v", got)
	}
	if l := sources(two); l.State != stateOffline || len(l.Sources) != 1 || l.Sources[0].Name != "Garden" || l.Sources[0].Count != -1 {
		t.Errorf("sources with Ben away = %+v, want his assigned album by its last name", l)
	}
	must(st.UpdateAccount(two, func(a *store.Account) { a.Server = benURL }))

	// Ben moves up and supplies the shared photo: same file, same caption, so
	// it stays and only the record changes.
	must(im.MoveAccount(two, -1))
	if p := expect("Ben first", 3, 0, 0); p.Accounts[0].Account != two || p.Accounts[0].Photos != 2 {
		t.Errorf("Ben first: %+v", p.Accounts)
	}
	run(RunFrame{})
	if got := suppliers(); !slices.Equal(got, []string{"a1", "b1@" + two, "b2@" + two}) {
		t.Errorf("with Ben first the record says %v", got)
	}

	// The limit counts both accounts' photos together, newest first.
	must(st.UpdateFrame(f.ID, func(f *store.Frame) { f.Limit = 2 }))
	if p := expect("limit 2", 2, 0, 1); p.OverLimit != 1 {
		t.Errorf("limit 2: %+v", p)
	}
	must(st.UpdateFrame(f.ID, func(f *store.Frame) { f.Limit = 0 }))

	// His key is rejected: his photos stay too.
	must(st.SetImmichAPIKey(two, "revoked"))
	if a, err := im.Check(ctx, two); err != nil || a.State != stateKey {
		t.Errorf("Check with a revoked key = %+v, %v", a, err)
	}
	if p := expect("key rejected", 1, 0, 0); p.Accounts[0].State != stateKey || p.Accounts[0].Photos != 2 {
		t.Errorf("key rejected: %+v", p.Accounts)
	}
	must(im.UpdateAccount(ctx, two, benURL, "kb", ""))
	if got := im.Accounts()[0]; got.Name != "Ben" {
		t.Errorf("without a name of its own the account is called %q, want Ben", got.Name)
	}

	// Removed: his own photo goes, the shared one stays as Anna's.
	if n := s.PhotosOf(two); len(n) != 1 || n[0].Photos != 2 {
		t.Errorf("PhotosOf(Ben) = %+v, want 2 on the frame", n)
	}
	must(im.RemoveAccount(two))
	if p := expect("Ben removed", 2, 0, 1); p.Removed != 1 {
		t.Errorf("Ben removed: %+v", p)
	}
	if fr, _ := st.Frame(f.ID); !slices.Equal(fr.Sources.Albums, []string{"ka-album"}) {
		t.Errorf("sources after removing Ben = %v", fr.Sources.Albums)
	}
	if st.ImmichAPIKey(two) != "" {
		t.Error("Ben's key was kept")
	}

	// Without any account there is nothing to mirror, and nothing is deleted.
	must(im.RemoveAccount(account.Main))
	if p := preview(); p.Error == "" {
		t.Errorf("without accounts: %+v, want an error", p)
	}
}

// TestUpdateFromOneAccount is the first start after the update from a release
// that knew one account, with the record of its syncs: everything is as
// before, also while Immich is off, and no old file changes.
func TestUpdateFromOneAccount(t *testing.T) {
	// Twins within one account (the user's own photo and a partner's in a
	// shared album) were both sent, and both stay.
	srv := fakeAccount(t, "Anna", "ka", "Garden", "a1 one 01", "a2 twin 02", "a3 twin 03")
	frame := frameotest.New()
	frame.ListType, frame.DeleteType = frameo.TypeGetAllMediaMetaData, frameo.TypeDeleteMedia
	frame.Library = []*pb.MediaMetaData{{MediaId: 1}, {MediaId: 2}, {MediaId: 3}}
	frames, st, f := withFakeFrame(t, frame)
	if err := st.SetImmichAPIKey(account.Main, "ka"); err != nil {
		t.Fatal(err)
	}
	screen := store.Size{W: 1280, H: 800} // known since an earlier visit
	_ = st.Update(func(c *store.Config) error {
		c.ImmichServer = srv.URL
		c.Frames[0].Sources.Albums, c.Frames[0].Limit, c.Frames[0].Screen = []string{"ka-album"}, 3, screen
		return nil
	})

	dir := t.TempDir()
	record := filepath.Join(dir, "manifests", f.ID+".json")
	_ = os.MkdirAll(filepath.Dir(record), 0o700)
	old := `{
 "entries": [
  {"assetId": "a3", "checksum": "twin", "variant": "preview-jpg", "mediaId": 3, "taken": 3, "bytes": 1, "sentAt": "2026-11-21T10:00:00Z"},
  {"assetId": "a2", "checksum": "twin", "variant": "preview-jpg", "mediaId": 2, "taken": 2, "bytes": 1, "sentAt": "2026-11-21T10:00:00Z"},
  {"assetId": "a1", "checksum": "one", "variant": "preview-jpg", "mediaId": 1, "taken": 1, "bytes": 1, "sentAt": "2026-11-21T10:00:00Z"}
 ]
}`
	if err := os.WriteFile(record, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}

	im := &ImmichService{store: st}
	s := &SyncService{store: st, frames: frames, immich: im, dataDir: dir, cacheDir: dir, emit: func(string, any) {}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	if a := im.Accounts(); len(a) != 1 || a[0].Name != strings.TrimPrefix(srv.URL, "http://") {
		t.Errorf("before Immich answers: %+v, want the server as the name", a)
	}
	if a, err := im.Check(ctx, account.Main); err != nil || a.Name != "Anna" || a.State != stateOK {
		t.Errorf("Check = %+v, %v", a, err)
	}
	if p := s.Preview(ctx, []string{f.ID})[0]; p.Error != "" || p.Keep != 3 || p.Send+p.Delete+p.OverLimit+p.Duplicates+p.Removed+len(p.Foreign) != 0 {
		t.Errorf("first preview = %+v, want all 3 kept and nothing else", p)
	}
	srv.Close()
	if p := s.Preview(ctx, []string{f.ID})[0]; p.Error != "" || p.Send+p.Delete != 0 || len(p.Accounts) != 1 || p.Accounts[0].Photos != 3 || p.Accounts[0].State != stateOffline {
		t.Errorf("with Immich off = %+v, want all 3 left alone", p)
	}
	if b, _ := os.ReadFile(record); string(b) != old {
		t.Error("looking at the sync changed the record")
	}
}
