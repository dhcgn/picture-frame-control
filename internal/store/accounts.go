// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/dhcgn/picture-frame-control/internal/account"
	"github.com/dhcgn/picture-frame-control/internal/i18n"
)

// Account is one Immich account photos come from.
//
// The main account is the connection releases up to v0.8.3 already had. Its
// server, key and sources stay where those releases look for them, in
// config.json and secrets.dat. Everything about further accounts is in
// accounts.json and accounts.dat, which those releases leave alone; in
// config.json or secrets.dat they would drop it with their next save.
type Account struct {
	ID     string `json:"id"`               // account.Main, or made up when added
	Name   string `json:"name,omitempty"`   // the user's name for it; empty follows User
	User   string `json:"user,omitempty"`   // the user's name in Immich, as last seen
	Server string `json:"server,omitempty"` // origin; the main account's is in config.json
}

// DisplayName is the user's name for the account, else the name in Immich,
// else, before Immich answered for the first time, the server.
func (a Account) DisplayName() string {
	_, host, _ := strings.Cut(a.Server, "://")
	return cmp.Or(a.Name, a.User, host, a.Server)
}

// accountsFile is accounts.json.
type accountsFile struct {
	Accounts []Account          `json:"accounts"`         // in the user's order, the main one included
	Frames   map[string]Sources `json:"frames,omitempty"` // by frame id: what further accounts add to it
	Names    map[string]string  `json:"names,omitempty"`  // of the assigned albums and tags, to show them when Immich is away
}

