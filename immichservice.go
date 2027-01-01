// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dhcgn/picture-frame-control/internal/account"
	"github.com/dhcgn/picture-frame-control/internal/i18n"
	"github.com/dhcgn/picture-frame-control/internal/immich"
	"github.com/dhcgn/picture-frame-control/internal/store"
)

// answerTimeout is how long a server may take to show that it is there.
// A server that is off often does not refuse but stays silent.
const answerTimeout = 20 * time.Second

// ImmichService connects to the Immich accounts and lets the user choose
// which albums and tags go onto which frame.
type ImmichService struct {
	store *store.Store
}

// client returns a client for an account. It does not contact the server.
func (s *ImmichService) client(id string) (*immich.Client, error) {
	a, err := s.store.Account(id)
	if err != nil {
		return nil, err
	}
	return immich.New(a.Server, s.store.ImmichAPIKey(id))
}

// What an account's server says, as far as it matters to the user.
const (
	stateOK      = "ok"
	stateOffline = "offline" // does not answer
	stateKey     = "key"     // rejects the API key, or there is none
	stateError   = "error"   // answers with some other error
)

func stateOf(err error) string {
	if err == nil {
		return stateOK
	}
	if errors.Is(err, immich.ErrNoKey) {
		return stateKey
	}
	if se, ok := errors.AsType[*immich.StatusError](err); ok {
		if se.Code == http.StatusUnauthorized {
			return stateKey
		}
		return stateError
	}
	return stateOffline
}

// Account is an Immich account as the app shows it, without its key.
type Account struct {
	ID      string `json:"id"`
	Name    string `json:"name"`    // what the app calls it
	Custom  string `json:"custom"`  // the name the user gave it, or ""
	User    string `json:"user"`    // the name in Immich, "" until it answered once
	Server  string `json:"server"`  // origin
	State   string `json:"state"`   // "" before Check, then "ok", "offline", "key" or "error"
	Error   string `json:"error"`   // in words, when State is not "ok"
	Version string `json:"version"` // of Immich, when State is "ok"
}

// reason says in words why an account cannot be asked now.
func reason(a store.Account, err error) string {
	if stateOf(err) == stateOffline {
		_, host, _ := strings.Cut(a.Server, "://")
		return fmt.Sprintf(i18n.T("%s antwortet nicht", "%s does not answer"), cmp.Or(host, a.Server))
	}
	return err.Error()
}

// source is an account as one preview or one sync found it.
type source struct {
	store.Account
	client *immich.Client
	err    error // why it cannot be asked now
}

// open finds out which accounts answer. It asks all at once, and once for all
// frames: a server that is off takes its time to be found out.
func (s *ImmichService) open(ctx context.Context) []source {
	accounts := s.store.Config().Accounts
	out := make([]source, len(accounts))
	var wg sync.WaitGroup
	for i, a := range accounts {
		wg.Go(func() {
			out[i].Account = a
			if out[i].client, out[i].err = s.client(a.ID); out[i].err == nil {
				out[i].err = out[i].client.Answers(ctx, answerTimeout)
			}
		})
	}
	wg.Wait()
	return out
}

func accountOf(a store.Account) Account {
	return Account{ID: a.ID, Name: a.DisplayName(), Custom: a.Name, User: a.User, Server: a.Server}
}

// Accounts lists the accounts in the user's order, without contacting them.
func (s *ImmichService) Accounts() []Account {
	out := []Account{}
	for _, a := range s.store.Config().Accounts {
		out = append(out, accountOf(a))
	}
	return out
}

// check contacts a server and returns its version and the key's user.
func check(ctx context.Context, c *immich.Client) (version, user string, err error) {
	ctx, cancel := context.WithTimeout(ctx, answerTimeout)
	defer cancel()
	v, err := c.Version(ctx)
	if err != nil {
		return "", "", err
	}
	if !v.AtLeast(3, 2) {
		return "", "", &immich.StatusError{Text: fmt.Sprintf(i18n.T("Immich %s ist zu alt. Die App braucht mindestens 3.2", "Immich %s is too old. The app needs at least 3.2"), v)}
	}
	u, err := c.Me(ctx)
	if err != nil {
		return "", "", err
	}
	return v.String(), cmp.Or(u.Name, u.Email), nil
}

