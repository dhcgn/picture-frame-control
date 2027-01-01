// SPDX-License-Identifier: GPL-3.0-or-later

package store_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dhcgn/picture-frame-control/internal/account"
	"github.com/dhcgn/picture-frame-control/internal/store"
)

const oldFrame = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// config.json as v0.1.0 and v0.8.3 wrote it. The format did not change after
// v0.8.0, and releases before v0.8.0 lack some of the fields.
const (
	config010 = `{
  "clientName": "anna@pc",
  "immichServer": "https://old.example.lan",
  "frames": [
    {
      "id": "` + oldFrame + `",
      "name": "",
      "frameName": "",
      "place": "",
      "pairedAt": "0001-01-01T00:00:00Z",
      "caption": "album",
      "screen": {
        "w": 0,
        "h": 0
      },
      "maxVideo": {
        "w": 0,
        "h": 0
      },
      "rotate": false,
      "scale": "crop",
      "limit": 0,
      "mode": "auto",
      "sources": {
        "albums": [
          "alb"
        ],
        "tags": null
      }
    }
  ]
}`
	config083 = `{
  "language": "",
  "clientName": "anna@pc",
  "immichServer": "https://old.example.lan",
  "magick": "",
  "ffmpeg": "",
  "frames": [
    {
      "id": "` + oldFrame + `",
      "name": "",
      "frameName": "",
      "place": "",
      "pairedAt": "0001-01-01T00:00:00Z",
      "caption": "album",
      "captionPeople": false,
      "screen": {
        "w": 0,
        "h": 0
      },
      "maxVideo": {
        "w": 0,
        "h": 0
      },
      "rotate": false,
      "scale": "crop",
      "video": "",
      "limit": 0,
      "mode": "auto",
      "sources": {
        "albums": [
          "alb"
        ],
        "tags": []
      }
    }
  ]
}`
)

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Someone who updates finds their connection as the one account, and the old
// files stay as they were, so that going back works too: not even a second
// account with albums on an old frame changes config.json.
func TestOldProfiles(t *testing.T) {
	for name, old := range map[string]string{"v0.1.0": config010, "v0.8.3": config083} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if a := s.Config().Accounts; len(a) != 1 || a[0].ID != account.Main || a[0].Server != "https://old.example.lan" || a[0].DisplayName() != "old.example.lan" {
				t.Fatalf("accounts = %+v, want the old connection", a)
			}
			f, err := s.Frame(oldFrame)
			if err != nil || !slices.Equal(f.Sources.Albums, []string{"alb"}) || f.Caption != "album" {
				t.Fatalf("frame = %+v, %v", f, err)
			}
			if err := s.LearnUser(account.Main, "Anna"); err != nil {
				t.Fatal(err)
			}
			if err := s.LearnNames(map[string]string{"alb": "Garden", "other": "Not assigned"}); err != nil {
				t.Fatal(err)
			}
			if got := read(t, dir, "config.json"); got != old {
				t.Errorf("looking around changed config.json:\n%s", got)
			}

			two, err := s.AddAccount(store.Account{Server: "https://two.example.org", User: "Ben"}, "second-key")
			if err != nil {
				t.Fatal(err)
			}
			ref := account.Ref("bike", two.ID)
			if err := s.UpdateFrame(oldFrame, func(f *store.Frame) { f.Sources.Albums = append(f.Sources.Albums, ref) }); err != nil {
				t.Fatal(err)
			}
			if got := read(t, dir, "config.json"); name == "v0.8.3" && got != old {
				t.Errorf("a second account changed config.json:\n%s", got)
			} else if strings.Contains(got, "two.example.org") || strings.Contains(got, two.ID) {
				t.Errorf("config.json knows of the second account:\n%s", got)
			}

			again, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			a := again.Config().Accounts
			if len(a) != 2 || a[0].User != "Anna" || a[1].ID != two.ID || a[1].Server != "https://two.example.org" || again.ImmichAPIKey(two.ID) != "second-key" {
				t.Errorf("accounts after reopen = %+v", a)
			}
			if f, _ := again.Frame(oldFrame); !slices.Equal(f.Sources.Albums, []string{"alb", ref}) {
				t.Errorf("albums after reopen = %v", f.Sources.Albums)
			}
			if again.SourceName("alb") != "Garden" || again.SourceName("other") != "" {
				t.Errorf("names after reopen: %q, %q; want only the assigned one", again.SourceName("alb"), again.SourceName("other"))
			}
			if raw := read(t, dir, "accounts.dat"); strings.Contains(raw, "second-key") {
				t.Error("accounts.dat holds the key in plain text")
			}
		})
	}
}

// Removing the main account leaves the others; the next one added takes its
// place in config.json, where older releases look.
func TestRemoveMainAccount(t *testing.T) {
	dir := t.TempDir()
	s, _ := store.Open(dir)
	add := func(server string) store.Account {
		t.Helper()
		a, err := s.AddAccount(store.Account{Server: server}, "key of "+server)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	one, two := add("https://one"), add("https://two")
	_ = s.AddFrame(store.Frame{ID: oldFrame, Sources: store.Sources{Albums: []string{"x", account.Ref("y", two.ID)}}})
	if err := s.RemoveAccount(one.ID); err != nil {
		t.Fatal(err)
	}
	if f, _ := s.Frame(oldFrame); !slices.Equal(f.Sources.Albums, []string{account.Ref("y", two.ID)}) {
		t.Errorf("albums = %v, want only the second account's", f.Sources.Albums)
	}
	if s.ImmichAPIKey(account.Main) != "" || s.Config().ImmichServer != "" {
		t.Error("the main account left something behind")
	}
	if three := add("https://three"); three.ID != account.Main || s.Config().ImmichServer != "https://three" {
		t.Errorf("new account = %+v, want it in the free main place", three)
	}
	s, err := store.Open(dir)
	if err != nil || len(s.Config().Accounts) != 2 || s.Config().Accounts[0].ID != two.ID {
		t.Errorf("after reopen: %+v, %v; want the order kept", s.Config().Accounts, err)
	}
}

// Files that cannot be read must stop the app: without them the further
// accounts' photos would look unwanted and be deleted.
func TestUnreadableAccounts(t *testing.T) {
	for _, name := range []string{"accounts.json", "accounts.dat"} {
		dir := t.TempDir()
		s, _ := store.Open(dir)
		for _, server := range []string{"https://one", "https://two"} {
			if _, err := s.AddAccount(store.Account{Server: server}, "k"); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Open(dir); err == nil {
			t.Errorf("a broken %s was passed over", name)
		}
	}
}

// What is on disk is JSON others may read, without anything twice: the main
// account's server is only in config.json.
func TestAccountsFile(t *testing.T) {
	dir := t.TempDir()
	s, _ := store.Open(dir)
	if _, err := os.Stat(filepath.Join(dir, "accounts.json")); err == nil {
		t.Error("an empty profile got an accounts.json")
	}
	if _, err := s.AddAccount(store.Account{Server: "https://one", User: "Anna"}, "k"); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := json.Compact(&got, []byte(read(t, dir, "accounts.json"))); err != nil || got.String() != `{"accounts":[{"id":"","user":"Anna"}]}` {
		t.Errorf("accounts.json = %s, %v", got.String(), err)
	}
}