// openAccounts reads accounts.json and accounts.dat and joins them with the
// settings from config.json. Without them there is just the main account.
//
// Files that exist but cannot be read are an error: going on without them
// would take the further accounts' photos for no longer wanted.
func (s *Store) openAccounts() error {
	var f accountsFile
	b, err := os.ReadFile(s.path("accounts.json"))
	if err == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			return fmt.Errorf(i18n.T("Immich-Konten in %s nicht lesbar: %w", "Immich accounts in %s are unreadable: %w"), s.path("accounts.json"), err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.accountsOnDisk = b
	s.names = f.Names
	if s.names == nil {
		s.names = map[string]string{}
	}
	s.cfg.Accounts = f.Accounts
	settle(&s.cfg)
	for i := range s.cfg.Frames {
		src, more := &s.cfg.Frames[i].Sources, f.Frames[s.cfg.Frames[i].ID]
		src.Albums, src.Tags = append(src.Albums, more.Albums...), append(src.Tags, more.Tags...)
	}

	s.keys = map[string]string{}
	if b, err = os.ReadFile(s.path("accounts.dat")); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return s.decrypt(b, &s.keys)
}

// settle makes the account list agree with config.json about the main
// account, which an older release may have connected, changed or never had.
func settle(c *Config) {
	i := slices.IndexFunc(c.Accounts, func(a Account) bool { return a.ID == account.Main })
	switch {
	case c.ImmichServer == "" && i >= 0:
		c.Accounts = slices.Delete(c.Accounts, i, i+1)
	case c.ImmichServer != "" && i < 0:
		c.Accounts = slices.Insert(c.Accounts, 0, Account{ID: account.Main, Server: c.ImmichServer})
	case c.ImmichServer != "":
		c.Accounts[i].Server = c.ImmichServer
	}
}

// only is the part of the sources for which keep holds of their account.
func (src Sources) only(keep func(account string) bool) Sources {
	drop := func(ref string) bool { return !keep(account.Of(ref)) }
	return Sources{Albums: slices.DeleteFunc(slices.Clone(src.Albums), drop), Tags: slices.DeleteFunc(slices.Clone(src.Tags), drop)}
}

// Of is the part of the sources that belongs to one account.
func (src Sources) Of(id string) Sources {
	return src.only(func(a string) bool { return a == id })
}

// Empty reports whether nothing is selected.
func (src Sources) Empty() bool { return len(src.Albums)+len(src.Tags) == 0 }

// saveAccounts writes what config.json cannot hold, if it changed.
func (s *Store) saveAccounts(c Config) error {
	f := accountsFile{Accounts: slices.Clone(c.Accounts), Frames: map[string]Sources{}, Names: map[string]string{}}
	for i := range f.Accounts {
		if f.Accounts[i].ID == account.Main {
			f.Accounts[i].Server = "" // config.json says
		}
	}
	for _, fr := range c.Frames {
		if more := fr.Sources.only(func(a string) bool { return a != account.Main }); !more.Empty() {
			f.Frames[fr.ID] = more
		}
		for _, ref := range slices.Concat(fr.Sources.Albums, fr.Sources.Tags) {
			if n := s.names[ref]; n != "" {
				f.Names[ref] = n
			}
		}
	}
	if s.accountsOnDisk == nil && len(f.Accounts) == 0 {
		return nil
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil || bytes.Equal(b, s.accountsOnDisk) {
		return err
	}
	if err := s.write("accounts.json", b); err != nil {
		return err
	}
	s.accountsOnDisk = b
	return nil
}

// Account returns the account with id.
func (s *Store) Account(id string) (Account, error) {
	for _, a := range s.Config().Accounts {
		if a.ID == id {
			return a, nil
		}
	}
	return Account{}, errors.New(i18n.T("Dieses Immich-Konto gibt es nicht mehr", "This Immich account no longer exists"))
}

// AddAccount puts an account at the end of the list and returns it with its
// id. While there is no main account it becomes that one, so an older release
// finds it too.
func (s *Store) AddAccount(a Account, key string) (Account, error) {
	a.ID = account.Main
	if s.Config().ImmichServer != "" {
		a.ID = strings.ToLower(rand.Text()[:8])
	}
	if err := s.SetImmichAPIKey(a.ID, key); err != nil {
		return a, err
	}
	return a, s.Update(func(c *Config) error {
		c.Accounts = append(c.Accounts, a)
		if a.ID == account.Main {
			c.ImmichServer = a.Server
		}
		return nil
	})
}

// UpdateAccount changes an account and saves.
func (s *Store) UpdateAccount(id string, fn func(*Account)) error {
	return s.Update(func(c *Config) error {
		i := slices.IndexFunc(c.Accounts, func(a Account) bool { return a.ID == id })
		if i < 0 {
			return errors.New(i18n.T("Dieses Immich-Konto gibt es nicht mehr", "This Immich account no longer exists"))
		}
		fn(&c.Accounts[i])
		if id == account.Main {
			c.ImmichServer = c.Accounts[i].Server
		}
		return nil
	})
}

// RemoveAccount forgets an account, its key and what it adds to the frames.
func (s *Store) RemoveAccount(id string) error {
	if err := s.Update(func(c *Config) error {
		c.Accounts = slices.DeleteFunc(c.Accounts, func(a Account) bool { return a.ID == id })
		if id == account.Main {
			c.ImmichServer = ""
		}
		for i := range c.Frames {
			c.Frames[i].Sources = c.Frames[i].Sources.only(func(a string) bool { return a != id })
		}
		return nil
	}); err != nil {
		return err
	}
	return s.SetImmichAPIKey(id, "")
}

// LearnUser records the name an account's user has in Immich.
func (s *Store) LearnUser(id, user string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.cfg.Accounts, func(a Account) bool { return a.ID == id })
	if i < 0 || s.cfg.Accounts[i].User == user {
		return nil
	}
	c := s.cfg
	c.Accounts = slices.Clone(c.Accounts)
	c.Accounts[i].User = user
	if err := s.saveAccounts(c); err != nil {
		return err
	}
	s.cfg = c
	return nil
}

// LearnNames takes note of what albums and tags are called. Only the names of
// assigned ones are kept on disk.
func (s *Store) LearnNames(names map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.Copy(s.names, names)
	return s.saveAccounts(s.cfg)
}

// SourceName is the last known name of an album or tag, or "".
func (s *Store) SourceName(ref string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.names[ref]
}

// ImmichAPIKey returns an account's API key, or "".
func (s *Store) ImmichAPIKey(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == account.Main {
		return s.sec.ImmichAPIKey
	}
	return s.keys[id]
}

// SetImmichAPIKey stores an account's API key; an empty one forgets it.
func (s *Store) SetImmichAPIKey(id, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == account.Main {
		sec := s.sec
		sec.ImmichAPIKey = key
		if err := s.encrypt("secrets.dat", sec); err != nil {
			return err
		}
		s.sec = sec
		return nil
	}
	keys := maps.Clone(s.keys)
	keys[id] = key
	if key == "" {
		delete(keys, id)
	}
	if err := s.encrypt("accounts.dat", keys); err != nil {
		return err
	}
	s.keys = keys
	return nil
}