// Check contacts one account and reports how it is.
func (s *ImmichService) Check(ctx context.Context, id string) (Account, error) {
	a, err := s.store.Account(id)
	if err != nil {
		return Account{}, err
	}
	var version, user string
	c, err := s.client(id)
	if err == nil {
		version, user, err = check(ctx, c)
	}
	if err != nil {
		out := accountOf(a)
		out.State, out.Error = stateOf(err), reason(a, err)
		return out, nil
	}
	a.User = user
	out := accountOf(a)
	out.State, out.Version = stateOK, version
	return out, s.store.LearnUser(id, user)
}

// AddAccount tests server and key and adds the account if they work. Without
// a name it goes by the user's name in Immich.
func (s *ImmichService) AddAccount(ctx context.Context, server, apiKey, name string) error {
	a := store.Account{Name: strings.TrimSpace(name), Server: origin(server)}
	apiKey = strings.TrimSpace(apiKey)
	for _, x := range s.store.Config().Accounts {
		if x.Server == a.Server && s.store.ImmichAPIKey(x.ID) == apiKey {
			return fmt.Errorf(i18n.T("Dieses Konto gibt es schon: %s", "This account is already there: %s"), x.DisplayName())
		}
	}
	c, err := immich.New(a.Server, apiKey)
	if err != nil {
		return err
	}
	if _, a.User, err = check(ctx, c); err != nil {
		return err
	}
	_, err = s.store.AddAccount(a, apiKey)
	return err
}

// UpdateAccount changes an account. An empty key keeps the stored one, so the
// address can change without retyping it. Server and key are tested when one
// of them changes, a new name alone is just saved.
func (s *ImmichService) UpdateAccount(ctx context.Context, id, server, apiKey, name string) error {
	old, err := s.store.Account(id)
	if err != nil {
		return err
	}
	server, apiKey, user := origin(server), strings.TrimSpace(apiKey), old.User
	if server != old.Server || apiKey != "" {
		c, err := immich.New(server, cmp.Or(apiKey, s.store.ImmichAPIKey(id)))
		if err != nil {
			return err
		}
		if _, user, err = check(ctx, c); err != nil {
			return err
		}
		if apiKey != "" {
			if err := s.store.SetImmichAPIKey(id, apiKey); err != nil {
				return err
			}
		}
	}
	return s.store.UpdateAccount(id, func(a *store.Account) {
		a.Server, a.User, a.Name = server, user, strings.TrimSpace(name)
	})
}

func origin(server string) string { return strings.TrimRight(strings.TrimSpace(server), "/") }

// RemoveAccount forgets an account and what it adds to the frames. Its photos
// leave the frames with the next sync.
func (s *ImmichService) RemoveAccount(id string) error {
	return s.store.RemoveAccount(id)
}

// MoveAccount moves an account up (-1) or down (1) in the list. Of a photo
// that several accounts have, the frame gets the one of the upper account.
func (s *ImmichService) MoveAccount(id string, by int) error {
	return s.store.Update(func(c *store.Config) error {
		i := slices.IndexFunc(c.Accounts, func(a store.Account) bool { return a.ID == id })
		if j := i + by; i >= 0 && j >= 0 && j < len(c.Accounts) {
			c.Accounts[i], c.Accounts[j] = c.Accounts[j], c.Accounts[i]
		}
		return nil
	})
}

// Source is an album or tag that can be mirrored onto frames.
type Source struct {
	ID     string `json:"id"`   // an account.Ref
	Kind   string `json:"kind"` // "album" or "tag"
	Name   string `json:"name"`
	Path   string `json:"path"`  // tags: full path, e.g. "reisen/ostsee"; albums: the name
	Depth  int    `json:"depth"` // tags: nesting level, 0 at the top
	Shared bool   `json:"shared"`
	Count  int    `json:"count"` // images and videos a frame would get; -1 if unknown
}

// AccountSources are the albums and tags of one account.
type AccountSources struct {
	Account string   `json:"account"`
	State   string   `json:"state"` // as in Account
	Error   string   `json:"error"`
	Sources []Source `json:"sources"` // when State is not "ok": only the assigned ones, as far as known
}

