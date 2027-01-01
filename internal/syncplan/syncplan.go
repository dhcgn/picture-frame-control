// SPDX-License-Identifier: GPL-3.0-or-later

// Package syncplan decides what a mirror sync does on one frame, and keeps
// the manifest that lets it decide: which Immich asset became which photo on
// the frame.
package syncplan

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dhcgn/picture-frame-control/internal/account"
)

// Asset is an Immich asset the frame should show.
type Asset struct {
	ID       string // an account.Ref
	Checksum string // of the file: the same in every account that has it
	Taken    time.Time
	Name     string        // original file name, for messages
	Caption  string        // shown with the photo on the frame
	Length   time.Duration // a video's running time; zero for photos
	Video    bool
}

// Entry records one asset this app put on the frame.
type Entry struct {
	AssetID  string    `json:"assetId"` // an account.Ref
	Checksum string    `json:"checksum"`
	Variant  string    `json:"variant"` // how it was prepared, e.g. "preview-jpg"
	Caption  string    `json:"caption,omitempty"`
	MediaID  int64     `json:"mediaId"` // the frame's id for it; 0 until known
	Taken    int64     `json:"taken"`   // capture date sent, unix ms
	Bytes    int       `json:"bytes"`
	SentAt   time.Time `json:"sentAt"`
}

// Merge puts the assets of several accounts, given in the accounts' order,
// into one list, newest first. Of a file that several accounts have, only the
// first account's asset stays; shared holds the checksums of those files.
// Twins within one account are left as they are.
func Merge(accounts [][]Asset) (all []Asset, shared map[string]bool) {
	shared = map[string]bool{}
	from := map[string]int{} // checksum -> the first account that has the file
	for i, assets := range accounts {
		for _, a := range assets {
			if first, ok := from[a.Checksum]; ok && first != i && a.Checksum != "" {
				shared[a.Checksum] = true
				continue
			}
			from[a.Checksum] = i
			all = append(all, a)
		}
	}
	slices.SortStableFunc(all, func(a, b Asset) int { return b.Taken.Compare(a.Taken) })
	return all, shared
}

// Plan is what a sync will do on one frame.
type Plan struct {
	Wanted    []Asset // what belongs on the frame, newest first, within the limit
	OverLimit int     // how many more there would be without the limit
	Keep      []Entry // wanted and on the frame, unchanged
	Send      []Asset // wanted but missing or changed, newest first
	Delete    []Entry // on the frame, no longer wanted, or changed in Immich or in caption
	Away      []Entry // on the frame, from an account that cannot be asked now: left alone
	Stale     []Entry // in the manifest but gone from the frame
	Foreign   []int64 // on the frame but not sent by this app
}

// Compute compares what should be on the frame (wanted, newest first) with
// what the manifest says this app put there and what the frame actually
// holds. limit is the most photos the frame is to have, 0 for any number.
//
// A photo removed by hand on the frame is sent again: this is a mirror. To
// keep a photo off the frame, take it out of the album or tag in Immich.
//
// Nobody knows what the accounts in away want. Their photos stay, count
// towards the limit, and are not sent again on behalf of another account.
//
// A photo that another account supplies from now on also stays, if it is the
// same file with the same caption. Its entry in Keep names the new supplier.
func Compute(wanted []Asset, manifest []Entry, onFrame map[int64]bool, limit int, away map[string]bool) Plan {
	var p Plan
	ours := map[int64]bool{}
	there := map[string]bool{} // files on the frame from accounts that are away
	var rest []Entry
	for _, e := range manifest {
		switch {
		case e.MediaID == 0 || !onFrame[e.MediaID]:
			p.Stale = append(p.Stale, e)
			continue
		case away[account.Of(e.AssetID)]:
			p.Away = append(p.Away, e)
			there[e.Checksum] = e.Checksum != ""
		default:
			rest = append(rest, e)
		}
		ours[e.MediaID] = true
	}

	p.Wanted = slices.DeleteFunc(slices.Clone(wanted), func(a Asset) bool { return there[a.Checksum] })
	if room := max(0, limit-len(p.Away)); limit > 0 && len(p.Wanted) > room {
		p.OverLimit = len(p.Wanted) - room
		p.Wanted = p.Wanted[:room]
	}

	// A new caption only travels with a new transfer, so it counts as a change.
	same := func(a Asset, e Entry) bool { return a.Checksum == e.Checksum && a.Caption == e.Caption }
	want := make(map[string]Asset, len(p.Wanted))
	for _, a := range p.Wanted {
		want[a.ID] = a
	}
	kept := map[string]bool{}
	var left []Entry
	for _, e := range rest {
		if a, ok := want[e.AssetID]; ok && same(a, e) && !kept[a.ID] {
			kept[a.ID] = true
			p.Keep = append(p.Keep, e)
			continue
		}
		left = append(left, e)
	}
	byFile := map[string]Asset{}
	for _, a := range p.Wanted {
		if !kept[a.ID] && a.Checksum != "" {
			byFile[a.Checksum] = a
		}
	}
	for _, e := range left {
		if a, ok := byFile[e.Checksum]; ok && same(a, e) && !kept[a.ID] && account.Of(a.ID) != account.Of(e.AssetID) {
			kept[a.ID] = true
			e.AssetID = a.ID
			p.Keep = append(p.Keep, e)
			continue
		}
		p.Delete = append(p.Delete, e)
	}
	for _, a := range p.Wanted {
		if !kept[a.ID] {
			p.Send = append(p.Send, a)
		}
	}
	for id := range onFrame {
		if !ours[id] {
			p.Foreign = append(p.Foreign, id)
		}
	}
	return p
}

// Manifest is the record of what this app sent to one frame, kept on disk.
type Manifest struct {
	path    string
	Entries []Entry `json:"entries"`
}

// Load reads a frame's manifest. A missing file is an empty manifest.
func Load(path string) (*Manifest, error) {
	m := &Manifest{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, m); err != nil {
		return nil, err
	}
	return m, nil
}

// Save writes the manifest through a temporary file, so a crash leaves
// either the old or the new one, never half of either.
func (m *Manifest) Save() error {
	if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Relabel takes over which asset each of these entries stands for now.
func (m *Manifest) Relabel(kept []Entry) {
	now := map[int64]string{}
	for _, e := range kept {
		now[e.MediaID] = e.AssetID
	}
	for i, e := range m.Entries {
		if id, ok := now[e.MediaID]; ok {
			m.Entries[i].AssetID = id
		}
	}
}

// Remove drops the entries for the given frame ids.
func (m *Manifest) Remove(mediaIDs ...int64) {
	drop := map[int64]bool{}
	for _, id := range mediaIDs {
		drop[id] = true
	}
	kept := m.Entries[:0]
	for _, e := range m.Entries {
		if !drop[e.MediaID] {
			kept = append(kept, e)
		}
	}
	m.Entries = kept
}

// RemoveEntries drops exactly these entries, matched by asset and frame id.
func (m *Manifest) RemoveEntries(es []Entry) {
	drop := map[[2]any]bool{}
	for _, e := range es {
		drop[[2]any{e.AssetID, e.MediaID}] = true
	}
	kept := m.Entries[:0]
	for _, e := range m.Entries {
		if !drop[[2]any{e.AssetID, e.MediaID}] {
			kept = append(kept, e)
		}
	}
	m.Entries = kept
}