// Sources lists an account's albums, then its tags in tree order, each with
// how many images and videos it holds by the same rules the sync uses. It is
// asked for each account on its own, so that one that is off does not hold up
// the others.
func (s *ImmichService) Sources(ctx context.Context, accountID string) (AccountSources, error) {
	a, err := s.store.Account(accountID)
	if err != nil {
		return AccountSources{}, err
	}
	out := AccountSources{Account: a.ID}
	out.Sources, err = s.sources(ctx, a.ID)
	out.State = stateOf(err)
	if err != nil {
		out.Error, out.Sources = reason(a, err), s.assigned(a.ID)
		return out, nil
	}
	names := map[string]string{}
	for _, src := range out.Sources {
		names[src.ID] = src.Path
	}
	return out, s.store.LearnNames(names)
}

// assigned lists what the frames take from an account that cannot be asked
// now. What the app never learned the name of has none.
func (s *ImmichService) assigned(id string) []Source {
	out := []Source{}
	add := func(kind string, refs []string) {
		for _, ref := range refs {
			if !slices.ContainsFunc(out, func(x Source) bool { return x.ID == ref }) {
				name := s.store.SourceName(ref)
				out = append(out, Source{ID: ref, Kind: kind, Name: name, Path: name, Count: -1})
			}
		}
	}
	frames := s.store.Config().Frames
	for _, f := range frames {
		add("album", f.Sources.Of(id).Albums)
	}
	for _, f := range frames {
		add("tag", f.Sources.Of(id).Tags)
	}
	return out
}

func (s *ImmichService) sources(ctx context.Context, id string) ([]Source, error) {
	c, err := s.client(id)
	if err != nil {
		return nil, err
	}
	if err := c.Answers(ctx, answerTimeout); err != nil {
		return nil, err
	}
	albums, err := c.Albums(ctx)
	if err != nil {
		return nil, err
	}
	tags, err := c.Tags(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(albums, func(a, b immich.Album) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	slices.SortFunc(tags, func(a, b immich.Tag) int { return cmp.Compare(strings.ToLower(a.Value), strings.ToLower(b.Value)) })

	out := make([]Source, 0, len(albums)+len(tags))
	for _, a := range albums {
		out = append(out, Source{ID: a.ID, Kind: "album", Name: a.Name, Path: a.Name, Shared: a.Shared, Count: -1})
	}
	for _, t := range tags {
		out = append(out, Source{ID: t.ID, Kind: "tag", Name: t.Name, Path: t.Value, Depth: strings.Count(t.Value, "/"), Count: -1})
	}

	// One small statistics request per source, a few at a time.
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			var n int
			var err error
			if out[i].Kind == "album" {
				n, err = c.Count(ctx, []string{out[i].ID}, nil)
			} else {
				n, err = c.Count(ctx, nil, []string{out[i].ID})
			}
			if err == nil {
				out[i].Count = n
			}
		})
	}
	wg.Wait()
	for i := range out {
		out[i].ID = account.Ref(out[i].ID, id)
	}
	return out, nil
}

// SetSources saves which albums and tags a frame mirrors.
func (s *ImmichService) SetSources(frameID string, albums, tags []string) error {
	return s.store.UpdateFrame(frameID, func(f *store.Frame) {
		f.Sources = store.Sources{Albums: slices.Clone(albums), Tags: slices.Clone(tags)}
	})
}

// Selection is what a set of albums and tags adds up to.
type Selection struct {
	Images int `json:"images"`
	Videos int `json:"videos"`
}

// Preview counts the images and videos the albums and tags hold together.
// Each asset counts once however many of them it is in, but a photo several
// accounts have counts for each: only the sync compares the files.
func (s *ImmichService) Preview(ctx context.Context, albums, tags []string) (Selection, error) {
	var sel Selection
	all := store.Sources{Albums: albums, Tags: tags}
	for _, a := range s.store.Config().Accounts {
		src := all.Of(a.ID)
		if src.Empty() {
			continue
		}
		c, err := s.client(a.ID)
		if err != nil {
			return sel, err
		}
		for typ, n := range map[string]*int{immich.Image: &sel.Images, immich.Video: &sel.Videos} {
			k, err := c.Count(ctx, ids(src.Albums), ids(src.Tags), typ)
			if err != nil {
				return sel, err
			}
			*n += k
		}
	}
	return sel, nil
}

// ids are the Immich ids in refs.
func ids(refs []string) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = account.ID(r)
	}
	return out
}
